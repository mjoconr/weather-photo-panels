#pragma once

#include "bme280.h"

/* Optional: send each indoor reading to the weather server (off by default,
 * CONFIG_WEATHER_INDOOR_PUSH). Called from the sensor task. */
void indoor_push_reading(const bme280_reading_t *r);
