#pragma once

#include <stdint.h>

#include "weather.h"

/* Start Wi-Fi, SNTP, and the station poll. It does not touch LVGL. */
void station_start(void);

/* Copy the latest snapshot. Returns a generation that changes when it updates. */
uint32_t station_copy(weather_t *out);
/* Pressure samples for the 7" sparkline, oldest first, at most max. Returns
 * how many were written (0 = none yet). station.c keeps one sample every
 * 30 minutes since boot; station_demo.c makes up a day. */
int station_pressure_history(float *out, int max);
/* Change in outdoor humidity, in percentage points, from about 3 hours ago
 * to the latest reading (positive = rising). Uses the newest sample at least
 * 2.5 h old; while there is less history, the oldest sample if it is at
 * least 45 min old. Returns false when there is not enough history yet. */
bool station_humidity_change_3h(float *out);
