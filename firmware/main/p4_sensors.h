/* p4_sensors.h: PiicoDev BME280 / VEML6030 sensors on the 7" CN3 plug, which
 * shares the P4 touch I2C bus. Each sensor is optional: it is probed on its
 * own at boot, and the getters say whether it has a fresh reading. */
#pragma once

#include <stdbool.h>

#include "driver/i2c_master.h"

/* Scans the bus (0x08..0x77), probes a BME280 (0x77 then 0x76, chip id 0x60)
 * and a VEML6030 (0x10 then 0x48), and reads each one found once. If at least
 * one was found, a low-priority task then polls the VEML6030 every 2 s and the
 * BME280 every 10 s. If neither was found, no task runs and nothing more is
 * logged. Never fails the caller: it only logs. */
void p4_sensors_start(i2c_master_bus_handle_t bus);

/* True when the BME280 was found and its latest reading is fresh (no more than
 * 3 failed reads in a row). Any output pointer may be NULL. Thread-safe. */
bool p4_sensors_get_bme280(float *temp_c, float *rh_pct, float *pressure_hpa);

/* True when the VEML6030 was found and its latest reading is fresh (no more
 * than 3 failed reads in a row). lux may be NULL. Thread-safe. */
bool p4_sensors_get_veml6030(float *lux);
