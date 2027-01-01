#pragma once

#include <stdbool.h>
#include <stdint.h>

/* 4.3" indoor readings (temperature, humidity, pressure) from the sensor on
 * the P5 plug: the legacy PiicoDev BME280 (0x77/0x76) or the Galah Universal
 * Sensor PCB (SHT40 + BMP388). The shared driver p4_sensors.c owns the bus
 * (I2C_NUM_1, IO17 = SCL, IO18 = SDA, 3.3 V only); this module samples it
 * every WEATHER_BME280_PERIOD_S seconds. A missing sensor is fine: nothing
 * blocks, and the UI simply has no indoor reading from the sensor. */

typedef struct {
    bool valid;         /* a fresh reading is available */
    uint8_t chip_id;    /* 0x60 when the reading is from a BME280, else 0 */
    char source[8];     /* "bme280" or "sht40" */
    float temp_c;
    float humidity;     /* %RH */
    bool has_humidity;
    float pressure_hpa; /* station pressure, not reduced to sea level */
    bool has_pressure;
    int64_t read_ms;    /* esp_timer time of the reading */
    uint32_t seq;       /* increments when the reading or its validity changes */
} bme280_reading_t;

/* Start the sampling task. Returns at once. Call after p4_sensors_start(). */
void bme280_start(void);

/* Copy the latest reading. Returns reading.seq (0 = never started). */
uint32_t bme280_get(bme280_reading_t *out);
