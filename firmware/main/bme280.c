#include "bme280.h"

#include <string.h>

#include "driver/i2c_master.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "sdkconfig.h"

#if CONFIG_WEATHER_INDOOR_PUSH
#include "indoor_push.h"
#endif

static const char *TAG = "bme280";

#define BME280_ADDR_LOW 0x76
#define BME280_ADDR_HIGH 0x77
#define BME280_SCL_HZ 100000
#define BME280_XFER_TIMEOUT_MS 50
#define BME280_PROBE_TIMEOUT_MS 20

#define REG_CALIB_00 0x88 /* dig_T1..dig_P9, 24 bytes (0x88..0x9F) */
#define REG_CHIP_ID 0xD0
#define REG_RESET 0xE0
#define REG_CALIB_26 0xE1 /* dig_H2..dig_H6, 7 bytes */
#define REG_CTRL_HUM 0xF2
#define REG_STATUS 0xF3
#define REG_CTRL_MEAS 0xF4
#define REG_CONFIG 0xF5
#define REG_DATA 0xF7 /* press[3], temp[3], hum[2] */
#define REG_CALIB_H1 0xA1

#define CHIP_ID_BME280 0x60
#define CHIP_ID_BMP280 0x58

#define READ_PERIOD_MS (CONFIG_WEATHER_BME280_PERIOD_S * 1000)
#define PROBE_PERIOD_MS 10000
#define STALE_MS (3 * READ_PERIOD_MS)

/* Calibration data, names as in the Bosch BME280 datasheet. */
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
} calib_t;

static i2c_master_bus_handle_t s_bus;
static i2c_master_dev_handle_t s_dev;
static uint8_t s_addr;
static uint8_t s_chip_id;
static calib_t s_cal;
static int32_t s_t_fine;
static SemaphoreHandle_t s_lock;
static bme280_reading_t s_reading;
static bool s_reported_missing;

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

static esp_err_t reg_read(uint8_t reg, uint8_t *dst, size_t len)
{
    return i2c_master_transmit_receive(s_dev, &reg, 1, dst, len, BME280_XFER_TIMEOUT_MS);
}

static esp_err_t reg_write(uint8_t reg, uint8_t value)
{
    const uint8_t buf[2] = {reg, value};
    return i2c_master_transmit(s_dev, buf, sizeof(buf), BME280_XFER_TIMEOUT_MS);
}

static uint16_t u16le(const uint8_t *p)
{
    return (uint16_t)(p[0] | (p[1] << 8));
}

static int16_t s16le(const uint8_t *p)
{
    return (int16_t)u16le(p);
}

static bool read_calibration(void)
{
    uint8_t c[24];
    uint8_t h1;
    uint8_t h[7];
    if (reg_read(REG_CALIB_00, c, sizeof(c)) != ESP_OK || reg_read(REG_CALIB_H1, &h1, 1) != ESP_OK ||
        reg_read(REG_CALIB_26, h, sizeof(h)) != ESP_OK) {
        return false;
    }
    s_cal.t1 = u16le(&c[0]);
    s_cal.t2 = s16le(&c[2]);
    s_cal.t3 = s16le(&c[4]);
    s_cal.p1 = u16le(&c[6]);
    s_cal.p2 = s16le(&c[8]);
    s_cal.p3 = s16le(&c[10]);
    s_cal.p4 = s16le(&c[12]);
    s_cal.p5 = s16le(&c[14]);
    s_cal.p6 = s16le(&c[16]);
    s_cal.p7 = s16le(&c[18]);
    s_cal.p8 = s16le(&c[20]);
    s_cal.p9 = s16le(&c[22]);
    s_cal.h1 = h1;
    s_cal.h2 = s16le(&h[0]);
    s_cal.h3 = h[2];
    s_cal.h4 = (int16_t)(((int8_t)h[3] * 16) | (h[4] & 0x0F));
    s_cal.h5 = (int16_t)(((int8_t)h[5] * 16) | (h[4] >> 4));
    s_cal.h6 = (int8_t)h[6];
    return s_cal.t1 != 0 && s_cal.t1 != 0xFFFF;
}

/* Compensation formulas: Bosch BME280 datasheet, section 4.2.3 (floating point). */
static double compensate_temp(int32_t adc_t)
{
    double v1 = ((double)adc_t / 16384.0 - (double)s_cal.t1 / 1024.0) * (double)s_cal.t2;
    double v2 = ((double)adc_t / 131072.0 - (double)s_cal.t1 / 8192.0);
    v2 = v2 * v2 * (double)s_cal.t3;
    s_t_fine = (int32_t)(v1 + v2);
    return (v1 + v2) / 5120.0;
}

static double compensate_press(int32_t adc_p)
{
    double v1 = (double)s_t_fine / 2.0 - 64000.0;
    double v2 = v1 * v1 * (double)s_cal.p6 / 32768.0;
    v2 = v2 + v1 * (double)s_cal.p5 * 2.0;
    v2 = v2 / 4.0 + (double)s_cal.p4 * 65536.0;
    v1 = ((double)s_cal.p3 * v1 * v1 / 524288.0 + (double)s_cal.p2 * v1) / 524288.0;
    v1 = (1.0 + v1 / 32768.0) * (double)s_cal.p1;
    if (v1 == 0.0) {
        return 0.0;
    }
    double p = 1048576.0 - (double)adc_p;
    p = (p - v2 / 4096.0) * 6250.0 / v1;
    v1 = (double)s_cal.p9 * p * p / 2147483648.0;
    v2 = p * (double)s_cal.p8 / 32768.0;
    return p + (v1 + v2 + (double)s_cal.p7) / 16.0; /* Pa */
}

static double compensate_hum(int32_t adc_h)
{
    double h = (double)s_t_fine - 76800.0;
    h = ((double)adc_h - ((double)s_cal.h4 * 64.0 + (double)s_cal.h5 / 16384.0 * h)) *
        ((double)s_cal.h2 / 65536.0 * (1.0 + (double)s_cal.h6 / 67108864.0 * h *
                                              (1.0 + (double)s_cal.h3 / 67108864.0 * h)));
    h = h * (1.0 - (double)s_cal.h1 * h / 524288.0);
    if (h > 100.0) {
        h = 100.0;
    } else if (h < 0.0) {
        h = 0.0;
    }
    return h;
}

static void detach(void)
{
    if (s_dev != NULL) {
        i2c_master_bus_rm_device(s_dev);
        s_dev = NULL;
    }
    s_addr = 0;
}

/* Probe 0x76 then 0x77, check the chip id, reset and load calibration. */
static bool attach(void)
{
    static const uint8_t addrs[] = {BME280_ADDR_LOW, BME280_ADDR_HIGH};
    uint8_t found[8];
    int n_found = 0;
    for (size_t i = 0; i < sizeof(addrs); i++) {
        if (i2c_master_probe(s_bus, addrs[i], BME280_PROBE_TIMEOUT_MS) == ESP_OK) {
            found[n_found++] = addrs[i];
        }
    }
    if (n_found == 0) {
        /* Log the whole bus once, so a sensor strapped elsewhere or a wiring
         * fault can be told apart from "nothing connected". */
        if (!s_reported_missing) {
            char list[80] = "";
            size_t used = 0;
            for (uint8_t a = 0x08; a <= 0x77; a++) {
                if (i2c_master_probe(s_bus, a, BME280_PROBE_TIMEOUT_MS) == ESP_OK && used < sizeof(list) - 6) {
                    used += (size_t)snprintf(list + used, sizeof(list) - used, " 0x%02x", a);
                }
            }
            ESP_LOGI(TAG, "no BME280 at 0x76/0x77; sensor bus scan:%s", used ? list : " no devices");
            s_reported_missing = true;
        }
        return false;
    }
    for (int i = 0; i < n_found; i++) {
        const i2c_device_config_t dev_cfg = {
            .dev_addr_length = I2C_ADDR_BIT_LEN_7,
            .device_address = found[i],
            .scl_speed_hz = BME280_SCL_HZ,
        };
        if (i2c_master_bus_add_device(s_bus, &dev_cfg, &s_dev) != ESP_OK) {
            s_dev = NULL;
            continue;
        }
        uint8_t id = 0;
        if (reg_read(REG_CHIP_ID, &id, 1) == ESP_OK && (id == CHIP_ID_BME280 || id == CHIP_ID_BMP280)) {
            s_addr = found[i];
            s_chip_id = id;
            break;
        }
        ESP_LOGW(TAG, "device at 0x%02x has chip id 0x%02x, not a BME280/BMP280", found[i], id);
        detach();
    }
    if (s_dev == NULL) {
        return false;
    }
    if (reg_write(REG_RESET, 0xB6) != ESP_OK) {
        detach();
        return false;
    }
    vTaskDelay(pdMS_TO_TICKS(10));
    for (int i = 0; i < 10; i++) {
        uint8_t status = 0;
        if (reg_read(REG_STATUS, &status, 1) == ESP_OK && (status & 0x01) == 0) {
            break;
        }
        vTaskDelay(pdMS_TO_TICKS(2));
    }
    /* Humidity oversampling x1 must be written before ctrl_meas. */
    if (!read_calibration() || reg_write(REG_CTRL_HUM, 0x01) != ESP_OK || reg_write(REG_CONFIG, 0x00) != ESP_OK) {
        ESP_LOGW(TAG, "BME280 at 0x%02x did not initialise", s_addr);
        detach();
        return false;
    }
    ESP_LOGI(TAG, "%s found at 0x%02x (chip id 0x%02x)", s_chip_id == CHIP_ID_BME280 ? "BME280" : "BMP280", s_addr,
             s_chip_id);
    s_reported_missing = false;
    return true;
}

/* Forced mode: one measurement, then the sensor sleeps until the next one. */
static bool measure(bme280_reading_t *out)
{
    if (reg_write(REG_CTRL_MEAS, (1 << 5) | (1 << 2) | 0x01) != ESP_OK) {
        return false;
    }
    vTaskDelay(pdMS_TO_TICKS(10));
    for (int i = 0; i < 10; i++) {
        uint8_t status = 0;
        if (reg_read(REG_STATUS, &status, 1) == ESP_OK && (status & 0x08) == 0) {
            break;
        }
        vTaskDelay(pdMS_TO_TICKS(5));
    }
    uint8_t d[8];
    if (reg_read(REG_DATA, d, sizeof(d)) != ESP_OK) {
        return false;
    }
    int32_t adc_p = (int32_t)(((uint32_t)d[0] << 12) | ((uint32_t)d[1] << 4) | (d[2] >> 4));
    int32_t adc_t = (int32_t)(((uint32_t)d[3] << 12) | ((uint32_t)d[4] << 4) | (d[5] >> 4));
    int32_t adc_h = (int32_t)(((uint32_t)d[6] << 8) | d[7]);
    if (adc_t == 0x80000 || adc_p == 0x80000) {
        return false; /* skipped measurement */
    }
    out->temp_c = (float)compensate_temp(adc_t);
    out->pressure_hpa = (float)(compensate_press(adc_p) / 100.0);
    out->has_humidity = s_chip_id == CHIP_ID_BME280 && adc_h != 0x8000;
    out->humidity = out->has_humidity ? (float)compensate_hum(adc_h) : 0.0f;
    if (out->temp_c < -40.0f || out->temp_c > 85.0f || out->pressure_hpa < 300.0f || out->pressure_hpa > 1100.0f) {
        return false;
    }
    return true;
}

static void publish(const bme280_reading_t *r)
{
    xSemaphoreTake(s_lock, portMAX_DELAY);
    uint32_t seq = s_reading.seq + 1;
    s_reading = *r;
    s_reading.seq = seq;
    xSemaphoreGive(s_lock);
}

static void set_invalid(void)
{
    xSemaphoreTake(s_lock, portMAX_DELAY);
    if (s_reading.valid) {
        s_reading.valid = false;
        s_reading.seq++;
    }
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
    int failures = 0;
    int64_t last_log = 0;
    while (true) {
        if (s_dev == NULL && !attach()) {
            vTaskDelay(pdMS_TO_TICKS(PROBE_PERIOD_MS));
            continue;
        }
        bme280_reading_t r = {0};
        if (measure(&r)) {
            failures = 0;
            r.valid = true;
            r.addr = s_addr;
            r.chip_id = s_chip_id;
            r.read_ms = now_ms();
            publish(&r);
            if (now_ms() - last_log >= 5 * 60 * 1000 || last_log == 0) {
                ESP_LOGI(TAG, "indoor %.1f C, %.0f %%RH, %.1f hPa (0x%02x)", r.temp_c,
                         r.has_humidity ? r.humidity : 0.0f, r.pressure_hpa, s_addr);
                last_log = now_ms();
            }
#if CONFIG_WEATHER_INDOOR_PUSH
            indoor_push_reading(&r);
#endif
            vTaskDelay(pdMS_TO_TICKS(READ_PERIOD_MS));
        } else {
            failures++;
            ESP_LOGW(TAG, "BME280 read failed (%d)", failures);
            if (failures >= 3) {
                ESP_LOGW(TAG, "BME280 at 0x%02x stopped answering; will probe again", s_addr);
                detach();
                set_invalid();
                failures = 0;
            }
            vTaskDelay(pdMS_TO_TICKS(2000));
        }
    }
}

void bme280_start(int port, int scl_gpio, int sda_gpio)
{
    s_lock = xSemaphoreCreateMutex();
    if (s_lock == NULL) {
        return;
    }
    const i2c_master_bus_config_t bus_cfg = {
        .i2c_port = port,
        .sda_io_num = sda_gpio,
        .scl_io_num = scl_gpio,
        .clk_source = I2C_CLK_SRC_DEFAULT,
        .glitch_ignore_cnt = 7,
        .flags.enable_internal_pullup = true,
    };
    esp_err_t err = i2c_new_master_bus(&bus_cfg, &s_bus);
    if (err != ESP_OK) {
        ESP_LOGW(TAG, "sensor I2C bus failed (%s); running without the indoor sensor", esp_err_to_name(err));
        return;
    }
    if (xTaskCreatePinnedToCore(sensor_task, "bme280", 4096, NULL, 3, NULL, 0) != pdPASS) {
        ESP_LOGW(TAG, "sensor task create failed");
    }
}
