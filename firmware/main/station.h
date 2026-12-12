#pragma once

#include <stdint.h>

#include "weather.h"

/* Start Wi-Fi, SNTP, and the station poll. It does not touch LVGL. */
void station_start(void);

/* Copy the latest snapshot. Returns a generation that changes when it updates. */
uint32_t station_copy(weather_t *out);
