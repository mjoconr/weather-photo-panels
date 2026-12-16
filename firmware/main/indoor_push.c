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

void indoor_push_reading(const bme280_reading_t *r)
{
    if (WEATHER_INDOOR_PUSH_URL[0] == '\0' || !r->valid || !wifi_setup_connected()) {
        return;
    }
    char body[200];
    int n;
    if (r->has_humidity) {
        n = snprintf(body, sizeof(body),
                     "{\"sensor\":\"%s\",\"inTemp\":%.2f,\"inHumidity\":%.1f,\"pressure\":%.2f}",
                     WEATHER_INDOOR_PUSH_SENSOR, r->temp_c, r->humidity, r->pressure_hpa);
    } else {
        n = snprintf(body, sizeof(body), "{\"sensor\":\"%s\",\"inTemp\":%.2f,\"pressure\":%.2f}",
                     WEATHER_INDOOR_PUSH_SENSOR, r->temp_c, r->pressure_hpa);
    }
    if (n <= 0 || n >= (int)sizeof(body)) {
        return;
    }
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
    if (WEATHER_INDOOR_PUSH_TOKEN[0] != '\0') {
        char auth[160];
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
