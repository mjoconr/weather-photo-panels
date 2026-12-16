#pragma once

#include <stdbool.h>
#include <stdint.h>

/* Indoor BME280 (temperature, humidity, pressure) on the sensor I2C bus.
 * On the 4.3" JC4827W543 that is P5 / the P4 "UART1" plug: IO17 = SCL,
 * IO18 = SDA, 3.3 V only. Both BME280 addresses (0x76, 0x77) are probed.
 * A missing or unplugged sensor is fine: nothing blocks, and the UI simply
 * has no indoor reading from the sensor. */

typedef struct {
    bool valid;         /* a fresh reading is available */
    uint8_t addr;       /* I2C address the sensor answered on */
    uint8_t chip_id;    /* 0x60 = BME280, 0x58 = BMP280 (no humidity) */
    float temp_c;
    float humidity;     /* %RH; has_humidity is false on a BMP280 */
    bool has_humidity;
    float pressure_hpa; /* station pressure, not reduced to sea level */
    int64_t read_ms;    /* esp_timer time of the reading */
    uint32_t seq;       /* increments on every new reading or validity change */
} bme280_reading_t;

/* Create the I2C bus and start the sensor task. Returns at once. Safe to call
 * once; a failure to create the bus is logged and leaves the sensor absent. */
void bme280_start(int port, int scl_gpio, int sda_gpio);

/* Copy the latest reading. Returns reading.seq (0 = never started). */
uint32_t bme280_get(bme280_reading_t *out);
