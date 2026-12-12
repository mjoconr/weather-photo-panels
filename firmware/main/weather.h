#pragma once

#include <stdbool.h>
#include <stdint.h>

#define WEATHER_DAYS 5

typedef struct {
    bool has;
    float value;
} opt_f;

typedef struct {
    char date[12];
    char precis[40];
    opt_f min_c;
    opt_f max_c;
    opt_f rain_chance;
    char rain_range[20];
} forecast_day_t;

/* One station snapshot. The station task fills it. The UI task only copies it. */
typedef struct {
    bool valid;
    char status[40];
    char source[16];
    char place[24];
    char forecast_place[24];
    int64_t epoch;
    char iso_clock[8];
    char temp_unit[8];
    char pressure_unit[8];
    char wind_unit[12];
    char rain_unit[8];
    char rain_rate_unit[8];
    opt_f out_temp;
    opt_f in_temp;
    opt_f out_hum;
    opt_f in_hum;
    opt_f dew;
    opt_f chill;
    opt_f heat;
    opt_f baro;
    opt_f trend;
    opt_f wind;
    opt_f dir;
    opt_f gust;
    opt_f rain_rate;
    opt_f rain_today;
    bool in_temp_sim;
    bool in_hum_sim;
    bool baro_sim;
    opt_f tmax;
    opt_f tmin;
    opt_f gust_max;
    opt_f gust_max_dir;
    opt_f rain_day;
    opt_f rain_rate_max;
    opt_f hum_max;
    opt_f hum_min;
    char tmax_time[20];
    char tmin_time[20];
    char gust_max_time[20];
    char sun_rise[8];
    char sun_set[8];
    int days;
    forecast_day_t day[WEATHER_DAYS];
} weather_t;
