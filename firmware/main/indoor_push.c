#include "indoor_push.h"

#include <stdio.h>
#include <string.h>

#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "wifi_setup.h"

/* wifi_secret.h (gitignored) sets the destination:
 *   #define WEATHER_INDOOR_PUSH_URL    "http://weather.example.lan/indoor"
 *   #define WEATHER_INDOOR_PUSH_TOKEN  "..."     (optional bearer token)
 *   #define WEATHER_INDOOR_PUSH_SENSOR "panel43" (optional name)
 * When a define is missing the push does nothing (empty URL), sends no
 * Authorization header (empty token) and names the sensor "panel".
 */
#if __has_include("wifi_secret.h")
#include "wifi_secret.h"
#endif

#ifndef WEATHER_INDOOR_PUSH_URL
#define WEATHER_INDOOR_PUSH_URL ""
#endif
#ifndef WEATHER_INDOOR_PUSH_TOKEN
#define WEATHER_INDOOR_PUSH_TOKEN ""
#endif
#ifndef WEATHER_INDOOR_PUSH_SENSOR
#define WEATHER_INDOOR_PUSH_SENSOR "panel"
#endif

static const char *TAG = "indoor_push";
static bool s_last_ok = true;
static int64_t s_last_log_ms;

/* Copy a JSON string value, escaping quotes, backslashes and control bytes. */
static void json_escape(const char *in, char *out, size_t out_len)
{
    size_t o = 0;
    for (const unsigned char *p = (const unsigned char *)in; *p != '\0'; p++) {
        char esc[8];
        const char *piece = esc;
        if (*p == '"' || *p == '\\') {
            esc[0] = '\\';
            esc[1] = (char)*p;
            esc[2] = '\0';
        } else if (*p < 0x20) {
            snprintf(esc, sizeof(esc), "\\u%04x", *p);
        } else {
            esc[0] = (char)*p;
            esc[1] = '\0';
        }
        size_t n = strlen(piece);
        if (o + n + 1 > out_len) {
            break;
        }
        memcpy(out + o, piece, n);
        o += n;
    }
    out[o] = '\0';
}

void indoor_push_reading(const bme280_reading_t *r)
{
    if (WEATHER_INDOOR_PUSH_URL[0] == '\0' || !r->valid || !wifi_setup_connected()) {
        return;
    }
    char sensor[64];
    json_escape(WEATHER_INDOOR_PUSH_SENSOR, sensor, sizeof(sensor));
    char body[240];
    int n = snprintf(body, sizeof(body), "{\"sensor\":\"%s\",\"inTemp\":%.2f", sensor, r->temp_c);
    if (n <= 0 || n >= (int)sizeof(body)) {
        return;
    }
    if (r->has_humidity) {
        int k = snprintf(body + n, sizeof(body) - n, ",\"inHumidity\":%.1f", r->humidity);
        if (k <= 0 || n + k >= (int)sizeof(body)) {
            return;
        }
        n += k;
    }
    if (r->has_pressure) {
        int k = snprintf(body + n, sizeof(body) - n, ",\"pressure\":%.2f", r->pressure_hpa);
        if (k <= 0 || n + k >= (int)sizeof(body)) {
            return;
        }
        n += k;
    }
    if (n + 2 > (int)sizeof(body)) {
        return;
    }
    body[n++] = '}';
    body[n] = '\0';

    esp_http_client_config_t cfg = {
        .url = WEATHER_INDOOR_PUSH_URL,
        .method = HTTP_METHOD_POST,
        .timeout_ms = 5000,
    };
    esp_http_client_handle_t client = esp_http_client_init(&cfg);
    if (client == NULL) {
        return;
    }
    esp_http_client_set_header(client, "Content-Type", "application/json");
    char auth[160];
    if (WEATHER_INDOOR_PUSH_TOKEN[0] != '\0') {
        snprintf(auth, sizeof(auth), "Bearer %s", WEATHER_INDOOR_PUSH_TOKEN);
        esp_http_client_set_header(client, "Authorization", auth);
    }
    esp_http_client_set_post_field(client, body, n);
    esp_err_t err = esp_http_client_perform(client);
    int status = err == ESP_OK ? esp_http_client_get_status_code(client) : 0;
    esp_http_client_cleanup(client);

    bool ok = err == ESP_OK && status >= 200 && status < 300;
    int64_t now = esp_timer_get_time() / 1000;
    /* Log state changes, and a reminder every 10 minutes while failing. */
    if (ok != s_last_ok || (!ok && now - s_last_log_ms > 10 * 60 * 1000)) {
        if (ok) {
            ESP_LOGI(TAG, "indoor push OK (HTTP %d)", status);
        } else {
            ESP_LOGW(TAG, "indoor push failed: %s, HTTP %d", esp_err_to_name(err), status);
        }
        s_last_log_ms = now;
    }
    s_last_ok = ok;
}
