/* p4_sensors.c: PiicoDev BME280 and VEML6030 on the P4 7" CN3 plug or the
 * 4.3" P5 plug.
 *
 * Both sensors are optional. Each is probed on its own at boot; when one is
 * found it is polled from a background task (VEML6030 every 2 s for
 * auto-dimming, BME280 every 10 s) and the latest reading is published for
 * p4_sensors_get_*(). After 3 failed reads in a row a sensor's reading is
 * marked stale, so the UI and backlight fall back; it becomes fresh again on
 * the next good read. With neither sensor found, no task is started.
 *
 * On the 7" CN3 shares the GT911 touch bus (I2C port 1, SDA GPIO7, SCL GPIO8),
 * so every transaction here goes through the I2C master driver, which
 * serialises it with the touch reads; the 4.3" P5 has its own I2C bus
 * (I2C_NUM_1, SCL GPIO17, SDA GPIO18). Nothing here touches LVGL or the
 * display.
 *
 * BME280: chip id 0xD0 must read 0x60. Forced mode, oversampling x1 on all
 * three, compensation with the Bosch integer formulas from the datasheet.
 * VEML6030: ALS_CONF (0x00) = 0x0800 (gain 2x, IT 100 ms, power on), ALS
 * data at 0x04. Resolution 0.0288 lx/count for that setting (range about
 * 0-1887 lx), chosen for the recessed chin aperture, which sees little light. */
#include "p4_sensors.h"

#include <inttypes.h>
#include <stdio.h>
#include <string.h>

#include "esp_timer.h"

#include "esp_log.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"

static const char *TAG = "sensors";

#define SENSOR_HZ 100000
#define XFER_MS 50
#define TICK_MS 2000          /* VEML6030 poll period */
#define BME_EVERY_TICKS 5     /* BME280 every 10 s */
#define STALE_AFTER_FAILS 3
#define SUMMARY_MS 600000     /* one summary log line every 10 min */

/* ---- BME280 ---- */
#define BME280_REG_ID 0xD0
#define BME280_REG_RESET 0xE0
#define BME280_REG_CALIB00 0x88
#define BME280_REG_CALIB26 0xE1
#define BME280_REG_CTRL_HUM 0xF2
#define BME280_REG_STATUS 0xF3
#define BME280_REG_CTRL_MEAS 0xF4
#define BME280_REG_CONFIG 0xF5
#define BME280_REG_DATA 0xF7
#define BME280_CHIP_ID 0x60

typedef struct {
    uint16_t t1;
    int16_t t2, t3;
    uint16_t p1;
    int16_t p2, p3, p4, p5, p6, p7, p8, p9;
    uint8_t h1;
    int16_t h2;
    uint8_t h3;
    int16_t h4, h5;
    int8_t h6;
} bme280_cal_t;

static i2c_master_dev_handle_t s_bme;
static uint8_t s_bme_addr;
static bme280_cal_t s_cal;
static int32_t s_t_fine;

static i2c_master_dev_handle_t s_veml;
static uint8_t s_veml_addr;

/* Published readings, guarded by s_lock. */
static SemaphoreHandle_t s_lock;
typedef struct {
    bool present;
    bool valid;
    int fails;
    float a, b, c;
} reading_t;
static reading_t s_bme_r;  /* a: temp C, b: %RH, c: hPa */
static reading_t s_veml_r; /* a: lux, b: raw ALS count */

static void publish(reading_t *r, bool ok, float a, float b, float c, const char *name, uint8_t addr)
{
    bool was_valid, now_valid;
    int fails_before;
    xSemaphoreTake(s_lock, portMAX_DELAY);
    was_valid = r->valid;
    fails_before = r->fails;
    if (ok) {
        r->a = a;
        r->b = b;
        r->c = c;
        r->fails = 0;
        r->valid = true;
    } else if (r->fails < STALE_AFTER_FAILS) {
        if (++r->fails >= STALE_AFTER_FAILS) {
            r->valid = false;
        }
    }
    now_valid = r->valid;
    xSemaphoreGive(s_lock);
    if (was_valid && !now_valid) {
        ESP_LOGW(TAG, "%s (0x%02x): %d reads in a row failed, reading marked stale", name, addr, STALE_AFTER_FAILS);
    } else if (!was_valid && now_valid && fails_before > 0) {
        ESP_LOGI(TAG, "%s (0x%02x): reading fresh again", name, addr);
    }
}

static bool fetch(const reading_t *r, float *a, float *b, float *c)
{
    bool ok;
    if (!s_lock) {
        return false;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    ok = r->present && r->valid;
    if (ok) {
        if (a) {
            *a = r->a;
        }
        if (b) {
            *b = r->b;
        }
        if (c) {
            *c = r->c;
        }
    }
    xSemaphoreGive(s_lock);
    return ok;
}

bool p4_sensors_get_bme280(float *temp_c, float *rh_pct, float *pressure_hpa)
{
    return fetch(&s_bme_r, temp_c, rh_pct, pressure_hpa);
}

bool p4_sensors_get_veml6030(float *lux)
{
    return fetch(&s_veml_r, lux, NULL, NULL);
}

bool p4_sensors_get_veml6030_raw(uint16_t *raw, float *lux)
{
    float r = 0;
    if (!fetch(&s_veml_r, lux, &r, NULL)) {
        return false;
    }
    if (raw) {
        *raw = (uint16_t)r;
    }
    return true;
}

static esp_err_t add_dev(i2c_master_bus_handle_t bus, uint8_t addr, i2c_master_dev_handle_t *dev)
{
    const i2c_device_config_t cfg = {
        .dev_addr_length = I2C_ADDR_BIT_LEN_7,
        .device_address = addr,
        .scl_speed_hz = SENSOR_HZ,
    };
    return i2c_master_bus_add_device(bus, &cfg, dev);
}

static esp_err_t reg_read(i2c_master_dev_handle_t dev, uint8_t reg, uint8_t *buf, size_t len)
{
    return i2c_master_transmit_receive(dev, &reg, 1, buf, len, XFER_MS);
}

static esp_err_t reg_write(i2c_master_dev_handle_t dev, uint8_t reg, uint8_t val)
{
    const uint8_t b[2] = {reg, val};
    return i2c_master_transmit(dev, b, sizeof(b), XFER_MS);
}

static void i2c_scan(i2c_master_bus_handle_t bus)
{
    char list[160];
    size_t used = 0;
    int n = 0;
    list[0] = '\0';
    for (uint8_t addr = 0x08; addr <= 0x77; ++addr) {
        if (i2c_master_probe(bus, addr, XFER_MS) == ESP_OK) {
            ESP_LOGI(TAG, "i2c scan: found 0x%02x", addr);
            ++n;
            if (used + 6 < sizeof(list)) {
                used += snprintf(list + used, sizeof(list) - used, "%s0x%02x", used ? " " : "", addr);
            }
        }
    }
    ESP_LOGI(TAG, "i2c scan: %d device(s) on I2C port 1 (SDA GPIO7, SCL GPIO8): %s", n, n ? list : "none");
}

static uint16_t le16(const uint8_t *p) { return (uint16_t)(p[0] | (p[1] << 8)); }

static bool bme280_init(i2c_master_bus_handle_t bus)
{
    static const uint8_t addrs[] = {0x77, 0x76};
    for (size_t i = 0; i < sizeof(addrs); ++i) {
        if (i2c_master_probe(bus, addrs[i], XFER_MS) != ESP_OK) {
            continue;
        }
        i2c_master_dev_handle_t dev = NULL;
        if (add_dev(bus, addrs[i], &dev) != ESP_OK) {
            continue;
        }
        uint8_t id = 0;
        esp_err_t err = reg_read(dev, BME280_REG_ID, &id, 1);
        if (err != ESP_OK || id != BME280_CHIP_ID) {
            ESP_LOGW(TAG, "bme280: 0x%02x answered but chip id is 0x%02x (%s), not 0x60", addrs[i], id,
                     esp_err_to_name(err));
            i2c_master_bus_rm_device(dev);
            continue;
        }
        reg_write(dev, BME280_REG_RESET, 0xB6);
        vTaskDelay(pdMS_TO_TICKS(10));
        uint8_t c1[26] = {0}, c2[7] = {0};
        err = reg_read(dev, BME280_REG_CALIB00, c1, sizeof(c1));
        if (err == ESP_OK) {
            err = reg_read(dev, BME280_REG_CALIB26, c2, sizeof(c2));
        }
        if (err == ESP_OK) {
            err = reg_write(dev, BME280_REG_CONFIG, 0x00);
        }
        if (err != ESP_OK) {
            ESP_LOGW(TAG, "bme280: setup at 0x%02x failed (%s)", addrs[i], esp_err_to_name(err));
            i2c_master_bus_rm_device(dev);
            continue;
        }
        s_cal.t1 = le16(&c1[0]);
        s_cal.t2 = (int16_t)le16(&c1[2]);
        s_cal.t3 = (int16_t)le16(&c1[4]);
        s_cal.p1 = le16(&c1[6]);
        s_cal.p2 = (int16_t)le16(&c1[8]);
        s_cal.p3 = (int16_t)le16(&c1[10]);
        s_cal.p4 = (int16_t)le16(&c1[12]);
        s_cal.p5 = (int16_t)le16(&c1[14]);
        s_cal.p6 = (int16_t)le16(&c1[16]);
        s_cal.p7 = (int16_t)le16(&c1[18]);
        s_cal.p8 = (int16_t)le16(&c1[20]);
        s_cal.p9 = (int16_t)le16(&c1[22]);
        s_cal.h1 = c1[25];
        s_cal.h2 = (int16_t)le16(&c2[0]);
        s_cal.h3 = c2[2];
        s_cal.h4 = (int16_t)(((int16_t)(int8_t)c2[3] << 4) | (c2[4] & 0x0F));
        s_cal.h5 = (int16_t)(((int16_t)(int8_t)c2[5] << 4) | (c2[4] >> 4));
        s_cal.h6 = (int8_t)c2[6];
        s_bme = dev;
        s_bme_addr = addrs[i];
        ESP_LOGI(TAG, "bme280: found at 0x%02x, chip id 0x%02x", s_bme_addr, id);
        return true;
    }
    ESP_LOGI(TAG, "bme280: not found at 0x77 or 0x76 (optional, skipped)");
    return false;
}

static int32_t bme280_comp_t(int32_t adc_t)
{
    int32_t v1 = ((((adc_t >> 3) - ((int32_t)s_cal.t1 << 1))) * ((int32_t)s_cal.t2)) >> 11;
    int32_t v2 = (((((adc_t >> 4) - ((int32_t)s_cal.t1)) * ((adc_t >> 4) - ((int32_t)s_cal.t1))) >> 12) *
                  ((int32_t)s_cal.t3)) >> 14;
    s_t_fine = v1 + v2;
    return (s_t_fine * 5 + 128) >> 8; /* 0.01 degC */
}

static uint32_t bme280_comp_p(int32_t adc_p)
{
    int64_t v1 = ((int64_t)s_t_fine) - 128000;
    int64_t v2 = v1 * v1 * (int64_t)s_cal.p6;
    v2 = v2 + ((v1 * (int64_t)s_cal.p5) << 17);
    v2 = v2 + (((int64_t)s_cal.p4) << 35);
    v1 = ((v1 * v1 * (int64_t)s_cal.p3) >> 8) + ((v1 * (int64_t)s_cal.p2) << 12);
    v1 = (((((int64_t)1) << 47) + v1)) * ((int64_t)s_cal.p1) >> 33;
    if (v1 == 0) {
        return 0;
    }
    int64_t p = 1048576 - adc_p;
    p = (((p << 31) - v2) * 3125) / v1;
    v1 = (((int64_t)s_cal.p9) * (p >> 13) * (p >> 13)) >> 25;
    v2 = (((int64_t)s_cal.p8) * p) >> 19;
    p = ((p + v1 + v2) >> 8) + (((int64_t)s_cal.p7) << 4);
    return (uint32_t)p; /* Pa in Q24.8 */
}

static uint32_t bme280_comp_h(int32_t adc_h)
{
    int32_t v = s_t_fine - ((int32_t)76800);
    v = (((((adc_h << 14) - (((int32_t)s_cal.h4) << 20) - (((int32_t)s_cal.h5) * v)) + ((int32_t)16384)) >> 15) *
         (((((((v * ((int32_t)s_cal.h6)) >> 10) * (((v * ((int32_t)s_cal.h3)) >> 11) + ((int32_t)32768))) >> 10) +
            ((int32_t)2097152)) * ((int32_t)s_cal.h2) + 8192) >> 14));
    v = v - (((((v >> 15) * (v >> 15)) >> 7) * ((int32_t)s_cal.h1)) >> 4);
    v = v < 0 ? 0 : v;
    v = v > 419430400 ? 419430400 : v;
    return (uint32_t)(v >> 12); /* %RH in Q22.10 */
}

static bool bme280_read_log(bool verbose)
{
    if (!s_bme) {
        return false;
    }
    esp_err_t err = reg_write(s_bme, BME280_REG_CTRL_HUM, 0x01); /* humidity x1 */
    if (err == ESP_OK) {
        err = reg_write(s_bme, BME280_REG_CTRL_MEAS, 0x25); /* temp x1, press x1, forced */
    }
    for (int i = 0; err == ESP_OK && i < 20; ++i) {
        vTaskDelay(pdMS_TO_TICKS(5));
        uint8_t st = 0;
        err = reg_read(s_bme, BME280_REG_STATUS, &st, 1);
        if (err == ESP_OK && !(st & 0x08)) {
            break;
        }
    }
    uint8_t d[8] = {0};
    if (err == ESP_OK) {
        err = reg_read(s_bme, BME280_REG_DATA, d, sizeof(d));
    }
    if (err != ESP_OK) {
        if (s_bme_r.fails == 0) {
            ESP_LOGW(TAG, "bme280: read at 0x%02x failed (%s)", s_bme_addr, esp_err_to_name(err));
        }
        publish(&s_bme_r, false, 0, 0, 0, "bme280", s_bme_addr);
        return false;
    }
    int32_t adc_p = (int32_t)(((uint32_t)d[0] << 12) | ((uint32_t)d[1] << 4) | (d[2] >> 4));
    int32_t adc_t = (int32_t)(((uint32_t)d[3] << 12) | ((uint32_t)d[4] << 4) | (d[5] >> 4));
    int32_t adc_h = (int32_t)(((uint32_t)d[6] << 8) | d[7]);
    if (adc_t == 0x80000) {
        if (s_bme_r.fails == 0) {
            ESP_LOGW(TAG, "bme280: temperature measurement skipped (0x80000)");
        }
        publish(&s_bme_r, false, 0, 0, 0, "bme280", s_bme_addr);
        return false;
    }
    int32_t t = bme280_comp_t(adc_t);
    uint32_t p = bme280_comp_p(adc_p);
    uint32_t h = bme280_comp_h(adc_h);
    publish(&s_bme_r, true, t / 100.0f, (float)(h / 1024.0), (float)(p / 256.0 / 100.0), "bme280", s_bme_addr);
    if (verbose) {
        ESP_LOGI(TAG, "bme280 (0x%02x): %.2f C, %.1f %%RH, %.2f hPa", s_bme_addr, t / 100.0, h / 1024.0,
                 p / 256.0 / 100.0);
    }
    return true;
}

/* ---- VEML6030 ---- */
#define VEML6030_REG_CONF 0x00
#define VEML6030_REG_ALS 0x04
#define VEML6030_LUX_PER_COUNT 0.0288f /* gain 2x, IT 100 ms */

/* Gain and integration time, RAM only (dev tuning via the TCP console).
 * ALS_CONF: gain in bits 12:11 (00 = x1, 01 = x2, 10 = x1/8, 11 = x1/4),
 * integration time in bits 9:6 (0000 100 ms, 0001 200, 0010 400, 0011 800,
 * 1000 50, 1100 25). Datasheet: 0.0036 lx/count at gain 2x, 800 ms, so
 * lx/count = 0.0288 * (2 / gain) * (100 / IT ms). Guarded by s_lock. */
static const struct { const char *name; float gain; uint16_t bits; } VEML_GAINS[] = {
    {"1/8", 0.125f, 0x1000}, {"1/4", 0.25f, 0x1800}, {"1", 1.0f, 0x0000}, {"2", 2.0f, 0x0800},
};
static const struct { int ms; uint16_t bits; } VEML_ITS[] = {
    {25, 0x0300}, {50, 0x0200}, {100, 0x0000}, {200, 0x0040}, {400, 0x0080}, {800, 0x00C0},
};
static int s_veml_gain = 3; /* index into VEML_GAINS: 2x */
static int s_veml_it = 2;   /* index into VEML_ITS: 100 ms */

static float veml_lux_per_count(void)
{
    return VEML6030_LUX_PER_COUNT * (2.0f / VEML_GAINS[s_veml_gain].gain) * (100.0f / (float)VEML_ITS[s_veml_it].ms);
}

static esp_err_t veml_write_conf(void)
{
    uint16_t conf = VEML_GAINS[s_veml_gain].bits | VEML_ITS[s_veml_it].bits;
    const uint8_t cfg[3] = {VEML6030_REG_CONF, (uint8_t)(conf & 0xff), (uint8_t)(conf >> 8)};
    return i2c_master_transmit(s_veml, cfg, sizeof(cfg), XFER_MS);
}

bool p4_sensors_get_veml6030_config(char *gain, size_t gain_len, int *it_ms)
{
    if (!s_lock || !s_veml) {
        return false;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    if (gain && gain_len) {
        snprintf(gain, gain_len, "%s", VEML_GAINS[s_veml_gain].name);
    }
    if (it_ms) {
        *it_ms = VEML_ITS[s_veml_it].ms;
    }
    xSemaphoreGive(s_lock);
    return true;
}

bool p4_sensors_set_veml6030(const char *gain, int it_ms)
{
    if (!s_lock || !s_veml) {
        return false;
    }
    int g = -1, t = -1;
    if (gain) {
        for (size_t i = 0; i < sizeof(VEML_GAINS) / sizeof(VEML_GAINS[0]); ++i) {
            if (strcmp(gain, VEML_GAINS[i].name) == 0) {
                g = (int)i;
            }
        }
        if (g < 0) {
            return false;
        }
    }
    if (it_ms != 0) {
        for (size_t i = 0; i < sizeof(VEML_ITS) / sizeof(VEML_ITS[0]); ++i) {
            if (it_ms == VEML_ITS[i].ms) {
                t = (int)i;
            }
        }
        if (t < 0) {
            return false;
        }
    }
    bool ok;
    xSemaphoreTake(s_lock, portMAX_DELAY);
    int old_g = s_veml_gain, old_t = s_veml_it;
    if (g >= 0) {
        s_veml_gain = g;
    }
    if (t >= 0) {
        s_veml_it = t;
    }
    ok = veml_write_conf() == ESP_OK;
    if (!ok) {
        s_veml_gain = old_g;
        s_veml_it = old_t;
    } else {
        s_veml_r.valid = false; /* the old reading used the old scale */
        s_veml_r.fails = 0;
    }
    float lpc = veml_lux_per_count();
    int gi = s_veml_gain, ti = s_veml_it;
    xSemaphoreGive(s_lock);
    if (ok) {
        ESP_LOGI(TAG, "veml6030: gain %s, IT %d ms, %.4f lux/count", VEML_GAINS[gi].name, VEML_ITS[ti].ms, lpc);
    } else {
        ESP_LOGW(TAG, "veml6030: config write failed");
    }
    return ok;
}

static bool veml6030_init(i2c_master_bus_handle_t bus)
{
    static const uint8_t addrs[] = {0x10, 0x48};
    for (size_t i = 0; i < sizeof(addrs); ++i) {
        if (i2c_master_probe(bus, addrs[i], XFER_MS) != ESP_OK) {
            continue;
        }
        i2c_master_dev_handle_t dev = NULL;
        if (add_dev(bus, addrs[i], &dev) != ESP_OK) {
            continue;
        }
        /* ALS_CONF word 0x0800, little-endian on the wire. */
        const uint8_t cfg[3] = {VEML6030_REG_CONF, 0x00, 0x08};
        esp_err_t err = i2c_master_transmit(dev, cfg, sizeof(cfg), XFER_MS);
        if (err != ESP_OK) {
            ESP_LOGW(TAG, "veml6030: config at 0x%02x failed (%s)", addrs[i], esp_err_to_name(err));
            i2c_master_bus_rm_device(dev);
            continue;
        }
        s_veml = dev;
        s_veml_addr = addrs[i];
        ESP_LOGI(TAG, "veml6030: found at 0x%02x, ALS_CONF 0x0800 (gain 2x, 100 ms)", s_veml_addr);
        vTaskDelay(pdMS_TO_TICKS(150)); /* first integration after power-on */
        return true;
    }
    ESP_LOGI(TAG, "veml6030: not found at 0x10 or 0x48 (optional, skipped)");
    return false;
}

static bool veml6030_read_log(bool verbose)
{
    if (!s_veml) {
        return false;
    }
    uint8_t reg = VEML6030_REG_ALS, d[2] = {0};
    xSemaphoreTake(s_lock, portMAX_DELAY); /* keep a console gain change out of a read */
    esp_err_t err = i2c_master_transmit_receive(s_veml, &reg, 1, d, sizeof(d), XFER_MS);
    xSemaphoreGive(s_lock);
    if (err != ESP_OK) {
        if (s_veml_r.fails == 0) {
            ESP_LOGW(TAG, "veml6030: read at 0x%02x failed (%s)", s_veml_addr, esp_err_to_name(err));
        }
        publish(&s_veml_r, false, 0, 0, 0, "veml6030", s_veml_addr);
        return false;
    }
    uint16_t raw = le16(d);
    xSemaphoreTake(s_lock, portMAX_DELAY);
    float lux = raw * veml_lux_per_count();
    xSemaphoreGive(s_lock);
    publish(&s_veml_r, true, lux, (float)raw, 0, "veml6030", s_veml_addr);
    if (verbose) {
        ESP_LOGI(TAG, "veml6030 (0x%02x): ALS raw %u, %.1f lux", s_veml_addr, raw, lux);
    }
    return true;
}

static void sensor_task(void *arg)
{
    (void)arg;
    unsigned tick = 0;
    int64_t last_summary = esp_timer_get_time() / 1000;
    while (true) {
        vTaskDelay(pdMS_TO_TICKS(TICK_MS));
        ++tick;
        veml6030_read_log(false);
        if (tick % BME_EVERY_TICKS == 0) {
            bme280_read_log(false);
        }
        int64_t now = esp_timer_get_time() / 1000;
        if (now - last_summary >= SUMMARY_MS) {
            last_summary = now;
            float t, h, p, lux;
            char bme[64] = "bme280: not fitted", veml[48] = "veml6030: not fitted";
            if (s_bme_r.present) {
                if (p4_sensors_get_bme280(&t, &h, &p)) {
                    snprintf(bme, sizeof(bme), "bme280: %.2f C, %.1f %%RH, %.2f hPa", t, h, p);
                } else {
                    snprintf(bme, sizeof(bme), "bme280: stale");
                }
            }
            if (s_veml_r.present) {
                if (p4_sensors_get_veml6030(&lux)) {
                    snprintf(veml, sizeof(veml), "veml6030: %.1f lux", lux);
                } else {
                    snprintf(veml, sizeof(veml), "veml6030: stale");
                }
            }
            ESP_LOGI(TAG, "summary: %s; %s", bme, veml);
        }
    }
}

void p4_sensors_start(i2c_master_bus_handle_t bus)
{
    if (!bus) {
        ESP_LOGW(TAG, "no I2C bus, skipping sensor check");
        return;
    }
    if (!s_lock) {
        s_lock = xSemaphoreCreateMutex();
        if (!s_lock) {
            ESP_LOGW(TAG, "no mutex, skipping sensor check");
            return;
        }
    }
    i2c_scan(bus);
    bool bme = bme280_init(bus);
    bool veml = veml6030_init(bus);
    s_bme_r.present = bme;
    s_veml_r.present = veml;
    if (bme) {
        bme280_read_log(true);
    }
    if (veml) {
        veml6030_read_log(true);
    }
    if (!bme && !veml) {
        ESP_LOGI(TAG, "no PiicoDev sensors on CN3: sensor polling off");
        return;
    }
    if (xTaskCreate(sensor_task, "sensors", 4096, NULL, 2, NULL) != pdPASS) {
        ESP_LOGW(TAG, "sensor task did not start");
    }
}
