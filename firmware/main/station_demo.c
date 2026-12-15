/* Placeholder station for boards whose network layer is not written yet.
 *
 * The ESP32-P4 has no Wi-Fi of its own; the JC1060P470C reaches the network
 * through its ESP32-C6 (esp_hosted). Until that is wired in, the UI is fed a
 * fixed sample snapshot, marked source "demo" so the footer says so. Every
 * name and number here is made up. */
#include <stdio.h>
#include <string.h>

#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "station.h"

static weather_t s_wx;

/* weather_t text fields are small fixed arrays: never strcpy into them. */
#define put(dst, src) snprintf((dst), sizeof(dst), "%s", (src))

static void opt(opt_f *o, float v)
{
    o->has = true;
    o->value = v;
}

void station_start(void)
{
    weather_t *w = &s_wx;
    memset(w, 0, sizeof(*w));
    w->valid = true;
    put(w->status, "Demo data");
    put(w->source, "demo");
    put(w->place, "Sample Town, Sample SA");
    put(w->forecast_place, "Sample Town");
    put(w->iso_clock, "12:00");
    put(w->temp_unit, "\xC2\xB0" "C");
    put(w->pressure_unit, "hPa");
    put(w->wind_unit, "km/h");
    put(w->rain_unit, "mm");
    put(w->rain_rate_unit, "mm/h");
    opt(&w->out_temp, 24.6f);
    opt(&w->in_temp, 22.1f);
    opt(&w->out_hum, 48);
    opt(&w->dew, 13.2f);
    opt(&w->baro, 1014.3f);
    opt(&w->trend, 1.2f);
    opt(&w->wind, 14);
    opt(&w->dir, 200);
    opt(&w->gust, 27);
    opt(&w->rain_rate, 0);
    opt(&w->rain_today, 0);
    opt(&w->tmax, 29.4f);
    opt(&w->tmin, 14.8f);
    opt(&w->gust_max, 33);
    opt(&w->gust_max_dir, 190);
    opt(&w->rain_day, 0);
    opt(&w->rain_rate_max, 0);
    opt(&w->hum_max, 78);
    opt(&w->hum_min, 31);
    put(w->tmax_time, "2:15 pm");
    put(w->tmin_time, "5:40 am");
    put(w->gust_max_time, "1:05 pm");
    put(w->sun_rise, "05:55");
    put(w->sun_set, "20:21");

    static const char *date[5] = {"2026-12-15", "2026-12-16", "2026-12-17", "2026-12-18", "2026-12-19"};
    static const char *precis[5] = {"Mostly sunny.", "Sunny.", "Partly cloudy.", "Shower or two.", "Possible storm."};
    static const float mn[5] = {15, 16, 17, 14, 15};
    static const float mx[5] = {29, 31, 28, 24, 26};
    static const float pop[5] = {5, 0, 15, 60, 80};
    static const char *rng[5] = {"0 mm", "0 mm", "0 to 1 mm", "1 to 5 mm", "5 to 15 mm"};
    w->days = 5;
    for (int i = 0; i < 5; ++i) {
        put(w->day[i].date, date[i]);
        put(w->day[i].precis, precis[i]);
        opt(&w->day[i].min_c, mn[i]);
        opt(&w->day[i].max_c, mx[i]);
        opt(&w->day[i].rain_chance, pop[i]);
        put(w->day[i].rain_range, rng[i]);
    }
}

uint32_t station_copy(weather_t *out)
{
    *out = s_wx;
    return 1;
}
