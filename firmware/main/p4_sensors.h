/* p4_sensors.h: optional I2C sensors on the P4 7" CN3 plug (shared with the
 * touch I2C bus) or the 4.3" P5 plug (its own I2C bus).
 *
 * Supports the Galah Universal Sensor PCB sht40-bmp390 (SHT40 0x44,
 * BMP388(TOKMAS)/SPL06 pressure 0x77, VEML7700 0x10) and the earlier PiicoDev
 * BME280 (0x77/0x76) / VEML6030 (0x10/0x48). Each sensor is optional: it is
 * probed on its own at boot, and the getters say whether it has a fresh
 * reading. */
#pragma once

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#include "driver/i2c_master.h"

/* Scans the bus (0x08..0x77), probes the supported sensors, and reads each one
 * found once. If at least one was found, a low-priority task then polls the
 * light sensor every 2 s and the climate sensors every 10 s. If none was
 * found, no task runs and nothing more is logged. Never fails the caller: it
 * only logs. */
void p4_sensors_start(i2c_master_bus_handle_t bus);

/* True when the legacy BME280 was found and its latest reading is fresh (no
 * more than 3 failed reads in a row). Any output pointer may be NULL. */
bool p4_sensors_get_bme280(float *temp_c, float *rh_pct, float *pressure_hpa);

/* True when the SHT40 was found and its latest reading is fresh. Pointers may
 * be NULL. */
bool p4_sensors_get_sht40(float *temp_c, float *rh_pct);

/* True when the BMP388(TOKMAS)/SPL06 pressure sensor was found and its latest
 * reading is fresh. Pointers may be NULL. */
bool p4_sensors_get_bmp388(float *temp_c, float *pressure_hpa);

/* Whether each sensor was found on the bus (regardless of current freshness). */
bool p4_sensors_has_bme280(void);
bool p4_sensors_has_sht40(void);
bool p4_sensors_has_bmp388(void);
bool p4_sensors_has_light(void);

/* Detected ambient light sensor name ("veml7700", "veml6030", or "" if none). */
const char *p4_sensors_light_name(void);

/* True when the VEML7700/VEML6030 ambient light sensor was found and its
 * latest reading is fresh (no more than 3 failed reads in a row). lux may be
 * NULL. Thread-safe. The legacy function names are kept for callers. */
bool p4_sensors_get_veml6030(float *lux);

/* As p4_sensors_get_veml6030, also giving the raw ALS count. Pointers may be
 * NULL. Thread-safe. */
bool p4_sensors_get_veml6030_raw(uint16_t *raw, float *lux);

/* Current light sensor gain ("1/8", "1/4", "1" or "2") and integration time in
 * ms. False (outputs untouched) when the sensor was not found. */
bool p4_sensors_get_veml6030_config(char *gain, size_t gain_len, int *it_ms);

/* Dev tuning (TCP console): change the light sensor gain and/or integration
 * time in RAM. gain: "1/8", "1/4", "1", "2", or NULL to keep the current gain.
 * it_ms: 25, 50, 100, 200, 400, 800, or 0 to keep the current time. Writes
 * ALS_CONF under the sensor lock; the next poll uses the matching lux/count.
 * False on a bad value, absent sensor or I2C error. */
bool p4_sensors_set_veml6030(const char *gain, int it_ms);

/* TCP console diagnostics: printable I2C line levels (SDA/SCL) and a live
 * 0x08..0x77 scan on the sensor/touch bus. Returns false if the bus handle is
 * missing; out is still filled with the line levels. */
bool p4_sensors_i2c_diag(char *out, size_t out_len);
