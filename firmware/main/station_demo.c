/* Placeholder station for boards whose network layer is not written yet.
 *
 * The ESP32-P4 has no Wi-Fi of its own; the JC1060P470C reaches the network
 * through its ESP32-C6 (esp_hosted). Until that is wired in, the UI is fed
 * sample snapshots, marked source "demo". Every name and number here is made
 * up. The demo walks through four scenes (sunny, storm, rain, night), 48 s
 * each (one turn of the four pages), and sets the system clock to the scene's
 * time of day so the header, the day/night choice and "min ago" all agree. */
#include <math.h>
#include <stdio.h>
#include <string.h>
#include <sys/time.h>

#include "esp_timer.h"
#include "station.h"

#define SCENE_MS 48000

/* weather_t text fields are small fixed arrays: never strcpy into them. */
#define put(dst, src) snprintf((dst), sizeof(dst), "%s", (src))

typedef struct {
    const char *precis;
    float mn, mx, pop;
    const char *range;
} fday_t;

typedef struct {
    int y, mo, d, h, mi; /* the clock is set to this, as local time (UTC offset 0) */
    float out, feels, dew, hum, in_t, in_h, baro, trend;
    float wind, dir, gust;
    float rain_today, rain_rate;
    float hi, lo;
    const char *hi_t, *lo_t;
    float gmax, gdir;
    const char *g_t;
    float rate_max, hum_lo, hum_hi;
    const char *rise, *set;
    fday_t days[5];
    const char *dates[5];
} scene_data_t;

static const scene_data_t SCENES[4] = {
    {2026, 12, 13, 15, 42, 29.4f, 28.1f, 6.8f, 24, 23.6f, 41, 1014.2f, 0.3f, 12, 225, 19, 0, 0,
     31.2f, 14.1f, "3:10 pm", "5:25 am", 27, 225, "2:35 pm", 0, 21, 62, "05:49", "20:27",
     {{"Sunny.", 14, 31, 0, "0 mm"}, {"Mostly sunny.", 15, 33, 5, "0 mm"}, {"Partly cloudy.", 17, 29, 20, "0 to 1 mm"},
      {"Shower or two.", 14, 22, 60, "1 to 5 mm"}, {"Mostly sunny.", 13, 24, 10, "0 mm"}},
     {"2026-12-13", "2026-12-14", "2026-12-15", "2026-12-16", "2026-12-17"}},
    {2026, 12, 15, 16, 15, 18.2f, 15.9f, 11.4f, 66, 22.1f, 52, 998.6f, -3.4f, 31, 247, 46, 0.4f, 0.2f,
     21.0f, 12.8f, "11:40 am", "4:50 am", 46, 247, "3:58 pm", 1.1f, 48, 81, "05:48", "20:29",
     {{"Thunderstorms.", 13, 21, 90, "10 to 25 mm"}, {"Showers.", 12, 19, 70, "2 to 8 mm"}, {"Cloudy.", 11, 20, 30, "0 to 2 mm"},
      {"Mostly sunny.", 11, 23, 10, "0 mm"}, {"Sunny.", 12, 26, 0, "0 mm"}},
     {"2026-12-15", "2026-12-16", "2026-12-17", "2026-12-18", "2026-12-19"}},
    {2026, 12, 17, 14, 5, 14.6f, 13.8f, 12.1f, 88, 20.9f, 58, 1006.9f, -1.2f, 14, 270, 23, 1.8f, 0.3f,
     16.2f, 11.3f, "10:15 am", "6:05 am", 29, 270, "11:20 am", 0.8f, 72, 94, "05:47", "20:31",
     {{"Rain.", 11, 16, 95, "8 to 20 mm"}, {"Showers.", 10, 17, 70, "2 to 6 mm"}, {"Mostly cloudy.", 10, 19, 30, "0 to 1 mm"},
      {"Partly cloudy.", 11, 22, 10, "0 mm"}, {"Sunny.", 12, 25, 0, "0 mm"}},
     {"2026-12-17", "2026-12-18", "2026-12-19", "2026-12-20", "2026-12-21"}},
    {2026, 12, 19, 20, 40, 11.2f, 10.4f, 5.9f, 70, 21.4f, 47, 1021.5f, 1.6f, 6, 135, 9, 0, 0,
     23.8f, 10.2f, "3:25 pm", "5:40 am", 18, 180, "4:10 pm", 0, 30, 74, "05:47", "20:32",
     {{"Clear.", 10, 24, 0, "0 mm"}, {"Sunny.", 12, 27, 0, "0 mm"}, {"Mostly sunny.", 13, 30, 5, "0 mm"},
      {"Partly cloudy.", 15, 33, 20, "0 to 1 mm"}, {"Shower or two.", 14, 26, 50, "1 to 5 mm"}},
     {"2026-12-19", "2026-12-20", "2026-12-21", "2026-12-22", "2026-12-23"}},
};

static weather_t s_wx;
static int s_scene = -1;
static uint32_t s_gen;

static void opt(opt_f *o, float v)
{
    o->has = true;
    o->value = v;
}

static int64_t days_from_civil(int y, int m, int d)
{
    y -= m <= 2;
    int64_t era = (y >= 0 ? y : y - 399) / 400;
    int64_t yoe = y - era * 400;
    int64_t doy = (153 * (m + (m > 2 ? -3 : 9)) + 2) / 5 + d - 1;
    int64_t doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    return era * 146097 + doe - 719468;
}

static void build(int idx)
{
    const scene_data_t *s = &SCENES[idx];
    weather_t *w = &s_wx;
    memset(w, 0, sizeof(*w));

    /* Set the clock to the scene's time of day (the zone is UTC, so local = UTC). */
    struct timeval tv = {.tv_sec = (time_t)(days_from_civil(s->y, s->mo, s->d) * 86400 + s->h * 3600 + s->mi * 60),
                         .tv_usec = 0};
    settimeofday(&tv, NULL);

    w->valid = true;
    put(w->status, "Demo data");
    put(w->source, "demo");
    put(w->place, "Sample Town, SA");
    put(w->forecast_place, "Sample Town");
    int back = s->mi - 3;
    int bh = s->h;
    if (back < 0) {
        back += 60;
        bh -= 1;
    }
    snprintf(w->iso_clock, sizeof(w->iso_clock), "%02d:%02d", bh, back);
    w->epoch = (int64_t)tv.tv_sec - 180;
    put(w->temp_unit, "\xC2\xB0" "C");
    put(w->pressure_unit, "hPa");
    put(w->wind_unit, "km/h");
    put(w->rain_unit, "mm");
    put(w->rain_rate_unit, "mm/h");
    opt(&w->out_temp, s->out);
    opt(&w->chill, s->feels);
    opt(&w->dew, s->dew);
    opt(&w->out_hum, s->hum);
    opt(&w->in_temp, s->in_t);
    opt(&w->in_hum, s->in_h);
    opt(&w->baro, s->baro);
    opt(&w->trend, s->trend);
    opt(&w->wind, s->wind);
    opt(&w->dir, s->dir);
    opt(&w->gust, s->gust);
    opt(&w->rain_rate, s->rain_rate);
    opt(&w->rain_today, s->rain_today);
    opt(&w->rain_day, s->rain_today);
    opt(&w->tmax, s->hi);
    opt(&w->tmin, s->lo);
    opt(&w->gust_max, s->gmax);
    opt(&w->gust_max_dir, s->gdir);
    opt(&w->rain_rate_max, s->rate_max);
    opt(&w->hum_min, s->hum_lo);
    opt(&w->hum_max, s->hum_hi);
    put(w->tmax_time, s->hi_t);
    put(w->tmin_time, s->lo_t);
    put(w->gust_max_time, s->g_t);
    put(w->sun_rise, s->rise);
    put(w->sun_set, s->set);
    w->days = 5;
    for (int i = 0; i < 5; ++i) {
        put(w->day[i].date, s->dates[i]);
        put(w->day[i].precis, s->days[i].precis);
        opt(&w->day[i].min_c, s->days[i].mn);
        opt(&w->day[i].max_c, s->days[i].mx);
        opt(&w->day[i].rain_chance, s->days[i].pop);
        put(w->day[i].rain_range, s->days[i].range);
    }
}

void station_start(void)
{
    s_scene = 0;
    build(0);
    s_gen = 1;
}

uint32_t station_copy(weather_t *out)
{
    int idx = (int)((esp_timer_get_time() / 1000 / SCENE_MS) % 4);
    if (idx != s_scene) {
        s_scene = idx;
        build(idx);
        ++s_gen;
    }
    *out = s_wx;
    return s_gen;
}

/* Last 24 h of pressure, oldest first: a drift towards the current reading
 * (3 h trend, extrapolated) with a little swell on top. */
int station_pressure_history(float *out, int max)
{
    if (!s_wx.baro.has || !s_wx.trend.has) {
        return 0;
    }
    int n = max < 24 ? max : 24;
    for (int i = 0; i < n; ++i) {
        float age = (float)(n - 1 - i) / (float)(n - 1); /* 1 = 24 h ago, 0 = now */
        out[i] = s_wx.baro.value - 0.5f * s_wx.trend.value * 8.0f * age + 0.9f * sinf(i * 0.65f) * age;
    }
    return n;
}

bool station_humidity_change_3h(float *out)
{
    (void)out;
    return false; /* demo data has no humidity history */
}
