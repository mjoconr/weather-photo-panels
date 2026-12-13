#include "station.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#include "cJSON.h"
#include "esp_event.h"
#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_netif.h"
#include "esp_sntp.h"
#include "esp_timer.h"
#include "esp_wifi.h"
#include "freertos/FreeRTOS.h"
#include "freertos/event_groups.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "nvs.h"
#include "nvs_flash.h"

#if __has_include("wifi_secret.h")
#include "wifi_secret.h"
#endif

/* Compatibility: older private wifi_secret.h files used the PINEVIEW_WIFI_*
 * names. Honour them when the new names are not defined. */
#if !defined(WEATHER_PANEL_WIFI_SSID) && defined(PINEVIEW_WIFI_SSID)
#define WEATHER_PANEL_WIFI_SSID PINEVIEW_WIFI_SSID
#endif
#if !defined(WEATHER_PANEL_WIFI_PASSWORD) && defined(PINEVIEW_WIFI_PASSWORD)
#define WEATHER_PANEL_WIFI_PASSWORD PINEVIEW_WIFI_PASSWORD
#endif
#ifndef WEATHER_PANEL_WIFI_SSID
#define WEATHER_PANEL_WIFI_SSID ""
#endif
#ifndef WEATHER_PANEL_WIFI_PASSWORD
#define WEATHER_PANEL_WIFI_PASSWORD ""
#endif

static const char *TAG = "station";

/* Where the weather JSON comes from. The built-in defaults are placeholders;
 * set your own URLs in wifi_secret.h
 * (see wifi_secret.example.h and weather-sources/README.md). */
#ifndef WEATHER_DISPLAY_URL
#define WEATHER_DISPLAY_URL "http://weather.example.com/display.json"
#endif
#ifndef WEATHER_FORECAST_URL
#define WEATHER_FORECAST_URL "http://weather.example.com/forecast.json"
#endif
#ifndef WEATHER_RSS_URL
#define WEATHER_RSS_URL "http://weather.example.com/rss.xml"
#endif

static const char *DISPLAY_URL = WEATHER_DISPLAY_URL;
static const char *FORECAST_URL = WEATHER_FORECAST_URL;
static const char *RSS_URL = WEATHER_RSS_URL;

#define WIFI_CONNECTED_BIT BIT0
#define BODY_CAP 16384
#define FORECAST_MS (30 * 60 * 1000)
#define CONDITIONS_MS (60 * 1000)

static EventGroupHandle_t s_wifi;
static esp_netif_t *s_netif;
static SemaphoreHandle_t s_lock;
static uint32_t s_seq;
static weather_t s_wx;
static char s_body[BODY_CAP];
static bool s_clock_started;

static void publish_status(const char *status)
{
    xSemaphoreTake(s_lock, portMAX_DELAY);
    if (!s_wx.valid) {
        snprintf(s_wx.status, sizeof(s_wx.status), "%s", status);
        s_seq++;
    }
    xSemaphoreGive(s_lock);
}

static void publish_weather(const weather_t *next)
{
    xSemaphoreTake(s_lock, portMAX_DELAY);
    int days = s_wx.days;
    forecast_day_t kept[WEATHER_DAYS];
    char place[sizeof(s_wx.forecast_place)];
    memcpy(kept, s_wx.day, sizeof(kept));
    memcpy(place, s_wx.forecast_place, sizeof(place));
    s_wx = *next;
    if (s_wx.days == 0 && days > 0) {
        s_wx.days = days;
        memcpy(s_wx.day, kept, sizeof(kept));
        memcpy(s_wx.forecast_place, place, sizeof(place));
    }
    s_seq++;
    xSemaphoreGive(s_lock);
}

uint32_t station_copy(weather_t *out)
{
    if (s_lock == NULL) {
        memset(out, 0, sizeof(*out));
        snprintf(out->status, sizeof(out->status), "Starting");
        return 0;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    *out = s_wx;
    uint32_t seq = s_seq;
    xSemaphoreGive(s_lock);
    return seq;
}

static void wifi_event(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    (void)arg;
    if (base == WIFI_EVENT && id == WIFI_EVENT_STA_CONNECTED) {
        esp_wifi_set_ps(WIFI_PS_NONE);
    } else if (base == WIFI_EVENT && id == WIFI_EVENT_STA_DISCONNECTED) {
        const wifi_event_sta_disconnected_t *disc = data;
        ESP_LOGW(TAG, "disconnected reason %u", disc ? disc->reason : 0);
        xEventGroupClearBits(s_wifi, WIFI_CONNECTED_BIT);
        esp_wifi_connect();
    } else if (base == IP_EVENT && id == IP_EVENT_STA_GOT_IP) {
        xEventGroupSetBits(s_wifi, WIFI_CONNECTED_BIT);
    }
}

/* NVS namespace holding the saved Wi-Fi credentials (keys "ssid", "pass").
 * Earlier builds used "pineview"; credentials stored there are copied to
 * "wxpanel" once, so an already-provisioned panel keeps its Wi-Fi. */
#define WIFI_NVS_NAMESPACE "wxpanel"
#define WIFI_NVS_NAMESPACE_LEGACY "pineview"

static void save_credentials(const char *ssid, const char *pass)
{
    nvs_handle_t handle;
    if (nvs_open(WIFI_NVS_NAMESPACE, NVS_READWRITE, &handle) == ESP_OK) {
        nvs_set_str(handle, "ssid", ssid);
        nvs_set_str(handle, "pass", pass);
        nvs_commit(handle);
        nvs_close(handle);
    }
}

static bool read_credentials(const char *ns, char *ssid, size_t ssid_len, char *pass, size_t pass_len)
{
    ssid[0] = '\0';
    pass[0] = '\0';
    nvs_handle_t handle;
    if (nvs_open(ns, NVS_READONLY, &handle) != ESP_OK) {
        return false;
    }
    size_t n = ssid_len;
    esp_err_t err = nvs_get_str(handle, "ssid", ssid, &n);
    n = pass_len;
    if (err == ESP_OK && nvs_get_str(handle, "pass", pass, &n) != ESP_OK) {
        pass[0] = '\0';
    }
    nvs_close(handle);
    return err == ESP_OK && ssid[0] != '\0';
}

static bool load_credentials(char *ssid, size_t ssid_len, char *pass, size_t pass_len)
{
    ssid[0] = '\0';
    pass[0] = '\0';
    if (WEATHER_PANEL_WIFI_SSID[0] != '\0') {
        save_credentials(WEATHER_PANEL_WIFI_SSID, WEATHER_PANEL_WIFI_PASSWORD);
        snprintf(ssid, ssid_len, "%s", WEATHER_PANEL_WIFI_SSID);
        snprintf(pass, pass_len, "%s", WEATHER_PANEL_WIFI_PASSWORD);
        return true;
    }

    if (read_credentials(WIFI_NVS_NAMESPACE, ssid, ssid_len, pass, pass_len)) {
        return true;
    }
    if (read_credentials(WIFI_NVS_NAMESPACE_LEGACY, ssid, ssid_len, pass, pass_len)) {
        save_credentials(ssid, pass);
        ESP_LOGI(TAG, "migrated saved Wi-Fi credentials to NVS namespace %s", WIFI_NVS_NAMESPACE);
        return true;
    }
    return false;
}

static void start_clock(void)
{
    if (s_clock_started) {
        return;
    }
    setenv("TZ", "ACST-9:30ACDT,M10.1.0,M4.1.0/3", 1);
    tzset();
    esp_sntp_setoperatingmode(ESP_SNTP_OPMODE_POLL);
    esp_sntp_setservername(0, "pool.ntp.org");
    esp_sntp_init();
    s_clock_started = true;
}

static bool join_wifi(const char *ssid, const char *pass)
{
    s_wifi = xEventGroupCreate();
    esp_netif_init();
    ESP_ERROR_CHECK(esp_event_loop_create_default());
    s_netif = esp_netif_create_default_wifi_sta();

    wifi_init_config_t init = WIFI_INIT_CONFIG_DEFAULT();
    ESP_ERROR_CHECK(esp_wifi_init(&init));
    ESP_ERROR_CHECK(esp_event_handler_instance_register(WIFI_EVENT, ESP_EVENT_ANY_ID, wifi_event, NULL, NULL));
    ESP_ERROR_CHECK(esp_event_handler_instance_register(IP_EVENT, IP_EVENT_STA_GOT_IP, wifi_event, NULL, NULL));

    wifi_config_t cfg = {0};
    snprintf((char *)cfg.sta.ssid, sizeof(cfg.sta.ssid), "%s", ssid);
    snprintf((char *)cfg.sta.password, sizeof(cfg.sta.password), "%s", pass);
    cfg.sta.threshold.authmode = pass[0] ? WIFI_AUTH_WPA2_PSK : WIFI_AUTH_OPEN;
    cfg.sta.sae_pwe_h2e = WPA3_SAE_PWE_BOTH;
    cfg.sta.pmf_cfg.capable = true;

    ESP_ERROR_CHECK(esp_wifi_set_mode(WIFI_MODE_STA));
    ESP_ERROR_CHECK(esp_wifi_set_storage(WIFI_STORAGE_RAM));
    ESP_ERROR_CHECK(esp_wifi_set_config(WIFI_IF_STA, &cfg));
    ESP_ERROR_CHECK(esp_wifi_start());
    ESP_ERROR_CHECK(esp_wifi_set_ps(WIFI_PS_NONE));
    ESP_ERROR_CHECK(esp_wifi_connect());

    EventBits_t bits = xEventGroupWaitBits(s_wifi, WIFI_CONNECTED_BIT, pdFALSE, pdTRUE, pdMS_TO_TICKS(20000));
    if ((bits & WIFI_CONNECTED_BIT) != 0) {
        start_clock();
    }
    return (bits & WIFI_CONNECTED_BIT) != 0;
}

static int http_get(const char *url)
{
    esp_http_client_config_t cfg = {
        .url = url,
        .timeout_ms = 8000,
    };
    esp_http_client_handle_t client = esp_http_client_init(&cfg);
    if (client == NULL) {
        return -1;
    }
    int total = -1;
    if (esp_http_client_open(client, 0) == ESP_OK) {
        esp_http_client_fetch_headers(client);
        int status = esp_http_client_get_status_code(client);
        if (status == 200) {
            total = 0;
            while (total < BODY_CAP - 1) {
                int n = esp_http_client_read(client, s_body + total, BODY_CAP - 1 - total);
                if (n <= 0) {
                    break;
                }
                total += n;
            }
            s_body[total] = '\0';
        } else {
            ESP_LOGW(TAG, "%s -> HTTP %d", url, status);
        }
        esp_http_client_close(client);
    }
    esp_http_client_cleanup(client);
    return total;
}

static opt_f json_num(const cJSON *obj, const char *key)
{
    opt_f out = {0};
    const cJSON *item = obj ? cJSON_GetObjectItemCaseSensitive(obj, key) : NULL;
    if (cJSON_IsNumber(item)) {
        out.has = true;
        out.value = (float)item->valuedouble;
    }
    return out;
}

static void json_str(const cJSON *obj, const char *key, char *dst, size_t len)
{
    dst[0] = '\0';
    const cJSON *item = obj ? cJSON_GetObjectItemCaseSensitive(obj, key) : NULL;
    if (cJSON_IsString(item) && item->valuestring != NULL) {
        snprintf(dst, len, "%s", item->valuestring);
    }
}

static void copy_text(char *dst, size_t len, const char *src)
{
    size_t i = 0;
    if (src != NULL) {
        while (src[i] != '\0' && i + 1 < len) {
            dst[i] = src[i];
            i++;
        }
    }
    if (len > 0) {
        dst[i] = '\0';
    }
}

static void place_from_location(const char *location, char *dst, size_t len)
{
    snprintf(dst, len, "%s", (location && location[0]) ? location : "Weather");
    char *comma = strchr(dst, ',');
    if (comma != NULL) {
        *comma = '\0';
    }
}

static void clock_from_iso(const char *iso, char *dst, size_t len)
{
    dst[0] = '\0';
    const char *mark = iso ? strchr(iso, 'T') : NULL;
    if (mark != NULL && strlen(mark) >= 6) {
        snprintf(dst, len, "%.5s", mark + 1);
    }
}

static void simulate_room(weather_t *wx)
{
    if (!wx->in_temp.has) {
        wx->in_temp.has = true;
        wx->in_temp.value = 22.4f;
        wx->in_temp_sim = true;
    }
    if (!wx->in_hum.has) {
        wx->in_hum.has = true;
        wx->in_hum.value = 46.0f;
        wx->in_hum_sim = true;
    }
    if (!wx->baro.has) {
        wx->baro.has = true;
        wx->baro.value = 1016.4f;
        wx->baro_sim = true;
        if (wx->pressure_unit[0] == '\0') {
            snprintf(wx->pressure_unit, sizeof(wx->pressure_unit), "hPa");
        }
    }
}

static bool parse_display_json(weather_t *wx)
{
    cJSON *root = cJSON_Parse(s_body);
    if (root == NULL) {
        return false;
    }
    const cJSON *schema = cJSON_GetObjectItemCaseSensitive(root, "schema");
    const cJSON *current = cJSON_GetObjectItemCaseSensitive(root, "current");
    const cJSON *today = cJSON_GetObjectItemCaseSensitive(root, "today");
    const cJSON *units = cJSON_GetObjectItemCaseSensitive(root, "units");
    const cJSON *time = cJSON_GetObjectItemCaseSensitive(root, "time");
    const cJSON *station = cJSON_GetObjectItemCaseSensitive(root, "station");
    const cJSON *sun = cJSON_GetObjectItemCaseSensitive(root, "sun");
    const cJSON *out = current ? cJSON_GetObjectItemCaseSensitive(current, "outTemp") : NULL;
    bool ok = cJSON_IsNumber(schema) && schema->valuedouble == 1.0 && cJSON_IsObject(current) &&
              cJSON_IsNumber(out);
    if (ok) {
        memset(wx, 0, sizeof(*wx));
        wx->valid = true;
        snprintf(wx->source, sizeof(wx->source), "display.json");
        char location[80];
        json_str(station, "location", location, sizeof(location));
        place_from_location(location, wx->place, sizeof(wx->place));
        json_str(units, "temp", wx->temp_unit, sizeof(wx->temp_unit));
        json_str(units, "pressure", wx->pressure_unit, sizeof(wx->pressure_unit));
        json_str(units, "wind", wx->wind_unit, sizeof(wx->wind_unit));
        json_str(units, "rain", wx->rain_unit, sizeof(wx->rain_unit));
        json_str(units, "rainRate", wx->rain_rate_unit, sizeof(wx->rain_rate_unit));
        const cJSON *epoch = time ? cJSON_GetObjectItemCaseSensitive(time, "epoch") : NULL;
        if (cJSON_IsNumber(epoch)) {
            wx->epoch = (int64_t)epoch->valuedouble;
        }
        char iso[40];
        json_str(time, "iso", iso, sizeof(iso));
        clock_from_iso(iso, wx->iso_clock, sizeof(wx->iso_clock));
        wx->out_temp = json_num(current, "outTemp");
        wx->in_temp = json_num(current, "inTemp");
        wx->out_hum = json_num(current, "outHumidity");
        wx->in_hum = json_num(current, "inHumidity");
        wx->dew = json_num(current, "dewpoint");
        wx->chill = json_num(current, "windchill");
        wx->heat = json_num(current, "heatindex");
        wx->baro = json_num(current, "barometer");
        wx->trend = json_num(current, "barometerTrend3h");
        wx->wind = json_num(current, "windSpeed");
        wx->dir = json_num(current, "windDir");
        wx->gust = json_num(current, "windGust");
        wx->rain_rate = json_num(current, "rainRate");
        wx->rain_today = json_num(current, "rainToday");
        wx->tmax = json_num(today, "outTempMax");
        wx->tmin = json_num(today, "outTempMin");
        wx->gust_max = json_num(today, "windGustMax");
        wx->gust_max_dir = json_num(today, "windGustMaxDir");
        wx->rain_day = json_num(today, "rain");
        wx->rain_rate_max = json_num(today, "rainRateMax");
        wx->hum_max = json_num(today, "outHumidityMax");
        wx->hum_min = json_num(today, "outHumidityMin");
        json_str(today, "outTempMaxTime", wx->tmax_time, sizeof(wx->tmax_time));
        json_str(today, "outTempMinTime", wx->tmin_time, sizeof(wx->tmin_time));
        json_str(today, "windGustMaxTime", wx->gust_max_time, sizeof(wx->gust_max_time));
        json_str(sun, "rise", wx->sun_rise, sizeof(wx->sun_rise));
        json_str(sun, "set", wx->sun_set, sizeof(wx->sun_set));
        simulate_room(wx);
    }
    cJSON_Delete(root);
    return ok;
}

static const char *find_field(const char *start, const char *end, const char *key)
{
    size_t key_len = strlen(key);
    const char *cursor = start;
    while (cursor != NULL && cursor < end) {
        const char *hit = strstr(cursor, key);
        if (hit == NULL || hit >= end) {
            return NULL;
        }
        if (hit == start || hit[-1] == ';' || hit[-1] == '>' || hit[-1] == '\n') {
            return hit + key_len;
        }
        cursor = hit + 1;
    }
    return NULL;
}

static const char *slice_item(const char *title, const char **end_out)
{
    const char *hit = strstr(s_body, title);
    if (hit == NULL) {
        return NULL;
    }
    const char *desc = strstr(hit, "<description>");
    if (desc == NULL) {
        return NULL;
    }
    desc += strlen("<description>");
    const char *end = strstr(desc, "</description>");
    if (end == NULL) {
        return NULL;
    }
    *end_out = end;
    return desc;
}

static bool measure(const char *text, const char *end, float *value, char *unit, size_t unit_len, char *at, size_t at_len)
{
    if (text == NULL) {
        return false;
    }
    while (text < end && (*text == ' ' || *text == '\n')) {
        text++;
    }
    char *stop = NULL;
    double number = strtod(text, &stop);
    if (stop == text) {
        return false;
    }
    *value = (float)number;
    if (unit != NULL && unit_len > 0) {
        unit[0] = '\0';
        const char *unit_at = stop;
        while (unit_at < end && *unit_at == ' ') {
            unit_at++;
        }
        size_t n = 0;
        while (unit_at + n < end && unit_at[n] != ';' && unit_at[n] != '<' && n + 1 < unit_len) {
            if (strncmp(unit_at + n, " at ", 4) == 0) {
                break;
            }
            unit[n] = unit_at[n];
            n++;
        }
        unit[n] = '\0';
        while (n > 0 && unit[n - 1] == ' ') {
            unit[--n] = '\0';
        }
    }
    if (at != NULL && at_len > 0) {
        at[0] = '\0';
        const char *when = strstr(stop, " at ");
        if (when != NULL && when < end) {
            when += 4;
            size_t n = 0;
            while (when + n < end && when[n] != ';' && when[n] != '<' && n + 1 < at_len) {
                at[n] = when[n];
                n++;
            }
            at[n] = '\0';
        }
    }
    return true;
}

static bool parse_rss(weather_t *wx)
{
    const char *end = NULL;
    const char *desc = slice_item("Weather Conditions", &end);
    if (desc == NULL) {
        return false;
    }
    memset(wx, 0, sizeof(*wx));
    wx->valid = true;
    snprintf(wx->source, sizeof(wx->source), "rss.xml");
    const char *title = strstr(s_body, "Weather Conditions");
    const char *colon = title ? strchr(title, ':') : NULL;
    if (colon != NULL && colon < desc) {
        colon++;
        while (*colon == ' ') {
            colon++;
        }
        snprintf(wx->place, sizeof(wx->place), "%.*s", (int)sizeof(wx->place) - 1, colon);
        char *stop = strpbrk(wx->place, "<\n");
        if (stop != NULL) {
            *stop = '\0';
        }
    } else {
        snprintf(wx->place, sizeof(wx->place), "Weather");
    }

    float value = 0;
    char unit[16];
    const char *field = find_field(desc, end, "Outside Temperature:");
    if (measure(field, end, &value, unit, sizeof(unit), NULL, 0)) {
        wx->out_temp.has = true;
        wx->out_temp.value = value;
        if (strchr(unit, 'C') != NULL) {
            snprintf(wx->temp_unit, sizeof(wx->temp_unit), "\u00b0" "C");
        }
    }
    field = find_field(desc, end, "Humidity:");
    if (measure(field, end, &value, NULL, 0, NULL, 0)) {
        wx->out_hum.has = true;
        wx->out_hum.value = value;
    }
    field = find_field(desc, end, "Dew Point:");
    if (measure(field, end, &value, NULL, 0, NULL, 0)) {
        wx->dew.has = true;
        wx->dew.value = value;
    }
    field = find_field(desc, end, "Wind Chill:");
    if (measure(field, end, &value, NULL, 0, NULL, 0)) {
        wx->chill.has = true;
        wx->chill.value = value;
    }
    field = find_field(desc, end, "Heat Index:");
    if (measure(field, end, &value, NULL, 0, NULL, 0)) {
        wx->heat.has = true;
        wx->heat.value = value;
    }
    field = find_field(desc, end, "Rain Rate:");
    if (measure(field, end, &value, unit, sizeof(unit), NULL, 0)) {
        wx->rain_rate.has = true;
        wx->rain_rate.value = value;
        copy_text(wx->rain_rate_unit, sizeof(wx->rain_rate_unit), unit);
    }
    field = find_field(desc, end, "Rain:");
    if (measure(field, end, &value, unit, sizeof(unit), NULL, 0)) {
        wx->rain_today.has = true;
        wx->rain_today.value = value;
        copy_text(wx->rain_unit, sizeof(wx->rain_unit), unit);
    }
    field = find_field(desc, end, "Wind:");
    if (measure(field, end, &value, unit, sizeof(unit), NULL, 0)) {
        wx->wind.has = true;
        wx->wind.value = value;
        char *from = strstr(unit, "from ");
        if (from != NULL) {
            *from = '\0';
            char *dir_end = NULL;
            float dir = strtof(from + 5, &dir_end);
            if (dir_end != from + 5) {
                wx->dir.has = true;
                wx->dir.value = dir;
            }
        }
        copy_text(wx->wind_unit, sizeof(wx->wind_unit), unit);
    }
    const char *pub = strstr(s_body, "<pubDate>");
    if (pub != NULL) {
        const char *clock = strchr(pub, ':');
        if (clock != NULL && clock >= pub + 2) {
            snprintf(wx->iso_clock, sizeof(wx->iso_clock), "%.5s", clock - 2);
        }
    }

    const char *day_end = NULL;
    const char *day = slice_item("Daily summary", &day_end);
    if (day != NULL) {
        field = find_field(day, day_end, "Max Outside Temperature:");
        if (measure(field, day_end, &value, NULL, 0, wx->tmax_time, sizeof(wx->tmax_time))) {
            wx->tmax.has = true;
            wx->tmax.value = value;
        }
        field = find_field(day, day_end, "Min Outside Temperature:");
        if (measure(field, day_end, &value, NULL, 0, wx->tmin_time, sizeof(wx->tmin_time))) {
            wx->tmin.has = true;
            wx->tmin.value = value;
        }
        field = find_field(day, day_end, "Max Wind:");
        if (measure(field, day_end, &value, unit, sizeof(unit), wx->gust_max_time, sizeof(wx->gust_max_time))) {
            wx->gust_max.has = true;
            wx->gust_max.value = value;
        }
        field = find_field(day, day_end, "Max Rain Rate:");
        if (measure(field, day_end, &value, NULL, 0, NULL, 0)) {
            wx->rain_rate_max.has = true;
            wx->rain_rate_max.value = value;
        }
        field = find_field(day, day_end, "Rain:");
        if (measure(field, day_end, &value, NULL, 0, NULL, 0)) {
            wx->rain_day.has = true;
            wx->rain_day.value = value;
        }
        field = find_field(day, day_end, "Max Humidity:");
        if (measure(field, day_end, &value, NULL, 0, NULL, 0)) {
            wx->hum_max.has = true;
            wx->hum_max.value = value;
        }
        field = find_field(day, day_end, "Min Humidity:");
        if (measure(field, day_end, &value, NULL, 0, NULL, 0)) {
            wx->hum_min.has = true;
            wx->hum_min.value = value;
        }
    }
    if (!wx->out_temp.has) {
        return false;
    }
    simulate_room(wx);
    return true;
}

static void merge_forecast(void)
{
    cJSON *root = cJSON_Parse(s_body);
    if (root == NULL) {
        return;
    }
    const cJSON *schema = cJSON_GetObjectItemCaseSensitive(root, "schema");
    const cJSON *days = cJSON_GetObjectItemCaseSensitive(root, "days");
    if (!(cJSON_IsNumber(schema) && schema->valuedouble == 1.0 && cJSON_IsArray(days))) {
        cJSON_Delete(root);
        return;
    }
    forecast_day_t parsed[WEATHER_DAYS] = {0};
    int count = 0;
    const cJSON *day = NULL;
    cJSON_ArrayForEach(day, days) {
        if (count >= WEATHER_DAYS) {
            break;
        }
        json_str(day, "date", parsed[count].date, sizeof(parsed[count].date));
        json_str(day, "precis", parsed[count].precis, sizeof(parsed[count].precis));
        json_str(day, "rainRange", parsed[count].rain_range, sizeof(parsed[count].rain_range));
        parsed[count].min_c = json_num(day, "min");
        parsed[count].max_c = json_num(day, "max");
        parsed[count].rain_chance = json_num(day, "rainChance");
        count++;
    }
    char place[sizeof(s_wx.forecast_place)];
    const cJSON *location = cJSON_GetObjectItemCaseSensitive(root, "location");
    json_str(location, "name", place, sizeof(place));
    cJSON_Delete(root);

    xSemaphoreTake(s_lock, portMAX_DELAY);
    s_wx.days = count;
    memcpy(s_wx.day, parsed, sizeof(parsed));
    if (place[0] != '\0') {
        snprintf(s_wx.forecast_place, sizeof(s_wx.forecast_place), "%s", place);
    }
    s_seq++;
    xSemaphoreGive(s_lock);
    ESP_LOGI(TAG, "forecast.json %d days", count);
}

static bool fetch_conditions(void)
{
    weather_t wx = {0};
    int n = http_get(DISPLAY_URL);
    if (n > 0 && s_body[0] == '{' && parse_display_json(&wx)) {
        ESP_LOGI(TAG, "display.json %.1f", wx.out_temp.value);
        publish_weather(&wx);
        return true;
    }
    n = http_get(RSS_URL);
    if (n > 0 && parse_rss(&wx)) {
        ESP_LOGI(TAG, "rss.xml %.1f", wx.out_temp.value);
        publish_weather(&wx);
        return true;
    }
    return false;
}

static void station_task(void *arg)
{
    (void)arg;
    esp_err_t err = nvs_flash_init();
    if (err == ESP_ERR_NVS_NO_FREE_PAGES || err == ESP_ERR_NVS_NEW_VERSION_FOUND) {
        ESP_ERROR_CHECK(nvs_flash_erase());
        ESP_ERROR_CHECK(nvs_flash_init());
    }

    char ssid[33];
    char pass[65];
    if (!load_credentials(ssid, sizeof(ssid), pass, sizeof(pass))) {
        ESP_LOGW(TAG, "no Wi-Fi credentials");
        publish_status("Wi-Fi not set");
        vTaskDelete(NULL);
        return;
    }

    publish_status("Joining Wi-Fi");
    ESP_LOGI(TAG, "joining %s", ssid);
    if (!join_wifi(ssid, pass)) {
        publish_status("Wi-Fi failed");
    }

    bool have = false;
    int64_t next_forecast = 0;
    while (true) {
        EventBits_t bits = xEventGroupWaitBits(s_wifi, WIFI_CONNECTED_BIT, pdFALSE, pdTRUE, 0);
        if ((bits & WIFI_CONNECTED_BIT) == 0) {
            if (!have) {
                publish_status("Joining Wi-Fi");
            }
            vTaskDelay(pdMS_TO_TICKS(5000));
            continue;
        }
        start_clock();
        if (!have) {
            publish_status("Fetching station");
        }
        if (fetch_conditions()) {
            have = true;
        } else if (!have) {
            publish_status("Station unavailable");
        }
        int64_t now = esp_timer_get_time() / 1000;
        if (now >= next_forecast) {
            if (http_get(FORECAST_URL) > 0 && s_body[0] == '{') {
                merge_forecast();
            }
            next_forecast = now + FORECAST_MS;
        }
        vTaskDelay(pdMS_TO_TICKS(CONDITIONS_MS));
    }
}

void station_start(void)
{
    s_lock = xSemaphoreCreateMutex();
    snprintf(s_wx.status, sizeof(s_wx.status), "Starting");
    const BaseType_t created = xTaskCreatePinnedToCore(station_task, "station", 20480, NULL, 4, NULL, 0);
    if (created != pdPASS) {
        ESP_LOGE(TAG, "station task create failed");
    }
}
