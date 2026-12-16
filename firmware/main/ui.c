#include "ui.h"

#include <math.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <time.h>

#include "moon.h"
#include "ota.h"
#include "esp_timer.h"
#include "lvgl.h"
#include "sdkconfig.h"
#include "station.h"
#if CONFIG_WEATHER_BME280
#include "bme280.h"
#endif
#include "ui_wifi.h"

#define COL_BG 0x0c1014
#define COL_BAR 0x10161c
#define COL_PANEL 0x171e27
#define COL_LINE 0x2c3846
#define COL_TEXT 0xf4f7fb
#define COL_DIM 0x8e9bab
#define COL_MUTED 0x667484
#define COL_HOT 0xff7a3c
#define COL_WARM 0xffc14d
#define COL_COOL 0x79b6ff
#define COL_RAIN 0x5eb0ff
#define COL_WIND 0xffb020

#define ROTATE_MS 8000
#define HOLD_MS 20000
#define GUST_STRONG 40.0f
#define WIND_STRONG 30.0f
#define RAIN_CM 0.01f

enum {
    PAGE_NOW,
    PAGE_TODAY,
    PAGE_FORECAST,
    PAGE_PRESSURE,
    PAGE_WIND,
    PAGE_RAIN,
    PAGE_COUNT
};

static const char *PAGE_NAME[PAGE_COUNT] = {"Now", "Today", "Forecast", "Pressure", "Wind", "Rain"};
static const char *WEEKDAY[] = {"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"};
static const char *COMPASS[] = {"N", "NNE", "NE", "ENE", "E", "ESE", "SE", "SSE",
                                 "S", "SSW", "SW", "WSW", "W", "WNW", "NW", "NNW"};

static lv_obj_t *s_place;
static lv_obj_t *s_flags;
static lv_obj_t *s_clock;
static lv_obj_t *s_content;
static lv_obj_t *s_age;
static lv_obj_t *s_dots;
static lv_obj_t *s_page_name;
static lv_obj_t *s_progress;
static weather_t s_view;
static uint32_t s_seq;
static int s_page;
static int s_progress_w = -1;
static int64_t s_shown_at;
static int64_t s_hold_until;
static int64_t s_anim_at;
static bool s_dirty = true;
static bool s_dragged;
#if CONFIG_WEATHER_BME280
static uint32_t s_indoor_seq;
static bool s_indoor_valid;
static bool s_indoor_local; /* the indoor values on screen come from the panel's BME280 */
static weather_t s_station; /* last snapshot as the station sent it, before the sensor overlay */
#else
static const bool s_indoor_local = false;
#endif
static bool s_down;
static int s_press_x;
static int s_press_y;

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

static void show_page(int page)
{
    if (page < 0) {
        page = PAGE_COUNT - 1;
    }
    if (page >= PAGE_COUNT) {
        page = 0;
    }
    s_page = page;
    s_shown_at = now_ms();
    s_hold_until = s_shown_at + HOLD_MS;
    s_dirty = true;
}

void ui_pointer(int x, int y, bool down)
{
    /* Long-press for Wi-Fi setup, and the setup view, own the touch. */
    if (ui_wifi_pointer(x, y, down)) {
        s_down = false;
        s_dragged = true;
        return;
    }
    if (down) {
        if (!s_down) {
            s_down = true;
            s_press_x = x;
            s_press_y = y;
            s_dragged = false;
        }
        return;
    }
    if (!s_down) {
        return;
    }
    s_down = false;
    int dx = x - s_press_x;
    int dy = y - s_press_y;
    int adx = dx < 0 ? -dx : dx;
    int ady = dy < 0 ? -dy : dy;
    if (adx >= 40 && adx > ady) {
        s_dragged = true;
        show_page(s_page + (dx < 0 ? 1 : -1));
    }
}

static void on_open_page(lv_event_t *event)
{
    if (s_dragged) {
        return;
    }
    show_page((int)(intptr_t)lv_event_get_user_data(event));
}

static lv_obj_t *make_label(lv_obj_t *parent, const char *text, const lv_font_t *font, uint32_t color)
{
    lv_obj_t *label = lv_label_create(parent);
    lv_label_set_text(label, text);
    lv_label_set_long_mode(label, LV_LABEL_LONG_CLIP);
    lv_obj_set_style_text_font(label, font, 0);
    lv_obj_set_style_text_color(label, lv_color_hex(color), 0);
    return label;
}

static void style_plain(lv_obj_t *obj)
{
    lv_obj_set_style_bg_opa(obj, LV_OPA_TRANSP, 0);
    lv_obj_set_style_border_width(obj, 0, 0);
    lv_obj_set_style_pad_all(obj, 0, 0);
    lv_obj_set_style_radius(obj, 0, 0);
    lv_obj_remove_flag(obj, LV_OBJ_FLAG_SCROLLABLE | LV_OBJ_FLAG_CLICKABLE);
}

static uint32_t temp_color(opt_f value, const char *unit)
{
    if (!value.has) {
        return COL_TEXT;
    }
    float c = value.value;
    if (unit != NULL && strchr(unit, 'F') != NULL) {
        c = (c - 32.0f) * 5.0f / 9.0f;
    }
    if (c >= 35.0f) {
        return COL_HOT;
    }
    if (c >= 28.0f) {
        return COL_WARM;
    }
    if (c < 10.0f) {
        return COL_COOL;
    }
    return COL_TEXT;
}

static void put_num(char *dst, size_t len, opt_f value, int digits, const char *suffix)
{
    if (!value.has) {
        snprintf(dst, len, "--");
        return;
    }
    if (digits <= 0) {
        snprintf(dst, len, "%.0f%s", value.value, suffix ? suffix : "");
    } else if (digits == 1) {
        snprintf(dst, len, "%.1f%s", value.value, suffix ? suffix : "");
    } else {
        snprintf(dst, len, "%.2f%s", value.value, suffix ? suffix : "");
    }
}

static const char *compass_of(opt_f deg)
{
    if (!deg.has) {
        return NULL;
    }
    int wrapped = ((int)(deg.value + 0.5f) % 360 + 360) % 360;
    return COMPASS[(int)((wrapped / 22.5f) + 0.5f) % 16];
}

static float to_kmh(opt_f value, const char *unit)
{
    if (!value.has || unit == NULL) {
        return -1.0f;
    }
    if (strcmp(unit, "mph") == 0) {
        return value.value * 1.60934f;
    }
    if (strcmp(unit, "m/s") == 0) {
        return value.value * 3.6f;
    }
    if (strcmp(unit, "kt") == 0 || strcmp(unit, "knots") == 0) {
        return value.value * 1.852f;
    }
    return value.value;
}

static float to_cm(opt_f value, const char *unit)
{
    if (!value.has || unit == NULL) {
        return -1.0f;
    }
    if (strcmp(unit, "mm") == 0) {
        return value.value * 0.1f;
    }
    if (strcmp(unit, "in") == 0) {
        return value.value * 2.54f;
    }
    return value.value;
}

static float to_cmh(opt_f value, const char *unit)
{
    if (!value.has || unit == NULL) {
        return -1.0f;
    }
    if (strcmp(unit, "mm/h") == 0 || strcmp(unit, "mm/hr") == 0) {
        return value.value * 0.1f;
    }
    if (strcmp(unit, "in/h") == 0 || strcmp(unit, "in/hr") == 0) {
        return value.value * 2.54f;
    }
    return value.value;
}

static bool wind_active(const weather_t *wx)
{
    float gust = to_kmh(wx->gust, wx->wind_unit);
    float speed = to_kmh(wx->wind, wx->wind_unit);
    float day = to_kmh(wx->gust_max, wx->wind_unit);
    return (gust >= 0 && gust >= GUST_STRONG) || (speed >= 0 && speed >= WIND_STRONG) ||
           (day >= 0 && day >= GUST_STRONG);
}

static bool rain_active(const weather_t *wx)
{
    float rate = to_cmh(wx->rain_rate, wx->rain_rate_unit);
    opt_f today = wx->rain_today.has ? wx->rain_today : wx->rain_day;
    float amount = to_cm(today, wx->rain_unit);
    return (rate > 0) || (amount >= 0 && amount >= RAIN_CM);
}

static const char *weekday_of(const char *date, int index);

/* Higher of today's and tomorrow's Bureau chance. The day name is "Today" or a weekday. */
static bool next_rain(const weather_t *wx, float *chance, const char **when)
{
    float best = -1.0f;
    int best_i = -1;
    int count = wx->days < 2 ? wx->days : 2;
    for (int i = 0; i < count; i++) {
        if (!wx->day[i].rain_chance.has) {
            continue;
        }
        if (wx->day[i].rain_chance.value > best) {
            best = wx->day[i].rain_chance.value;
            best_i = i;
        }
    }
    if (best_i < 0) {
        return false;
    }
    *chance = best;
    *when = weekday_of(wx->day[best_i].date, best_i);
    return true;
}

static int pressure_move(const weather_t *wx)
{
    if (wx->baro_sim || !wx->baro.has || !wx->trend.has) {
        return 0;
    }
    float hpa = wx->trend.value;
    if (strcmp(wx->pressure_unit, "inHg") == 0) {
        hpa *= 33.8639f;
    }
    if (hpa >= 2.5f) {
        return 2;
    }
    if (hpa > 0.7f) {
        return 1;
    }
    if (hpa <= -2.5f) {
        return -2;
    }
    if (hpa < -0.7f) {
        return -1;
    }
    return 0;
}

static void trend_word(int move, char *word, size_t len)
{
    if (move == 2) {
        snprintf(word, len, "rising fast");
    } else if (move == 1) {
        snprintf(word, len, "rising");
    } else if (move == -2) {
        snprintf(word, len, "falling fast");
    } else if (move == -1) {
        snprintf(word, len, "falling");
    } else {
        snprintf(word, len, "steady");
    }
}

/* What the pressure change plus the Bureau chance means. Shown even while the
 * barometer is still the stand-in, because the chance itself is real. */
static void rain_meaning(const weather_t *wx, char *word, size_t len)
{
    float chance = 0.0f;
    const char *when = NULL;
    if (!next_rain(wx, &chance, &when)) {
        snprintf(word, len, "no forecast");
        return;
    }
    int move = pressure_move(wx);
    if (chance >= 30.0f && move > 0) {
        snprintf(word, len, "rain likely");
        return;
    }
    if (chance >= 30.0f && move < 0) {
        snprintf(word, len, "falling, rain");
        return;
    }
    if (chance >= 30.0f) {
        snprintf(word, len, "rain likely");
        return;
    }
    if (move < 0 && chance < 20.0f) {
        snprintf(word, len, "falling, dry");
        return;
    }
    if (move > 0 && chance < 20.0f) {
        snprintf(word, len, "clearing");
        return;
    }
    if (chance < 20.0f) {
        snprintf(word, len, "low chance");
        return;
    }
    snprintf(word, len, "chance");
}

static void rain_caption(const weather_t *wx, char *dst, size_t len)
{
    float chance = 0.0f;
    const char *when = NULL;
    if (!next_rain(wx, &chance, &when)) {
        snprintf(dst, len, "no forecast");
        return;
    }
    snprintf(dst, len, "%.0f%% %s", chance, when);
}

static uint32_t rain_caption_color(const weather_t *wx)
{
    float chance = 0.0f;
    const char *when = NULL;
    if (!next_rain(wx, &chance, &when)) {
        return COL_DIM;
    }
    return chance >= 30.0f ? COL_RAIN : COL_TEXT;
}

static void short_when(const char *text, char *dst, size_t len)
{
    int hour = 0;
    int minute = 0;
    if (text == NULL || sscanf(text, "%d:%d", &hour, &minute) != 2) {
        snprintf(dst, len, "%s", text && text[0] ? text : "");
        return;
    }
    const char *suffix = hour >= 12 ? "pm" : "am";
    int hour12 = hour % 12;
    if (hour12 == 0) {
        hour12 = 12;
    }
    snprintf(dst, len, "%d:%02d %s", hour12, minute, suffix);
}

static const char *weekday_of(const char *date, int index)
{
    if (index == 0) {
        return "Today";
    }
    int year = 0;
    int month = 0;
    int day = 0;
    if (date == NULL || sscanf(date, "%d-%d-%d", &year, &month, &day) != 3 || month < 1 || month > 12) {
        return "--";
    }
    static const int shift[] = {0, 3, 2, 5, 0, 3, 5, 1, 4, 6, 2, 4};
    if (month < 3) {
        year -= 1;
    }
    int dow = (year + year / 4 - year / 100 + year / 400 + shift[month - 1] + day) % 7;
    return WEEKDAY[dow];
}

static int auto_pages(const weather_t *wx, int *out)
{
    int count = 0;
    out[count++] = PAGE_NOW;
    out[count++] = PAGE_TODAY;
    if (wx->days > 0) {
        out[count++] = PAGE_FORECAST;
    }
    out[count++] = PAGE_PRESSURE;
    if (wind_active(wx)) {
        out[count++] = PAGE_WIND;
    }
    if (rain_active(wx)) {
        out[count++] = PAGE_RAIN;
    }
    return count;
}

static lv_obj_t *add_card(lv_obj_t *parent, const char *kicker, const char *value, uint32_t value_color,
                          const char *sub, uint32_t sub_color, int open_page)
{
    lv_obj_t *card = lv_obj_create(parent);
    lv_obj_set_flex_grow(card, 1);
    lv_obj_set_height(card, LV_PCT(100));
    lv_obj_set_style_bg_color(card, lv_color_hex(COL_PANEL), 0);
    lv_obj_set_style_bg_opa(card, LV_OPA_COVER, 0);
    lv_obj_set_style_border_color(card, lv_color_hex(COL_LINE), 0);
    lv_obj_set_style_border_width(card, 1, 0);
    lv_obj_set_style_radius(card, 8, 0);
    lv_obj_set_style_pad_all(card, 6, 0);
    lv_obj_remove_flag(card, LV_OBJ_FLAG_SCROLLABLE);
    lv_obj_set_layout(card, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(card, LV_FLEX_FLOW_COLUMN);
    if (open_page >= 0) {
        lv_obj_add_flag(card, LV_OBJ_FLAG_CLICKABLE);
        lv_obj_add_event_cb(card, on_open_page, LV_EVENT_CLICKED, (void *)(intptr_t)open_page);
    }
    make_label(card, kicker, &lv_font_montserrat_14, COL_MUTED);
    make_label(card, value, &lv_font_montserrat_28, value_color);
    make_label(card, sub, &lv_font_montserrat_14, sub_color);
    return card;
}

static void add_line_colored(lv_obj_t *parent, const char *name, const char *value, uint32_t value_color,
                             const char *extra)
{
    lv_obj_t *row = lv_obj_create(parent);
    style_plain(row);
    lv_obj_set_width(row, LV_PCT(100));
    lv_obj_set_flex_grow(row, 1);
    lv_obj_set_layout(row, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(row, LV_FLEX_FLOW_ROW);
    lv_obj_set_flex_align(row, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
    lv_obj_t *name_label = make_label(row, name, &lv_font_montserrat_14, COL_DIM);
    lv_obj_set_width(name_label, 90);
    lv_obj_t *value_label = make_label(row, value, &lv_font_montserrat_28, value_color);
    lv_obj_set_flex_grow(value_label, 1);
    make_label(row, extra, &lv_font_montserrat_14, COL_TEXT);
}

static void add_line(lv_obj_t *parent, const char *name, const char *value, const char *extra)
{
    add_line_colored(parent, name, value, COL_TEXT, extra);
}

static void render_now(const weather_t *wx)
{
    char outdoor_sub[80];
    char bits[48];
    bits[0] = '\0';
    if (wx->out_hum.has) {
        snprintf(bits, sizeof(bits), "%.0f%%", wx->out_hum.value);
    }
    if (wx->dew.has) {
        size_t used = strlen(bits);
        snprintf(bits + used, sizeof(bits) - used, "%sdew %.1f", used ? "  " : "", wx->dew.value);
    }
    if (wx->out_temp.has && wx->heat.has && wx->heat.value - wx->out_temp.value >= 1.0f) {
        size_t used = strlen(bits);
        snprintf(bits + used, sizeof(bits) - used, "%sheat %.1f", used ? "  " : "", wx->heat.value);
    } else if (wx->out_temp.has && wx->chill.has && wx->out_temp.value - wx->chill.value >= 1.0f) {
        size_t used = strlen(bits);
        snprintf(bits + used, sizeof(bits) - used, "%schill %.1f", used ? "  " : "", wx->chill.value);
    }
    snprintf(outdoor_sub, sizeof(outdoor_sub), "%s", bits[0] ? bits : " ");

    char indoor_sub[40] = "";
    if (wx->in_hum.has) {
        snprintf(indoor_sub, sizeof(indoor_sub), "%.0f%%", wx->in_hum.value);
    }
    if (s_indoor_local) {
        size_t used = strlen(indoor_sub);
        snprintf(indoor_sub + used, sizeof(indoor_sub) - used, "%ssensor", used ? "  " : "");
    } else if (wx->in_temp_sim) {
        size_t used = strlen(indoor_sub);
        snprintf(indoor_sub + used, sizeof(indoor_sub) - used, "%ssimulated", used ? "  " : "");
    }

    char out_text[16];
    char in_text[16];
    put_num(out_text, sizeof(out_text), wx->out_temp, 1, "\u00b0");
    put_num(in_text, sizeof(in_text), wx->in_temp, 1, "\u00b0");

    lv_obj_t *temps = lv_obj_create(s_content);
    style_plain(temps);
    lv_obj_set_width(temps, LV_PCT(100));
    lv_obj_set_flex_grow(temps, 5);
    lv_obj_set_layout(temps, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(temps, LV_FLEX_FLOW_ROW);
    lv_obj_set_style_pad_column(temps, 6, 0);
    add_card(temps, "Outside", out_text, temp_color(wx->out_temp, wx->temp_unit), outdoor_sub, COL_DIM, -1);
    add_card(temps, "Inside", in_text, temp_color(wx->in_temp, wx->temp_unit), indoor_sub, COL_DIM, -1);

    bool calm = !wx->wind.has || wx->wind.value == 0;
    char wind_main[16];
    char wind_sub[48];
    if (calm) {
        snprintf(wind_main, sizeof(wind_main), "Calm");
        snprintf(wind_sub, sizeof(wind_sub), "no wind");
    } else {
        put_num(wind_main, sizeof(wind_main), wx->wind, 0, "");
        const char *point = compass_of(wx->dir);
        snprintf(wind_sub, sizeof(wind_sub), "%s%s%s", point ? point : "", point ? " " : "", wx->wind_unit);
    }
    if (wx->gust.has && wx->gust.value > 0) {
        snprintf(wind_sub, sizeof(wind_sub), "gust %.0f", wx->gust.value);
    } else if (wx->gust_max.has && wx->gust_max.value > 0 && calm) {
        const char *point = compass_of(wx->gust_max_dir);
        snprintf(wind_sub, sizeof(wind_sub), "max %.0f%s%s", wx->gust_max.value, point ? " " : "", point ? point : "");
    }

    char rain_main[16];
    char rain_sub[40];
    opt_f rain = wx->rain_today.has ? wx->rain_today : wx->rain_day;
    put_num(rain_main, sizeof(rain_main), rain, 2, "");
    if (rain_active(wx)) {
        snprintf(rain_sub, sizeof(rain_sub), "rate %.2f %s", wx->rain_rate.has ? wx->rain_rate.value : 0, wx->rain_rate_unit);
    } else {
        snprintf(rain_sub, sizeof(rain_sub), "%s today", wx->rain_unit[0] ? wx->rain_unit : "cm");
    }

    int pressure_digits = strcmp(wx->pressure_unit, "inHg") == 0 ? 2 : 1;
    char pressure_main[16];
    char pressure_sub[32];
    put_num(pressure_main, sizeof(pressure_main), wx->baro, pressure_digits, "");
    rain_caption(wx, pressure_sub, sizeof(pressure_sub));

    lv_obj_t *metrics = lv_obj_create(s_content);
    style_plain(metrics);
    lv_obj_set_width(metrics, LV_PCT(100));
    lv_obj_set_flex_grow(metrics, 4);
    lv_obj_set_layout(metrics, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(metrics, LV_FLEX_FLOW_ROW);
    lv_obj_set_style_pad_column(metrics, 6, 0);
    add_card(metrics, "Pressure", pressure_main, COL_TEXT, pressure_sub, rain_caption_color(wx), PAGE_PRESSURE);
    add_card(metrics, "Wind", wind_main, wind_active(wx) ? COL_WIND : COL_TEXT, wind_sub, COL_DIM, PAGE_WIND);
    add_card(metrics, "Rain", rain_main, rain_active(wx) ? COL_RAIN : COL_TEXT, rain_sub, COL_DIM, PAGE_RAIN);
}

static void render_today(const weather_t *wx)
{
    char value[32];
    char extra[32];
    put_num(value, sizeof(value), wx->tmax, 1, "\u00b0");
    short_when(wx->tmax_time, extra, sizeof(extra));
    add_line(s_content, "High", value, extra);
    put_num(value, sizeof(value), wx->tmin, 1, "\u00b0");
    short_when(wx->tmin_time, extra, sizeof(extra));
    add_line(s_content, "Low", value, extra);
    put_num(value, sizeof(value), wx->gust_max, 0, "");
    size_t used = strlen(value);
    snprintf(value + used, sizeof(value) - used, " %s", wx->wind_unit);
    const char *point = compass_of(wx->gust_max_dir);
    char when[20];
    short_when(wx->gust_max_time, when, sizeof(when));
    snprintf(extra, sizeof(extra), "%s%s%s", point ? point : "", (point && when[0]) ? "  " : "", when);
    add_line(s_content, "Gust", value, extra);
    put_num(value, sizeof(value), wx->rain_day.has ? wx->rain_day : wx->rain_today, 2, "");
    used = strlen(value);
    snprintf(value + used, sizeof(value) - used, " %s", wx->rain_unit);
    if (wx->rain_rate_max.has) {
        snprintf(extra, sizeof(extra), "peak %.2f", wx->rain_rate_max.value);
    } else {
        extra[0] = '\0';
    }
    add_line(s_content, "Rain", value, extra);
    if (wx->hum_min.has && wx->hum_max.has) {
        snprintf(value, sizeof(value), "%.0f-%.0f%%", wx->hum_min.value, wx->hum_max.value);
    } else {
        snprintf(value, sizeof(value), "--");
    }
    add_line(s_content, "Humidity", value, "outside");
}

static void render_forecast(const weather_t *wx)
{
    char head[48];
    snprintf(head, sizeof(head), "Forecast  %s", wx->forecast_place[0] ? wx->forecast_place : "BOM");
    make_label(s_content, head, &lv_font_montserrat_14, COL_DIM);
    if (wx->days <= 0) {
        make_label(s_content, "No forecast available.", &lv_font_montserrat_14, COL_TEXT);
        return;
    }
    for (int i = 0; i < wx->days; i++) {
        const forecast_day_t *day = &wx->day[i];
        lv_obj_t *row = lv_obj_create(s_content);
        style_plain(row);
        lv_obj_set_width(row, LV_PCT(100));
        lv_obj_set_flex_grow(row, 1);
        lv_obj_set_layout(row, LV_LAYOUT_FLEX);
        lv_obj_set_flex_flow(row, LV_FLEX_FLOW_ROW);
        lv_obj_set_flex_align(row, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
        lv_obj_t *name = make_label(row, weekday_of(day->date, i), &lv_font_montserrat_14, i == 0 ? COL_TEXT : COL_DIM);
        lv_obj_set_width(name, 52);
        lv_obj_t *precis = make_label(row, day->precis[0] ? day->precis : "--", &lv_font_montserrat_14, COL_TEXT);
        lv_obj_set_flex_grow(precis, 1);
        char temps[24];
        char left[8];
        char right[8];
        opt_f lo = day->min_c;
        opt_f hi = day->max_c;
        if (i == 0) {
            /* BOM often omits min and max for the remainder of today. */
            if (!lo.has) {
                lo = wx->tmin;
            }
            if (!hi.has) {
                hi = wx->tmax;
            }
        }
        put_num(left, sizeof(left), lo, 0, "");
        put_num(right, sizeof(right), hi, 0, "");
        snprintf(temps, sizeof(temps), "%s / %s", left, right);
        make_label(row, temps, &lv_font_montserrat_14, COL_TEXT);
        char rain[28];
        if (day->rain_chance.has) {
            snprintf(rain, sizeof(rain), "%.0f%%", day->rain_chance.value);
        } else {
            snprintf(rain, sizeof(rain), "--");
        }
        if (day->rain_range[0]) {
            size_t used = strlen(rain);
            snprintf(rain + used, sizeof(rain) - used, " %s", day->rain_range);
        }
        bool wet = day->rain_chance.has && day->rain_chance.value >= 30.0f;
        make_label(row, rain, &lv_font_montserrat_14, wet ? COL_RAIN : COL_MUTED);
    }
}

static void render_hero(const char *big, uint32_t color, const char *strong, const char *aside)
{
    lv_obj_t *hero = lv_obj_create(s_content);
    style_plain(hero);
    lv_obj_set_width(hero, LV_PCT(100));
    lv_obj_set_flex_grow(hero, 2);
    lv_obj_set_layout(hero, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(hero, LV_FLEX_FLOW_ROW);
    lv_obj_set_flex_align(hero, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
    lv_obj_t *number = make_label(hero, big, &lv_font_montserrat_48, color);
    lv_obj_set_flex_grow(number, 1);
    if ((strong == NULL || strong[0] == '\0') && (aside == NULL || aside[0] == '\0')) {
        return;
    }
    lv_obj_t *side = lv_obj_create(hero);
    style_plain(side);
    lv_obj_set_layout(side, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(side, LV_FLEX_FLOW_COLUMN);
    lv_obj_set_width(side, LV_SIZE_CONTENT);
    lv_obj_set_height(side, LV_SIZE_CONTENT);
    lv_obj_set_style_pad_left(side, 8, 0);
    if (strong != NULL && strong[0] != '\0') {
        make_label(side, strong, &lv_font_montserrat_14, COL_TEXT);
    }
    if (aside != NULL && aside[0] != '\0') {
        make_label(side, aside, &lv_font_montserrat_14, COL_DIM);
    }
}

#define MOON_PX 36

static uint16_t s_moon_px[MOON_PX * MOON_PX];
static lv_image_dsc_t s_moon_dsc;

/* The phase, the picture and the names come from moon.c, shared with the 7". */
static void paint_moon(float phase)
{
    moon_paint_rgb565(s_moon_px, MOON_PX, phase, lv_color_to_u16(lv_color_hex(COL_BG)));
    s_moon_dsc.header.magic = LV_IMAGE_HEADER_MAGIC;
    s_moon_dsc.header.cf = LV_COLOR_FORMAT_RGB565;
    s_moon_dsc.header.flags = 0;
    s_moon_dsc.header.w = MOON_PX;
    s_moon_dsc.header.h = MOON_PX;
    s_moon_dsc.header.stride = MOON_PX * 2;
    s_moon_dsc.data_size = sizeof(s_moon_px);
    s_moon_dsc.data = (const uint8_t *)s_moon_px;
}

static void add_moon_row(void)
{
    lv_obj_t *row = lv_obj_create(s_content);
    style_plain(row);
    lv_obj_set_width(row, LV_PCT(100));
    lv_obj_set_flex_grow(row, 1);
    lv_obj_set_layout(row, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(row, LV_FLEX_FLOW_ROW);
    lv_obj_set_flex_align(row, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
    lv_obj_t *name_label = make_label(row, "Moon", &lv_font_montserrat_14, COL_DIM);
    lv_obj_set_width(name_label, 90);

    time_t now = time(NULL);
    if (now <= 1700000000) {
        make_label(row, "--", &lv_font_montserrat_28, COL_TEXT);
        return;
    }
    double phase = moon_phase_at(now);
    paint_moon((float)phase);
    lv_obj_t *icon = lv_image_create(row);
    lv_image_set_src(icon, &s_moon_dsc);
    lv_obj_set_style_pad_right(icon, 8, 0);
    lv_obj_remove_flag(icon, LV_OBJ_FLAG_CLICKABLE);
    make_label(row, moon_phase_name((float)phase), &lv_font_montserrat_14, COL_TEXT);
}

static void render_pressure(const weather_t *wx)
{
    int digits = strcmp(wx->pressure_unit, "inHg") == 0 ? 2 : 1;
    char big[24];
    char word[24];
    char aside[40];
    put_num(big, sizeof(big), wx->baro, digits, "");
    size_t used = strlen(big);
    snprintf(big + used, sizeof(big) - used, " %s", wx->pressure_unit[0] ? wx->pressure_unit : "hPa");
    if (wx->baro_sim || !wx->baro.has) {
        snprintf(word, sizeof(word), "simulated");
    } else {
        trend_word(pressure_move(wx), word, sizeof(word));
    }
    if (!wx->baro_sim && wx->trend.has) {
        snprintf(aside, sizeof(aside), "%+.1f over 3 h", wx->trend.value);
    } else {
        aside[0] = '\0';
    }
    render_hero(big, COL_TEXT, word, aside);
    char chance[16];
    char meaning[24];
    rain_caption(wx, chance, sizeof(chance));
    rain_meaning(wx, meaning, sizeof(meaning));
    add_line_colored(s_content, "Rain", chance, rain_caption_color(wx), meaning);
    char inside[16];
    put_num(inside, sizeof(inside), wx->in_temp, 1, "\u00b0");
    add_line(s_content, "Inside", inside, s_indoor_local ? "sensor" : wx->in_temp_sim ? "simulated" : "from station");
    char humid[16];
    put_num(humid, sizeof(humid), wx->in_hum, 0, "%");
    add_line(s_content, "Humidity", humid, "inside");
    if (wx->sun_rise[0] || wx->sun_set[0]) {
        char sets[24];
        snprintf(sets, sizeof(sets), "sets %s", wx->sun_set[0] ? wx->sun_set : "--");
        add_line(s_content, "Sun", wx->sun_rise[0] ? wx->sun_rise : "--", sets);
    }
    add_moon_row();
}

static void render_wind(const weather_t *wx)
{
    bool calm = !wx->wind.has || wx->wind.value == 0;
    char big[24];
    char aside[32];
    const char *point = compass_of(wx->dir);
    if (calm) {
        snprintf(big, sizeof(big), "Calm");
    } else {
        snprintf(big, sizeof(big), "%.0f %s", wx->wind.value, wx->wind_unit);
    }
    if (wx->dir.has) {
        snprintf(aside, sizeof(aside), "%.0f deg", wx->dir.value);
    } else {
        snprintf(aside, sizeof(aside), "direction unavailable");
    }
    render_hero(big, wind_active(wx) ? COL_WIND : COL_TEXT, point ? point : (calm ? "--" : ""), aside);
    char gust[24];
    if (wx->gust.has) {
        snprintf(gust, sizeof(gust), "%.0f %s", wx->gust.value, wx->wind_unit);
    } else {
        snprintf(gust, sizeof(gust), "--");
    }
    add_line(s_content, "Gust", gust, "right now");
    char today[24];
    char extra[32];
    if (wx->gust_max.has) {
        snprintf(today, sizeof(today), "%.0f %s", wx->gust_max.value, wx->wind_unit);
    } else {
        snprintf(today, sizeof(today), "--");
    }
    const char *gust_point = compass_of(wx->gust_max_dir);
    char when[20];
    short_when(wx->gust_max_time, when, sizeof(when));
    snprintf(extra, sizeof(extra), "%s%s%s", gust_point ? gust_point : "", (gust_point && when[0]) ? "  " : "", when);
    add_line(s_content, "Today", today, extra);
    add_line(s_content, "Status", wind_active(wx) ? "On rotation" : "Quiet",
             wind_active(wx) ? "strong enough" : "opens from the wind tile");
}

static void render_rain(const weather_t *wx)
{
    opt_f amount = wx->rain_today.has ? wx->rain_today : wx->rain_day;
    char big[24];
    char aside[40];
    put_num(big, sizeof(big), amount, 2, "");
    size_t used = strlen(big);
    snprintf(big + used, sizeof(big) - used, " %s", wx->rain_unit);
    snprintf(aside, sizeof(aside), "rate %.2f %s", wx->rain_rate.has ? wx->rain_rate.value : 0, wx->rain_rate_unit);
    render_hero(big, rain_active(wx) ? COL_RAIN : COL_TEXT, "today", aside);
    char peak[32];
    if (wx->rain_rate_max.has) {
        snprintf(peak, sizeof(peak), "%.2f %s", wx->rain_rate_max.value, wx->rain_rate_unit);
    } else {
        snprintf(peak, sizeof(peak), "--");
    }
    add_line(s_content, "Peak", peak, "since midnight");
    add_line(s_content, "Status", rain_active(wx) ? "On rotation" : "Dry",
             rain_active(wx) ? "rain today or falling" : "opens from the rain tile");
}

static void paint_flags(const weather_t *wx)
{
    lv_obj_clean(s_flags);
    if (!wx->valid) {
        return;
    }
    if (wind_active(wx)) {
        make_label(s_flags, "WIND", &lv_font_montserrat_14, COL_WIND);
    }
    if (rain_active(wx)) {
        make_label(s_flags, "RAIN", &lv_font_montserrat_14, COL_RAIN);
    }
}

static void paint_dots(const weather_t *wx)
{
    lv_obj_clean(s_dots);
    if (!wx->valid) {
        return;
    }
    int pages[PAGE_COUNT];
    int count = auto_pages(wx, pages);
    for (int i = 0; i < count; i++) {
        lv_obj_t *dot = lv_obj_create(s_dots);
        lv_obj_set_size(dot, 8, 8);
        lv_obj_set_style_radius(dot, LV_RADIUS_CIRCLE, 0);
        lv_obj_set_style_border_width(dot, 0, 0);
        bool on = pages[i] == s_page;
        bool alert = pages[i] == PAGE_WIND || pages[i] == PAGE_RAIN;
        lv_obj_set_style_bg_color(dot, lv_color_hex(on ? COL_TEXT : alert ? COL_WIND : 0x3a4654), 0);
        lv_obj_add_flag(dot, LV_OBJ_FLAG_CLICKABLE);
        lv_obj_set_ext_click_area(dot, 12);
        lv_obj_add_event_cb(dot, on_open_page, LV_EVENT_CLICKED, (void *)(intptr_t)pages[i]);
    }
}

static void paint_page(const weather_t *wx)
{
    lv_obj_clean(s_content);
    if (!wx->valid) {
        lv_obj_t *message = make_label(s_content, wx->status[0] ? wx->status : "Waiting for the station",
                                       &lv_font_montserrat_28, COL_TEXT);
        lv_obj_align(message, LV_ALIGN_CENTER, 0, 0);
        lv_label_set_text(s_page_name, "");
        return;
    }
    lv_label_set_text(s_page_name, PAGE_NAME[s_page]);
    if (s_page == PAGE_NOW) {
        render_now(wx);
    } else if (s_page == PAGE_TODAY) {
        render_today(wx);
    } else if (s_page == PAGE_FORECAST) {
        render_forecast(wx);
    } else if (s_page == PAGE_PRESSURE) {
        render_pressure(wx);
    } else if (s_page == PAGE_WIND) {
        render_wind(wx);
    } else {
        render_rain(wx);
    }
}

static void paint_clock(const weather_t *wx)
{
    time_t now = time(NULL);
    if (now > 1700000000) {
        struct tm local;
        localtime_r(&now, &local);
        int hour = local.tm_hour;
        const char *suffix = hour >= 12 ? "pm" : "am";
        int hour12 = hour % 12;
        if (hour12 == 0) {
            hour12 = 12;
        }
        char text[16];
        snprintf(text, sizeof(text), "%d:%02d %s", hour12, local.tm_min, suffix);
        lv_label_set_text(s_clock, text);
        if (wx->valid && wx->epoch > 0) {
            int minutes = (int)((now - (time_t)wx->epoch) / 60);
            if (minutes < 0) {
                minutes = 0;
            }
            char age[16];
            if (minutes < 1) {
                snprintf(age, sizeof(age), "just now");
            } else {
                snprintf(age, sizeof(age), "%dm ago", minutes);
            }
            lv_label_set_text(s_age, age);
            lv_obj_set_style_text_color(s_age, lv_color_hex(minutes > 20 ? COL_HOT : COL_DIM), 0);
        }
        return;
    }
    lv_label_set_text(s_clock, wx->iso_clock[0] ? wx->iso_clock : "--:--");
    lv_label_set_text(s_age, wx->source[0] ? wx->source : "");
    lv_obj_set_style_text_color(s_age, lv_color_hex(COL_DIM), 0);
}

void ui_init(void)
{
    lv_obj_t *screen = lv_screen_active();
    lv_obj_set_style_bg_color(screen, lv_color_hex(COL_BG), 0);
    lv_obj_set_style_bg_opa(screen, LV_OPA_COVER, 0);
    lv_obj_set_style_text_color(screen, lv_color_hex(COL_TEXT), 0);
    lv_obj_remove_flag(screen, LV_OBJ_FLAG_SCROLLABLE | LV_OBJ_FLAG_CLICKABLE);

    lv_obj_t *top = lv_obj_create(screen);
    style_plain(top);
    lv_obj_set_style_bg_color(top, lv_color_hex(COL_BAR), 0);
    lv_obj_set_style_bg_opa(top, LV_OPA_COVER, 0);
    lv_obj_set_size(top, 480, 28);
    lv_obj_align(top, LV_ALIGN_TOP_MID, 0, 0);
    lv_obj_set_layout(top, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(top, LV_FLEX_FLOW_ROW);
    lv_obj_set_flex_align(top, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
    lv_obj_set_style_pad_hor(top, 8, 0);
    lv_obj_set_style_pad_column(top, 6, 0);
    s_place = make_label(top, "Weather", &lv_font_montserrat_14, COL_TEXT);
    s_flags = lv_obj_create(top);
    style_plain(s_flags);
    lv_obj_set_flex_grow(s_flags, 1);
    lv_obj_set_height(s_flags, 20);
    lv_obj_set_layout(s_flags, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(s_flags, LV_FLEX_FLOW_ROW);
    lv_obj_set_style_pad_column(s_flags, 6, 0);
    s_clock = make_label(top, "--:--", &lv_font_montserrat_14, COL_TEXT);

    s_content = lv_obj_create(screen);
    style_plain(s_content);
    lv_obj_set_size(s_content, 480, 222);
    lv_obj_align(s_content, LV_ALIGN_TOP_MID, 0, 28);
    lv_obj_set_layout(s_content, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(s_content, LV_FLEX_FLOW_COLUMN);
    lv_obj_set_style_pad_all(s_content, 6, 0);
    lv_obj_set_style_pad_row(s_content, 4, 0);

    lv_obj_t *foot = lv_obj_create(screen);
    style_plain(foot);
    lv_obj_set_style_bg_color(foot, lv_color_hex(COL_BAR), 0);
    lv_obj_set_style_bg_opa(foot, LV_OPA_COVER, 0);
    lv_obj_set_size(foot, 480, 22);
    lv_obj_align(foot, LV_ALIGN_BOTTOM_MID, 0, 0);
    lv_obj_set_layout(foot, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(foot, LV_FLEX_FLOW_ROW);
    lv_obj_set_flex_align(foot, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
    lv_obj_set_style_pad_hor(foot, 8, 0);
    s_age = make_label(foot, "", &lv_font_montserrat_14, COL_DIM);
    lv_obj_set_width(s_age, 90);
    s_dots = lv_obj_create(foot);
    style_plain(s_dots);
    lv_obj_set_flex_grow(s_dots, 1);
    lv_obj_set_height(s_dots, 16);
    lv_obj_set_layout(s_dots, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(s_dots, LV_FLEX_FLOW_ROW);
    lv_obj_set_flex_align(s_dots, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
    lv_obj_set_style_pad_column(s_dots, 5, 0);
    s_page_name = make_label(foot, "Now", &lv_font_montserrat_14, COL_DIM);
    lv_obj_set_width(s_page_name, 80);
    lv_obj_set_style_text_align(s_page_name, LV_TEXT_ALIGN_RIGHT, 0);

    s_progress = lv_obj_create(screen);
    lv_obj_set_style_bg_color(s_progress, lv_color_hex(0x4c8dff), 0);
    lv_obj_set_style_bg_opa(s_progress, LV_OPA_COVER, 0);
    lv_obj_set_style_border_width(s_progress, 0, 0);
    lv_obj_set_style_radius(s_progress, 0, 0);
    lv_obj_set_size(s_progress, 0, 2);
    lv_obj_align(s_progress, LV_ALIGN_BOTTOM_LEFT, 0, 0);
    lv_obj_remove_flag(s_progress, LV_OBJ_FLAG_CLICKABLE);

    s_shown_at = now_ms();
    snprintf(s_view.status, sizeof(s_view.status), "Starting");
}

void ui_tick(void)
{
    ota_ui_poll();
    ui_wifi_tick();
    weather_t latest;
    uint32_t seq = station_copy(&latest);
    if (seq != s_seq) {
        s_seq = seq;
        s_view = latest;
#if CONFIG_WEATHER_BME280
        s_station = latest;
#endif
        s_dirty = true;
    }
#if CONFIG_WEATHER_BME280
    /* A fresh local reading replaces the station's indoor values (or its
     * "simulated" placeholders). Without one, the page is as before. */
    bme280_reading_t indoor;
    uint32_t indoor_seq = bme280_get(&indoor);
    if (indoor_seq != s_indoor_seq || indoor.valid != s_indoor_valid) {
        s_indoor_seq = indoor_seq;
        s_indoor_valid = indoor.valid;
        s_dirty = true;
    }
    s_indoor_local = false;
    s_view = s_station; /* drop an earlier overlay, e.g. when the sensor stops answering */
    if (s_view.valid && indoor.valid) {
        bool fahrenheit = strchr(s_view.temp_unit, 'F') != NULL;
        s_view.in_temp.has = true;
        s_view.in_temp.value = fahrenheit ? indoor.temp_c * 9.0f / 5.0f + 32.0f : indoor.temp_c;
        s_view.in_temp_sim = false;
        if (indoor.has_humidity) {
            s_view.in_hum.has = true;
            s_view.in_hum.value = indoor.humidity;
            s_view.in_hum_sim = false;
        }
        s_indoor_local = true;
    }
#endif
    int64_t now = now_ms();
    if (s_view.valid && now >= s_hold_until && now - s_shown_at >= ROTATE_MS) {
        int pages[PAGE_COUNT];
        int count = auto_pages(&s_view, pages);
        int index = -1;
        for (int i = 0; i < count; i++) {
            if (pages[i] == s_page) {
                index = i;
            }
        }
        s_page = pages[(index + 1 + count) % count];
        s_shown_at = now;
        s_dirty = true;
    }
    if (now - s_anim_at > 200) {
        int width = 0;
        if (s_view.valid && now >= s_hold_until) {
            int64_t elapsed = now - s_shown_at;
            if (elapsed > ROTATE_MS) {
                elapsed = ROTATE_MS;
            }
            width = (int)(elapsed * 480 / ROTATE_MS);
        }
        if (width != s_progress_w) {
            s_progress_w = width;
            lv_obj_set_width(s_progress, width);
        }
        paint_clock(&s_view);
        s_anim_at = now;
    }
    if (!s_dirty) {
        return;
    }
    s_dirty = false;
    lv_label_set_text(s_place, s_view.place[0] ? s_view.place : "Weather");
    paint_flags(&s_view);
    paint_dots(&s_view);
    paint_page(&s_view);
}
