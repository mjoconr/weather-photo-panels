/* bme280.c: 4.3" indoor readings for the Now/Pressure "Inside" values and the
 * optional WeeWX push.
 *
 * Since main added the shared sensor driver (p4_sensors.c) on the 4.3" P5
 * plug, that driver owns the sensor I2C bus (I2C_NUM_1, SCL GPIO17, SDA
 * GPIO18). It probes the legacy PiicoDev BME280 at 0x77/0x76 and the Galah
 * Universal Sensor PCB (SHT40 0x44, BMP388/SPL06 0x77), and polls them.
 * A second driver creating the same bus would fail, and two drivers talking
 * to the same chip would fight, so this file no longer touches I2C. Every
 * WEATHER_BME280_PERIOD_S seconds (default 30) it takes the latest reading
 * from p4_sensors: the BME280 if one is fitted, otherwise the SHT40
 * temperature and humidity with the BMP388 pressure. A reading is dropped
 * once no fresh sensor reading has arrived for 3 periods (90 s by default).
 * With no sensor the panel runs as before. */
#include "bme280.h"

#include <string.h>

#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "p4_sensors.h"
#include "sdkconfig.h"

#if CONFIG_WEATHER_INDOOR_PUSH
#include "indoor_push.h"
#endif

static const char *TAG = "bme280";

#define READ_PERIOD_MS (CONFIG_WEATHER_BME280_PERIOD_S * 1000)
#define STALE_MS (3 * READ_PERIOD_MS)

static SemaphoreHandle_t s_lock;
static bme280_reading_t s_reading;
static int64_t s_last_fresh_ms; /* last time a fresh sensor reading was seen */
static bool s_have_fresh;

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

/* Latest indoor reading from the shared driver. */
static bool sample(bme280_reading_t *out)
{
    float t = 0, h = 0, p = 0;
    memset(out, 0, sizeof(*out));
    if (p4_sensors_get_bme280(&t, &h, &p)) {
        out->temp_c = t;
        out->humidity = h;
        out->has_humidity = true;
        out->pressure_hpa = p;
        out->has_pressure = true;
        out->chip_id = 0x60;
        strlcpy(out->source, "bme280", sizeof(out->source));
        return true;
    }
    if (p4_sensors_get_sht40(&t, &h)) {
        out->temp_c = t;
        out->humidity = h;
        out->has_humidity = true;
        if (p4_sensors_get_bmp388(NULL, &p)) {
            out->pressure_hpa = p;
            out->has_pressure = true;
        }
        strlcpy(out->source, "sht40", sizeof(out->source));
        return true;
    }
    return false;
}

static void publish(const bme280_reading_t *r)
{
    xSemaphoreTake(s_lock, portMAX_DELAY);
    uint32_t seq = s_reading.seq + 1;
    bool changed = r->valid != s_reading.valid || r->temp_c != s_reading.temp_c ||
                   r->humidity != s_reading.humidity || r->pressure_hpa != s_reading.pressure_hpa;
    s_reading = *r;
    s_reading.seq = changed ? seq : seq - 1;
    xSemaphoreGive(s_lock);
}

uint32_t bme280_get(bme280_reading_t *out)
{
    if (s_lock == NULL) {
        memset(out, 0, sizeof(*out));
        return 0;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    *out = s_reading;
    xSemaphoreGive(s_lock);
    if (out->valid && now_ms() - out->read_ms > STALE_MS) {
        out->valid = false;
    }
    return out->seq;
}

static void sensor_task(void *arg)
{
    (void)arg;
    int64_t last_log = 0;
    bool was_valid = false;
    while (true) {
        bme280_reading_t r;
        int64_t now = now_ms();
        if (sample(&r)) {
            r.valid = true;
            r.read_ms = now;
            s_last_fresh_ms = now;
            s_have_fresh = true;
            publish(&r);
            if (!was_valid || now - last_log >= 5 * 60 * 1000) {
                ESP_LOGI(TAG, "indoor %.1f C, %.0f %%RH, %.1f hPa (%s)", r.temp_c,
                         r.has_humidity ? r.humidity : 0.0f, r.has_pressure ? r.pressure_hpa : 0.0f, r.source);
                last_log = now;
            }
            was_valid = true;
#if CONFIG_WEATHER_INDOOR_PUSH
            indoor_push_reading(&r);
#endif
        } else if (was_valid && (!s_have_fresh || now - s_last_fresh_ms > STALE_MS)) {
            bme280_reading_t none = {0};
            publish(&none);
            ESP_LOGW(TAG, "no fresh indoor sensor reading for %d s; back to the station values",
                     (int)(STALE_MS / 1000));
            was_valid = false;
        }
        /* Once per period, so a push goes out at most once per period. */
        vTaskDelay(pdMS_TO_TICKS(READ_PERIOD_MS));
    }
}

void bme280_start(void)
{
    s_lock = xSemaphoreCreateMutex();
    if (s_lock == NULL) {
        ESP_LOGW(TAG, "no mutex; indoor sensor display off");
        return;
    }
    if (xTaskCreatePinnedToCore(sensor_task, "bme280", 6144, NULL, 3, NULL, 0) != pdPASS) {
        ESP_LOGW(TAG, "sensor task create failed");
        vSemaphoreDelete(s_lock);
        s_lock = NULL;
    }
}
