/* 1024x600 landscape weather console for the 7" JC1060P470C.
 *
 * Open Photo + Scrim layout from docs/DESIGN-7IN-JC1060P470.md: a full-screen
 * backdrop, one vertical scrim, white text with no boxes behind it, four
 * pages that rotate by themselves and can be changed by touch.
 *
 * Phase 1 limits: the backdrop is a gradient chosen from the weather (the
 * microSD photo loader is not written yet), and the stock Montserrat fonts are
 * used. Big numbers are the 48 px font scaled up. Those fonts have no (c) or
 * middle-dot glyphs, so the caption uses "(c)" and a bullet. */
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#include "esp_timer.h"
#include "lvgl.h"
#include "station.h"
#include "ui.h"
#include "weather.h"

#define W 1024
#define H 600
#define MARGIN 24
#define ROTATE_MS 12000
#define RESUME_MS 120000
#define STALE_MIN 20
#define GUST_STRONG 40.0f

#define F16 (&lv_font_montserrat_16)
#define F18 (&lv_font_montserrat_18)
#define F20 (&lv_font_montserrat_20)
#define F22 (&lv_font_montserrat_22)
#define F24 (&lv_font_montserrat_24)
#define F30 (&lv_font_montserrat_30)
#define F32 (&lv_font_montserrat_32)
#define F38 (&lv_font_montserrat_38)
#define F48 (&lv_font_montserrat_48)

#define OPA_DIM 175
#define COL_DARK 0x151c24
#define COL_RED 0xff7070
#define COL_BLUE 0x7cc4ff

enum { PAGE_NOW, PAGE_TODAY, PAGE_FORECAST, PAGE_PWR, PAGE_COUNT };
static const char *TAB_NAME[PAGE_COUNT] = {"Now", "Today", "Forecast", "Baro \xE2\x80\xA2 Wind"};
static const char *WEEKDAY[] = {"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"};
static const char *MONTH[] = {"Jan", "Feb", "Mar", "Apr", "May", "Jun",
                              "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"};
static const char *COMPASS[] = {"N", "NNE", "NE", "ENE", "E", "ESE", "SE", "SSE",
                                "S", "SSW", "SW", "WSW", "W", "WNW", "NW", "NNW"};

typedef enum { SCENE_SUNNY, SCENE_CLOUDY, SCENE_RAIN, SCENE_STORM, SCENE_NIGHT, SCENE_COUNT } scene_t;
typedef enum { ICON_SUN, ICON_PARTLY, ICON_CLOUD, ICON_RAIN, ICON_STORM, ICON_MOON } icon_t;

/* Widgets that change as the data does. */
static lv_obj_t *s_bg;
static lv_obj_t *s_page[PAGE_COUNT];
static lv_obj_t *s_tab[PAGE_COUNT];
static lv_obj_t *s_tab_lbl[PAGE_COUNT];
static lv_obj_t *s_town, *s_region, *s_date, *s_clock;
static lv_obj_t *s_updated, *s_caption, *s_fplace;

/* Now */
static lv_obj_t *n_icon, *n_whole, *n_dec, *n_cond, *n_feels;
static lv_obj_t *n_name[4], *n_val[4];
static lv_obj_t *n_hl, *n_tom, *n_sun;
/* Today */
static lv_obj_t *t_name[6], *t_val[6], *t_sub[6];
/* Forecast */
static lv_obj_t *f_none, *f_col[5], *f_day[5], *f_icon[5], *f_max[5], *f_min[5], *f_txt[5], *f_pop[5], *f_rng[5];
/* Pressure, wind, rain */
static lv_obj_t *p_val, *p_unit, *p_trend, *p_delta;
static lv_obj_t *w_val, *w_gust, *w_max, *w_arrow;
static lv_obj_t *r_val, *r_unit, *r_rate, *r_max, *r_pop;

static lv_point_precise_t s_arrow_pts[5];
static lv_grad_dsc_t s_bg_grad[SCENE_COUNT];
static lv_grad_dsc_t s_scrim_grad[4];

static weather_t s_wx;
static uint32_t s_gen;
static int s_cur;
static int64_t s_shown_at;
static int64_t s_touch_at;
static bool s_paused;
static int s_press_x;
static int s_scene = -1;

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

/* ---- small helpers -------------------------------------------------- */

static bool has(const char *text, const char *needle)
{
    size_t n = strlen(needle);
    for (; *text; ++text) {
        size_t i = 0;
        while (i < n && text[i] && ((text[i] | 0x20) == needle[i])) {
            ++i;
        }
        if (i == n) {
            return true;
        }
    }
    return false;
}

static lv_obj_t *plain(lv_obj_t *parent, int x, int y, int w, int h)
{
    lv_obj_t *o = lv_obj_create(parent);
    lv_obj_remove_style_all(o);
    lv_obj_set_pos(o, x, y);
    lv_obj_set_size(o, w, h);
    lv_obj_remove_flag(o, LV_OBJ_FLAG_CLICKABLE | LV_OBJ_FLAG_SCROLLABLE);
    return o;
}

static lv_obj_t *label(lv_obj_t *parent, const lv_font_t *font, int x, int y, int w,
                       lv_text_align_t align, lv_opa_t opa)
{
    lv_obj_t *l = lv_label_create(parent);
    lv_label_set_long_mode(l, LV_LABEL_LONG_CLIP);
    lv_obj_set_style_text_font(l, font, 0);
    lv_obj_set_style_text_color(l, lv_color_white(), 0);
    lv_obj_set_style_text_opa(l, opa, 0);
    lv_obj_set_style_text_align(l, align, 0);
    lv_obj_set_pos(l, x, y);
    if (w > 0) {
        lv_obj_set_width(l, w);
    }
    lv_obj_remove_flag(l, LV_OBJ_FLAG_CLICKABLE);
    return l;
}

/* One line that ends in "..." when it does not fit its width. */
static void ellipsis(lv_obj_t *l, int line_h)
{
    lv_label_set_long_mode(l, LV_LABEL_LONG_DOT);
    lv_obj_set_height(l, line_h);
}

/* Scale a label about its top-left corner (scale 256 = 1.0). */
static void scale_label(lv_obj_t *l, int scale)
{
    lv_obj_set_style_transform_pivot_x(l, 0, 0);
    lv_obj_set_style_transform_pivot_y(l, 0, 0);
    lv_obj_set_style_transform_scale(l, scale, 0);
}

static void set_text(lv_obj_t *l, const char *text)
{
    if (strcmp(lv_label_get_text(l), text) != 0) {
        lv_label_set_text(l, text);
    }
}

static void rule(lv_obj_t *parent, int x, int y, int w)
{
    lv_obj_t *r = plain(parent, x, y, w, 1);
    lv_obj_set_style_bg_color(r, lv_color_white(), 0);
    lv_obj_set_style_bg_opa(r, 60, 0);
}

static void put_opt(char *out, size_t n, opt_f v, const char *fmt)
{
    if (!v.has) {
        snprintf(out, n, "--");
    } else {
        snprintf(out, n, fmt, (double)v.value);
    }
}

static const char *compass_name(opt_f dir)
{
    if (!dir.has) {
        return "--";
    }
    int idx = (int)lroundf(dir.value / 22.5f) & 15;
    return COMPASS[idx];
}

static float rain_mm(const weather_t *wx, float v)
{
    if (strcmp(wx->rain_unit, "cm") == 0) {
        return v * 10.0f;
    }
    if (strcmp(wx->rain_unit, "in") == 0) {
        return v * 25.4f;
    }
    return v;
}

static void put_rain(const weather_t *wx, char *out, size_t n, opt_f v, const char *suffix)
{
    if (!v.has) {
        snprintf(out, n, "--");
    } else {
        snprintf(out, n, "%.1f%s", (double)rain_mm(wx, v.value), suffix);
    }
}

/* 24-hour "HH:MM" to "h:mm am". Anything else is copied as it is. */
static void clock12(const char *in, char *out, size_t n)
{
    int h, m;
    if (sscanf(in, "%d:%d", &h, &m) == 2 && h >= 0 && h < 24 && m >= 0 && m < 60) {
        snprintf(out, n, "%d:%02d %s", h % 12 == 0 ? 12 : h % 12, m, h < 12 ? "am" : "pm");
    } else {
        snprintf(out, n, "%s", in[0] ? in : "--");
    }
}

static int weekday_of(int y, int m, int d)
{
    static const int t[] = {0, 3, 2, 5, 0, 3, 5, 1, 4, 6, 2, 4};
    if (m < 3) {
        y -= 1;
    }
    return (y + y / 4 - y / 100 + y / 400 + t[m - 1] + d) % 7;
}

static bool day_name(const char *date, char *out, size_t n)
{
    int y, m, d;
    if (sscanf(date, "%d-%d-%d", &y, &m, &d) == 3 && m >= 1 && m <= 12) {
        snprintf(out, n, "%s", WEEKDAY[weekday_of(y, m, d)]);
        return true;
    }
    snprintf(out, n, "--");
    return false;
}

static void strip_stop(char *s)
{
    size_t n = strlen(s);
    while (n && (s[n - 1] == '.' || s[n - 1] == ' ')) {
        s[--n] = 0;
    }
}

/* ---- photo caption --------------------------------------------------
 * Format: "<pin> Location - (c) Credit (Licence)". Parts that are missing are
 * left out. The sidecar is JSON next to the photo: location, credit, licence. */
void ui_7in_caption_format(const char *location, const char *credit, const char *licence,
                           char *out, size_t n)
{
    char credit_txt[96] = "";
    if (credit && credit[0]) {
        bool has_mark = strncmp(credit, "(c)", 3) == 0 || strncmp(credit, "(C)", 3) == 0 ||
                        strncmp(credit, "\xC2\xA9", 2) == 0 || has(credit, "copyright") == true;
        snprintf(credit_txt, sizeof(credit_txt), "%s%s", has_mark ? "" : "(c) ", credit);
        if (licence && licence[0]) {
            size_t len = strlen(credit_txt);
            snprintf(credit_txt + len, sizeof(credit_txt) - len, " (%s)", licence);
        }
    }
    out[0] = 0;
    if (location && location[0]) {
        snprintf(out, n, LV_SYMBOL_GPS " %s%s%s", location, credit_txt[0] ? " \xE2\x80\xA2 " : "", credit_txt);
    } else if (credit_txt[0]) {
        snprintf(out, n, "%s", credit_txt);
    }
}

/* Pull a string value out of a flat JSON object without a JSON parser. */
static bool json_field(const char *json, const char *key, char *out, size_t n)
{
    char pat[32];
    snprintf(pat, sizeof(pat), "\"%s\"", key);
    const char *p = strstr(json, pat);
    if (!p) {
        return false;
    }
    p = strchr(p + strlen(pat), ':');
    if (!p) {
        return false;
    }
    p = strchr(p, '"');
    if (!p) {
        return false;
    }
    ++p;
    size_t i = 0;
    while (*p && *p != '"' && i + 1 < n) {
        if (*p == '\\' && p[1]) {
            ++p;
        }
        out[i++] = *p++;
    }
    out[i] = 0;
    return i > 0;
}

void ui_7in_caption_from_json(const char *json, char *out, size_t n)
{
    char loc[64] = "", cred[64] = "", lic[32] = "";
    json_field(json, "location", loc, sizeof(loc));
    json_field(json, "credit", cred, sizeof(cred));
    json_field(json, "licence", lic, sizeof(lic));
    ui_7in_caption_format(loc, cred, lic, out, n);
}

/* ---- weather icons, drawn from shapes ------------------------------- */

static lv_obj_t *disc(lv_obj_t *p, int x, int y, int d, uint32_t color)
{
    lv_obj_t *o = plain(p, x, y, d, d);
    lv_obj_set_style_radius(o, LV_RADIUS_CIRCLE, 0);
    lv_obj_set_style_bg_color(o, lv_color_hex(color), 0);
    lv_obj_set_style_bg_opa(o, LV_OPA_COVER, 0);
    return o;
}

static lv_obj_t *bar(lv_obj_t *p, int x, int y, int w, int h, uint32_t color)
{
    lv_obj_t *o = plain(p, x, y, w, h);
    lv_obj_set_style_radius(o, h < w ? h / 2 : w / 2, 0);
    lv_obj_set_style_bg_color(o, lv_color_hex(color), 0);
    lv_obj_set_style_bg_opa(o, LV_OPA_COVER, 0);
    return o;
}

static void cloud(lv_obj_t *p, int s, int ox, int oy, uint32_t color)
{
    disc(p, ox + s * 18 / 100, oy + s * 38 / 100, s * 30 / 100, color);
    disc(p, ox + s * 36 / 100, oy + s * 24 / 100, s * 38 / 100, color);
    disc(p, ox + s * 58 / 100, oy + s * 36 / 100, s * 30 / 100, color);
    bar(p, ox + s * 18 / 100, oy + s * 52 / 100, s * 70 / 100, s * 18 / 100, color);
}

static void draw_icon(lv_obj_t *holder, icon_t kind, int s)
{
    /* Rebuild only when the icon changes. */
    void *have = lv_obj_get_user_data(holder);
    if (have == (void *)(intptr_t)(kind + 1)) {
        return;
    }
    lv_obj_set_user_data(holder, (void *)(intptr_t)(kind + 1));
    lv_obj_clean(holder);
    switch (kind) {
    case ICON_SUN:
        disc(holder, s * 18 / 100, s * 18 / 100, s * 64 / 100, 0xffc14d);
        break;
    case ICON_PARTLY:
        disc(holder, s * 40 / 100, s * 4 / 100, s * 52 / 100, 0xffc14d);
        cloud(holder, s, -s * 6 / 100, s * 12 / 100, 0xeef2f7);
        break;
    case ICON_CLOUD:
        cloud(holder, s, 0, 0, 0xeef2f7);
        break;
    case ICON_RAIN:
        cloud(holder, s, 0, -s * 8 / 100, 0xcfd8e3);
        for (int i = 0; i < 3; ++i) {
            bar(holder, s * (28 + i * 18) / 100, s * 66 / 100, s * 6 / 100, s * 20 / 100, 0x5eb0ff);
        }
        break;
    case ICON_STORM:
        cloud(holder, s, 0, -s * 8 / 100, 0x9aa6b6);
        bar(holder, s * 44 / 100, s * 62 / 100, s * 10 / 100, s * 28 / 100, 0xffb020);
        break;
    case ICON_MOON:
        disc(holder, s * 22 / 100, s * 14 / 100, s * 58 / 100, 0xe8eefc);
        break;
    }
}

static icon_t icon_for(const char *precis, bool night)
{
    if (has(precis, "storm") || has(precis, "thunder")) {
        return ICON_STORM;
    }
    if (has(precis, "rain") || has(precis, "shower") || has(precis, "drizzle")) {
        return ICON_RAIN;
    }
    if (has(precis, "partly") || has(precis, "mostly sunny") || has(precis, "mostly clear")) {
        return night ? ICON_MOON : ICON_PARTLY;
    }
    if (has(precis, "cloud") || has(precis, "overcast") || has(precis, "fog")) {
        return ICON_CLOUD;
    }
    return night ? ICON_MOON : ICON_SUN;
}

/* ---- scene and time ------------------------------------------------- */

static bool local_time(struct tm *out)
{
    time_t now = time(NULL);
    if (now < 1700000000) {
        return false;
    }
    localtime_r(&now, out);
    return true;
}

static int minutes_of(const char *hhmm)
{
    int h, m;
    if (sscanf(hhmm, "%d:%d", &h, &m) == 2) {
        return h * 60 + m;
    }
    return -1;
}

static bool is_night(const weather_t *wx)
{
    int rise = minutes_of(wx->sun_rise);
    int set = minutes_of(wx->sun_set);
    int cur = -1;
    struct tm tm;
    if (local_time(&tm)) {
        cur = tm.tm_hour * 60 + tm.tm_min;
    } else {
        cur = minutes_of(wx->iso_clock);
    }
    if (rise < 0 || set < 0 || cur < 0) {
        return false;
    }
    return cur < rise || cur >= set;
}

static const char *precis_today(const weather_t *wx)
{
    return wx->days > 0 ? wx->day[0].precis : "";
}

static scene_t pick_scene(const weather_t *wx)
{
    const char *p = precis_today(wx);
    if ((wx->gust.has && wx->gust.value >= GUST_STRONG) || has(p, "storm") || has(p, "thunder")) {
        return SCENE_STORM;
    }
    if ((wx->rain_rate.has && wx->rain_rate.value > 0) || has(p, "rain") || has(p, "shower")) {
        return SCENE_RAIN;
    }
    if (is_night(wx)) {
        return SCENE_NIGHT;
    }
    if (has(p, "cloud") || has(p, "overcast") || has(p, "fog")) {
        return SCENE_CLOUDY;
    }
    return SCENE_SUNNY;
}

static void init_gradients(void)
{
    static const uint32_t top[SCENE_COUNT] = {0x2f6db5, 0x56606b, 0x2f3d4d, 0x1b1f2e, 0x0b1226};
    static const uint32_t bot[SCENE_COUNT] = {0xe3b27a, 0x9aa4ad, 0x5b6f82, 0x4a4160, 0x24324f};
    static const uint8_t fracs[2] = {0, 255};
    static const lv_opa_t solid[2] = {LV_OPA_COVER, LV_OPA_COVER};
    for (int i = 0; i < SCENE_COUNT; ++i) {
        lv_color_t c[2] = {lv_color_hex(top[i]), lv_color_hex(bot[i])};
        lv_grad_init_stops(&s_bg_grad[i], c, solid, fracs, 2);
        lv_grad_vertical_init(&s_bg_grad[i]);
    }
    /* Scrim: black alpha 0.58, 0.20, 0.10, 0.45, 0.76 at 0, 20, 45, 74, 100 %. */
    static const lv_opa_t stop[5] = {148, 51, 26, 115, 194};
    for (int i = 0; i < 4; ++i) {
        lv_color_t c[2] = {lv_color_black(), lv_color_black()};
        lv_opa_t o[2] = {stop[i], stop[i + 1]};
        lv_grad_init_stops(&s_scrim_grad[i], c, o, fracs, 2);
        lv_grad_vertical_init(&s_scrim_grad[i]);
    }
}

/* ---- pages ---------------------------------------------------------- */

static void build_now(lv_obj_t *p)
{
    n_icon = plain(p, MARGIN, 96, 120, 120);
    n_whole = label(p, F48, 168, 84, 0, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    scale_label(n_whole, 800);
    n_dec = label(p, F48, 0, 0, 0, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    scale_label(n_dec, 341);
    n_cond = label(p, F32, MARGIN, 300, 470, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    n_feels = label(p, F22, MARGIN, 350, 470, LV_TEXT_ALIGN_LEFT, OPA_DIM);

    static const char *names[4] = {"Humidity", "Wind", "Pressure", "Rain today"};
    for (int i = 0; i < 4; ++i) {
        int y = 96 + i * 92;
        rule(p, 520, y, W - 520 - MARGIN);
        /* The wind row's name label also carries the gust on a second line. */
        n_name[i] = label(p, F20, 540, i == 1 ? y + 16 : y + 30, 160, LV_TEXT_ALIGN_LEFT, OPA_DIM);
        lv_label_set_text(n_name[i], names[i]);
        n_val[i] = label(p, F38, 700, y + 22, W - 700 - MARGIN, LV_TEXT_ALIGN_RIGHT, LV_OPA_COVER);
        ellipsis(n_val[i], 48);
    }
    rule(p, 520, 96 + 4 * 92, W - 520 - MARGIN);
    n_hl = label(p, F20, MARGIN, 490, 380, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    ellipsis(n_hl, 24);
    n_tom = label(p, F20, 420, 490, 320, LV_TEXT_ALIGN_CENTER, LV_OPA_COVER);
    ellipsis(n_tom, 24);
    n_sun = label(p, F20, 750, 490, W - 750 - MARGIN, LV_TEXT_ALIGN_RIGHT, LV_OPA_COVER);
    ellipsis(n_sun, 24);
}

static void build_today(lv_obj_t *p)
{
    static const char *names[6] = {"High", "Low", "Strongest gust", "Rain since midnight", "Humidity range", "Sun"};
    for (int i = 0; i < 6; ++i) {
        int x = MARGIN + (i % 3) * 325;
        int y = 100 + (i / 3) * 215;
        rule(p, x, y, 300);
        t_name[i] = label(p, F20, x, y + 14, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
        lv_label_set_text(t_name[i], names[i]);
        if (i == 5) {
            /* "5:55 - 8:21" is too wide at 54 px for a 300 px cell. */
            t_val[i] = label(p, F38, x, y + 56, 300, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
        } else {
            t_val[i] = label(p, F48, x, y + 52, 0, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
            scale_label(t_val[i], 288);
        }
        t_sub[i] = label(p, F20, x, y + 130, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
        ellipsis(t_sub[i], 24);
    }
}

static void build_forecast(lv_obj_t *p)
{
    f_none = label(p, F32, 0, 280, W, LV_TEXT_ALIGN_CENTER, LV_OPA_COVER);
    lv_label_set_text(f_none, "No forecast available.");
    for (int i = 0; i < 5; ++i) {
        int x = MARGIN + i * 195;
        f_col[i] = plain(p, x, 96, 186, 440);
        rule(f_col[i], 0, 0, 180);
        f_day[i] = label(f_col[i], F24, 0, 14, 180, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
        f_icon[i] = plain(f_col[i], 0, 56, 80, 80);
        f_max[i] = label(f_col[i], F48, 0, 150, 180, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
        f_min[i] = label(f_col[i], F24, 0, 212, 180, LV_TEXT_ALIGN_LEFT, OPA_DIM);
        f_txt[i] = label(f_col[i], F18, 0, 256, 180, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
        ellipsis(f_txt[i], 44);
        f_pop[i] = label(f_col[i], F22, 0, 322, 180, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
        f_rng[i] = label(f_col[i], F18, 0, 354, 180, LV_TEXT_ALIGN_LEFT, OPA_DIM);
        ellipsis(f_rng[i], 22);
    }
}

static void build_pwr(lv_obj_t *p)
{
    static const char *titles[3] = {"Pressure", "Wind", "Rain"};
    for (int i = 0; i < 3; ++i) {
        int x = MARGIN + i * 325;
        rule(p, x, 100, 300);
        lv_obj_t *t = label(p, F20, x, 114, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
        lv_label_set_text(t, titles[i]);
    }
    int x0 = MARGIN;
    p_val = label(p, F48, x0, 160, 0, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    scale_label(p_val, 341);
    p_unit = label(p, F24, x0, 245, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    p_trend = label(p, F32, x0, 300, 300, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    ellipsis(p_trend, 38);
    p_delta = label(p, F20, x0, 350, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    ellipsis(p_delta, 24);

    int x1 = MARGIN + 325;
    lv_obj_t *ring = plain(p, x1 + 65, 150, 170, 170);
    lv_obj_set_style_radius(ring, LV_RADIUS_CIRCLE, 0);
    lv_obj_set_style_border_width(ring, 2, 0);
    lv_obj_set_style_border_color(ring, lv_color_white(), 0);
    lv_obj_set_style_border_opa(ring, 110, 0);
    static const char *card[4] = {"N", "E", "S", "W"};
    static const int cx[4] = {150, 244, 150, 56};
    static const int cy[4] = {128, 220, 312, 220};
    for (int i = 0; i < 4; ++i) {
        lv_obj_t *c = label(p, F16, x1 + cx[i] - 8, cy[i] - 10 + (i == 1 || i == 3 ? 0 : 0), 20,
                            LV_TEXT_ALIGN_CENTER, OPA_DIM);
        lv_label_set_text(c, card[i]);
    }
    w_arrow = lv_line_create(p);
    lv_obj_remove_flag(w_arrow, LV_OBJ_FLAG_CLICKABLE);
    lv_obj_set_style_line_width(w_arrow, 5, 0);
    lv_obj_set_style_line_color(w_arrow, lv_color_hex(0xffb020), 0);
    lv_obj_set_style_line_rounded(w_arrow, true, 0);
    lv_obj_set_pos(w_arrow, 0, 0);
    w_val = label(p, F32, x1, 345, 300, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    ellipsis(w_val, 38);
    w_gust = label(p, F20, x1, 392, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    ellipsis(w_gust, 24);
    w_max = label(p, F20, x1, 420, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    ellipsis(w_max, 24);

    int x2 = MARGIN + 650;
    r_val = label(p, F48, x2, 160, 0, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    scale_label(r_val, 341);
    r_unit = label(p, F24, x2, 245, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    lv_label_set_text(r_unit, "mm today");
    r_rate = label(p, F24, x2, 300, 300, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    ellipsis(r_rate, 28);
    r_max = label(p, F20, x2, 342, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    ellipsis(r_max, 24);
    r_pop = label(p, F20, x2, 372, 300, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    ellipsis(r_pop, 24);
}

static void show_page(int page)
{
    if (page < 0) {
        page = PAGE_COUNT - 1;
    }
    if (page >= PAGE_COUNT) {
        page = 0;
    }
    s_cur = page;
    s_shown_at = now_ms();
    for (int i = 0; i < PAGE_COUNT; ++i) {
        if (i == page) {
            lv_obj_remove_flag(s_page[i], LV_OBJ_FLAG_HIDDEN);
        } else {
            lv_obj_add_flag(s_page[i], LV_OBJ_FLAG_HIDDEN);
        }
        bool on = i == page;
        lv_obj_set_style_bg_opa(s_tab[i], on ? 237 : 40, 0);
        lv_obj_set_style_text_color(s_tab_lbl[i], on ? lv_color_hex(COL_DARK) : lv_color_white(), 0);
    }
}

static void user_touched(void)
{
    s_paused = true;
    s_touch_at = now_ms();
}

static void on_tab(lv_event_t *e)
{
    user_touched();
    show_page((int)(intptr_t)lv_event_get_user_data(e));
}

static void on_screen_pressed(lv_event_t *e)
{
    (void)e;
    lv_point_t p;
    lv_indev_get_point(lv_indev_active(), &p);
    s_press_x = p.x;
}

static void on_screen_clicked(lv_event_t *e)
{
    (void)e;
    lv_point_t p;
    lv_indev_get_point(lv_indev_active(), &p);
    if (abs(p.x - s_press_x) > 30) {
        return;
    }
    user_touched();
    if (p.x < W / 3) {
        show_page(s_cur - 1);
    } else if (p.x > 2 * W / 3) {
        show_page(s_cur + 1);
    }
}

static void on_screen_gesture(lv_event_t *e)
{
    (void)e;
    lv_dir_t dir = lv_indev_get_gesture_dir(lv_indev_active());
    if (dir == LV_DIR_LEFT) {
        user_touched();
        show_page(s_cur + 1);
    } else if (dir == LV_DIR_RIGHT) {
        user_touched();
        show_page(s_cur - 1);
    }
}

void ui_init(void)
{
    init_gradients();

    lv_obj_t *scr = lv_screen_active();
    lv_obj_set_style_bg_color(scr, lv_color_black(), 0);
    lv_obj_remove_flag(scr, LV_OBJ_FLAG_SCROLLABLE);
    lv_obj_add_event_cb(scr, on_screen_pressed, LV_EVENT_PRESSED, NULL);
    lv_obj_add_event_cb(scr, on_screen_clicked, LV_EVENT_CLICKED, NULL);
    lv_obj_add_event_cb(scr, on_screen_gesture, LV_EVENT_GESTURE, NULL);

    s_bg = plain(scr, 0, 0, W, H);
    lv_obj_set_style_bg_opa(s_bg, LV_OPA_COVER, 0);
    lv_obj_set_style_bg_grad(s_bg, &s_bg_grad[SCENE_SUNNY], 0);

    static const int seg_y[5] = {0, 120, 270, 444, 600};
    for (int i = 0; i < 4; ++i) {
        lv_obj_t *s = plain(scr, 0, seg_y[i], W, seg_y[i + 1] - seg_y[i]);
        lv_obj_set_style_bg_opa(s, LV_OPA_COVER, 0);
        lv_obj_set_style_bg_grad(s, &s_scrim_grad[i], 0);
    }

    /* Header */
    s_town = label(scr, F30, MARGIN, 10, 230, LV_TEXT_ALIGN_LEFT, LV_OPA_COVER);
    ellipsis(s_town, 36);
    s_region = label(scr, F16, MARGIN, 46, 230, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    ellipsis(s_region, 20);
    for (int i = 0; i < PAGE_COUNT; ++i) {
        lv_obj_t *t = plain(scr, 262 + i * 128, 20, 120, 36);
        lv_obj_add_flag(t, LV_OBJ_FLAG_CLICKABLE);
        lv_obj_set_style_radius(t, 16, 0);
        lv_obj_set_style_bg_color(t, lv_color_white(), 0);
        lv_obj_set_style_bg_opa(t, 40, 0);
        lv_obj_add_event_cb(t, on_tab, LV_EVENT_CLICKED, (void *)(intptr_t)i);
        s_tab[i] = t;
        lv_obj_t *l = lv_label_create(t);
        lv_obj_set_style_text_font(l, F18, 0);
        lv_label_set_text(l, TAB_NAME[i]);
        lv_obj_center(l);
        s_tab_lbl[i] = l;
    }
    s_date = label(scr, F20, 780, 12, W - 780 - MARGIN, LV_TEXT_ALIGN_RIGHT, OPA_DIM);
    s_clock = label(scr, F32, 780, 32, W - 780 - MARGIN, LV_TEXT_ALIGN_RIGHT, LV_OPA_COVER);

    for (int i = 0; i < PAGE_COUNT; ++i) {
        s_page[i] = plain(scr, 0, 0, W, 548);
    }
    build_now(s_page[PAGE_NOW]);
    build_today(s_page[PAGE_TODAY]);
    build_forecast(s_page[PAGE_FORECAST]);
    build_pwr(s_page[PAGE_PWR]);

    /* Footer */
    s_updated = label(scr, F16, MARGIN, 560, 258, LV_TEXT_ALIGN_LEFT, OPA_DIM);
    ellipsis(s_updated, 20);
    s_caption = label(scr, F16, 292, 560, 440, LV_TEXT_ALIGN_CENTER, 210);
    ellipsis(s_caption, 20);
    s_fplace = label(scr, F16, 742, 560, W - 742 - MARGIN, LV_TEXT_ALIGN_RIGHT, OPA_DIM);
    ellipsis(s_fplace, 20);

    s_touch_at = now_ms();
    show_page(PAGE_NOW);
    s_gen = 0;
    memset(&s_wx, 0, sizeof(s_wx));
}

/* ---- refresh -------------------------------------------------------- */

static void update_header(const weather_t *wx)
{
    char town[32], rest[32] = "";
    snprintf(town, sizeof(town), "%s", wx->place[0] ? wx->place : "Weather");
    char *comma = strchr(town, ',');
    if (comma) {
        *comma = 0;
        const char *r = comma + 1;
        while (*r == ' ') {
            ++r;
        }
        snprintf(rest, sizeof(rest), "%s", r);
    }
    set_text(s_town, town);
    set_text(s_region, rest);

    struct tm tm;
    char date[24], clk[24];
    if (local_time(&tm)) {
        snprintf(date, sizeof(date), "%s %d %s", WEEKDAY[tm.tm_wday], tm.tm_mday, MONTH[tm.tm_mon]);
        snprintf(clk, sizeof(clk), "%d:%02d %s", tm.tm_hour % 12 == 0 ? 12 : tm.tm_hour % 12, tm.tm_min,
                 tm.tm_hour < 12 ? "am" : "pm");
    } else {
        date[0] = 0;
        snprintf(clk, sizeof(clk), "%s", wx->iso_clock[0] ? wx->iso_clock : "--:--");
    }
    set_text(s_date, date);
    set_text(s_clock, clk);
}

static void update_footer(const weather_t *wx)
{
    char buf[96];
    uint32_t color = 0xffffff;
    if (!wx->valid) {
        snprintf(buf, sizeof(buf), "%s", wx->status[0] ? wx->status : "Waiting for the station");
    } else if (strcmp(wx->source, "demo") == 0) {
        snprintf(buf, sizeof(buf), "Demo data, no network");
    } else {
        char clk[16];
        clock12(wx->iso_clock, clk, sizeof(clk));
        struct tm tm;
        if (wx->epoch > 0 && local_time(&tm)) {
            int mins = (int)((time(NULL) - (time_t)wx->epoch) / 60);
            if (mins < 0) {
                mins = 0;
            }
            snprintf(buf, sizeof(buf), "Updated %s \xE2\x80\xA2 %d min ago", clk, mins);
            if (mins >= STALE_MIN) {
                color = COL_RED;
            }
        } else {
            snprintf(buf, sizeof(buf), "Updated %s", clk);
        }
    }
    set_text(s_updated, buf);
    lv_obj_set_style_text_color(s_updated, lv_color_hex(color), 0);

    snprintf(buf, sizeof(buf), "Forecast: %s", wx->forecast_place[0] ? wx->forecast_place : wx->place);
    set_text(s_fplace, buf);

    /* The caption belongs to the photo. Phase 1 has a gradient instead of a
     * photo, so there is no caption until the microSD loader is written. */
    set_text(s_caption, "");
}

static void update_now(const weather_t *wx, bool night)
{
    char b[96], c[96];
    const char *p = precis_today(wx);

    if (wx->out_temp.has) {
        int t10 = (int)lroundf(wx->out_temp.value * 10.0f);
        int a = t10 < 0 ? -t10 : t10;
        snprintf(b, sizeof(b), "%s%d", t10 < 0 ? "-" : "", a / 10);
        snprintf(c, sizeof(c), ".%d\xC2\xB0", a % 10);
    } else {
        snprintf(b, sizeof(b), "--");
        c[0] = 0;
    }
    set_text(n_whole, b);
    set_text(n_dec, c);
    lv_obj_update_layout(n_whole);
    int whole_w = lv_obj_get_width(n_whole) * 800 / 256;
    lv_obj_set_pos(n_dec, 168 + whole_w, 84 + (55 * 800 / 256) - (55 * 341 / 256) - 6);

    char cond[48];
    if (wx->rain_rate.has && wx->rain_rate.value > 0) {
        snprintf(cond, sizeof(cond), "Raining");
    } else if (p[0]) {
        snprintf(cond, sizeof(cond), "%s", p);
        strip_stop(cond);
    } else {
        snprintf(cond, sizeof(cond), "%s", night ? "Clear night" : "Conditions");
    }
    set_text(n_cond, cond);
    draw_icon(n_icon, icon_for(wx->rain_rate.has && wx->rain_rate.value > 0 ? "rain" : p, night), 120);

    opt_f feel = wx->out_temp;
    if (wx->heat.has && wx->out_temp.has && wx->heat.value > wx->out_temp.value + 0.5f) {
        feel = wx->heat;
    } else if (wx->chill.has) {
        feel = wx->chill;
    }
    char f1[16], f2[16];
    put_opt(f1, sizeof(f1), feel, "%.1f");
    put_opt(f2, sizeof(f2), wx->dew, "%.1f");
    snprintf(b, sizeof(b), "Feels like %s\xC2\xB0 \xE2\x80\xA2 Dew point %s\xC2\xB0", f1, f2);
    set_text(n_feels, b);

    put_opt(b, sizeof(b), wx->out_hum, "%.0f %%");
    set_text(n_val[0], b);

    char sp[16], gu[16];
    put_opt(sp, sizeof(sp), wx->wind, "%.0f");
    put_opt(gu, sizeof(gu), wx->gust, "%.0f");
    snprintf(b, sizeof(b), "%s %s %s", sp, wx->wind_unit, compass_name(wx->dir));
    set_text(n_val[1], b);
    snprintf(b, sizeof(b), "Wind\nGust %s %s", gu, wx->wind_unit);
    set_text(n_name[1], b);

    if (wx->baro.has) {
        const char *arrow = "";
        if (wx->trend.has) {
            arrow = wx->trend.value > 0.5f ? " " LV_SYMBOL_UP : wx->trend.value < -0.5f ? " " LV_SYMBOL_DOWN : " " LV_SYMBOL_RIGHT;
        }
        snprintf(b, sizeof(b), "%.0f hPa%s", (double)wx->baro.value, arrow);
    } else {
        snprintf(b, sizeof(b), "-- hPa");
    }
    set_text(n_val[2], b);

    put_rain(wx, b, sizeof(b), wx->rain_today, " mm");
    set_text(n_val[3], b);

    char hi[16], lo[16], ht[24], lt[24];
    put_opt(hi, sizeof(hi), wx->tmax, "%.0f");
    put_opt(lo, sizeof(lo), wx->tmin, "%.0f");
    snprintf(ht, sizeof(ht), "%s", wx->tmax_time);
    snprintf(lt, sizeof(lt), "%s", wx->tmin_time);
    snprintf(b, sizeof(b), "High %s\xC2\xB0 %s   Low %s\xC2\xB0 %s", hi, ht, lo, lt);
    set_text(n_hl, b);

    if (wx->days > 1) {
        char mn[12], mx[12], pr[48];
        put_opt(mn, sizeof(mn), wx->day[1].min_c, "%.0f");
        put_opt(mx, sizeof(mx), wx->day[1].max_c, "%.0f");
        snprintf(pr, sizeof(pr), "%s", wx->day[1].precis);
        strip_stop(pr);
        snprintf(b, sizeof(b), "Tomorrow %s %s-%s\xC2\xB0", pr, mn, mx);
    } else {
        b[0] = 0;
    }
    set_text(n_tom, b);

    char rs[16], ss[16];
    clock12(wx->sun_rise, rs, sizeof(rs));
    clock12(wx->sun_set, ss, sizeof(ss));
    snprintf(b, sizeof(b), "Sun %s - %s", rs, ss);
    set_text(n_sun, b);
}

static void update_today(const weather_t *wx)
{
    char b[64], v[24], t[32];

    put_opt(v, sizeof(v), wx->tmax, "%.1f");
    snprintf(b, sizeof(b), "%s\xC2\xB0", v);
    set_text(t_val[0], b);
    set_text(t_sub[0], wx->tmax_time);

    put_opt(v, sizeof(v), wx->tmin, "%.1f");
    snprintf(b, sizeof(b), "%s\xC2\xB0", v);
    set_text(t_val[1], b);
    set_text(t_sub[1], wx->tmin_time);

    put_opt(v, sizeof(v), wx->gust_max, "%.0f");
    snprintf(b, sizeof(b), "%s %s", v, wx->wind_unit);
    set_text(t_val[2], b);
    snprintf(b, sizeof(b), "%s %s", compass_name(wx->gust_max_dir), wx->gust_max_time);
    set_text(t_sub[2], b);

    put_rain(wx, b, sizeof(b), wx->rain_day, " mm");
    set_text(t_val[3], b);
    char rm[24];
    put_rain(wx, rm, sizeof(rm), wx->rain_rate_max, " mm/h");
    snprintf(b, sizeof(b), "Max rate %s", rm);
    set_text(t_sub[3], b);

    char lo[12], hi[12];
    put_opt(lo, sizeof(lo), wx->hum_min, "%.0f");
    put_opt(hi, sizeof(hi), wx->hum_max, "%.0f");
    snprintf(b, sizeof(b), "%s-%s %%", lo, hi);
    set_text(t_val[4], b);
    set_text(t_sub[4], "Today");

    int rh, rm2, sh, sm;
    if (sscanf(wx->sun_rise, "%d:%d", &rh, &rm2) == 2 && sscanf(wx->sun_set, "%d:%d", &sh, &sm) == 2) {
        snprintf(b, sizeof(b), "%d:%02d - %d:%02d", rh % 12 == 0 ? 12 : rh % 12, rm2, sh % 12 == 0 ? 12 : sh % 12, sm);
    } else {
        snprintf(b, sizeof(b), "--");
    }
    set_text(t_val[5], b);
    if (wx->days > 0 && wx->day[0].rain_chance.has) {
        snprintf(t, sizeof(t), "Sunrise - sunset. Rain %.0f%%", (double)wx->day[0].rain_chance.value);
    } else {
        snprintf(t, sizeof(t), "Sunrise - sunset");
    }
    set_text(t_sub[5], t);
}

static void update_forecast(const weather_t *wx)
{
    if (wx->days <= 0) {
        lv_obj_remove_flag(f_none, LV_OBJ_FLAG_HIDDEN);
    } else {
        lv_obj_add_flag(f_none, LV_OBJ_FLAG_HIDDEN);
    }
    for (int i = 0; i < 5; ++i) {
        if (i >= wx->days) {
            lv_obj_add_flag(f_col[i], LV_OBJ_FLAG_HIDDEN);
            continue;
        }
        lv_obj_remove_flag(f_col[i], LV_OBJ_FLAG_HIDDEN);
        const forecast_day_t *d = &wx->day[i];
        char b[64], v[16], nm[8];
        if (i == 0) {
            snprintf(nm, sizeof(nm), "Today");
        } else {
            day_name(d->date, nm, sizeof(nm));
        }
        set_text(f_day[i], nm);
        draw_icon(f_icon[i], icon_for(d->precis, false), 80);

        opt_f mx = d->max_c, mn = d->min_c;
        if (i == 0 && !mx.has) {
            mx = wx->tmax;
        }
        if (i == 0 && !mn.has) {
            mn = wx->tmin;
        }
        put_opt(v, sizeof(v), mx, "%.0f");
        snprintf(b, sizeof(b), "%s\xC2\xB0", v);
        set_text(f_max[i], b);
        put_opt(v, sizeof(v), mn, "%.0f");
        snprintf(b, sizeof(b), "min %s\xC2\xB0", v);
        set_text(f_min[i], b);
        snprintf(b, sizeof(b), "%s", d->precis);
        strip_stop(b);
        set_text(f_txt[i], b);
        if (d->rain_chance.has) {
            snprintf(b, sizeof(b), "%.0f %%", (double)d->rain_chance.value);
            lv_obj_set_style_text_color(f_pop[i], d->rain_chance.value >= 30 ? lv_color_hex(COL_BLUE) : lv_color_white(), 0);
        } else {
            snprintf(b, sizeof(b), "--");
        }
        set_text(f_pop[i], b);
        set_text(f_rng[i], d->rain_range);
    }
}

static void update_pwr(const weather_t *wx)
{
    char b[64];
    if (wx->baro.has) {
        snprintf(b, sizeof(b), "%.0f", (double)wx->baro.value);
    } else {
        snprintf(b, sizeof(b), "--");
    }
    set_text(p_val, b);
    set_text(p_unit, "hPa");
    if (wx->trend.has) {
        const char *word = wx->trend.value > 0.5f ? LV_SYMBOL_UP " Rising" : wx->trend.value < -0.5f ? LV_SYMBOL_DOWN " Falling" : LV_SYMBOL_RIGHT " Steady";
        set_text(p_trend, word);
        snprintf(b, sizeof(b), "%+.1f hPa in 3 h", (double)wx->trend.value);
        set_text(p_delta, b);
    } else {
        set_text(p_trend, "--");
        set_text(p_delta, "");
    }

    char sp[16], gu[16], gm[16];
    put_opt(sp, sizeof(sp), wx->wind, "%.0f");
    snprintf(b, sizeof(b), "%s %s %s", sp, wx->wind_unit, compass_name(wx->dir));
    set_text(w_val, b);
    put_opt(gu, sizeof(gu), wx->gust, "%.0f");
    snprintf(b, sizeof(b), "Gust %s %s", gu, wx->wind_unit);
    set_text(w_gust, b);
    put_opt(gm, sizeof(gm), wx->gust_max, "%.0f");
    snprintf(b, sizeof(b), "Max %s at %s", gm, wx->gust_max_time);
    set_text(w_max, b);

    /* The arrow points at the direction the wind comes from, so it agrees with
     * the compass text ("SSW" means the arrow points to SSW). */
    const float cx = MARGIN + 325 + 150.0f;
    const float cy = 150 + 85.0f;
    static int last_dir = -2;
    int dir_now = wx->dir.has ? (int)lroundf(wx->dir.value) : -1;
    if (dir_now == last_dir) {
        /* The arrow is already where it should be. */
    } else if (wx->dir.has) {
        last_dir = dir_now;
        float th = wx->dir.value * 3.14159265f / 180.0f;
        float sx = sinf(th), sy = -cosf(th);
        float tipx = cx + 62 * sx, tipy = cy + 62 * sy;
        float tailx = cx - 40 * sx, taily = cy - 40 * sy;
        float lx = cx + 40 * sx - 16 * sy, ly = cy + 40 * sy + 16 * sx;
        float rx = cx + 40 * sx + 16 * sy, ry = cy + 40 * sy - 16 * sx;
        s_arrow_pts[0] = (lv_point_precise_t){(int32_t)tailx, (int32_t)taily};
        s_arrow_pts[1] = (lv_point_precise_t){(int32_t)tipx, (int32_t)tipy};
        s_arrow_pts[2] = (lv_point_precise_t){(int32_t)lx, (int32_t)ly};
        s_arrow_pts[3] = (lv_point_precise_t){(int32_t)tipx, (int32_t)tipy};
        s_arrow_pts[4] = (lv_point_precise_t){(int32_t)rx, (int32_t)ry};
        lv_line_set_points(w_arrow, s_arrow_pts, 5);
        lv_obj_remove_flag(w_arrow, LV_OBJ_FLAG_HIDDEN);
    } else {
        last_dir = dir_now;
        lv_obj_add_flag(w_arrow, LV_OBJ_FLAG_HIDDEN);
    }

    put_rain(wx, b, sizeof(b), wx->rain_today, "");
    set_text(r_val, b);
    char rr[24], rm[24];
    put_rain(wx, rr, sizeof(rr), wx->rain_rate, " mm/h");
    snprintf(b, sizeof(b), "Rate %s", rr);
    set_text(r_rate, b);
    put_rain(wx, rm, sizeof(rm), wx->rain_rate_max, " mm/h");
    snprintf(b, sizeof(b), "Max rate %s", rm);
    set_text(r_max, b);
    if (wx->days > 0 && wx->day[0].rain_chance.has) {
        const char *range = wx->day[0].rain_range;
        bool zero = range[0] == 0 || strncmp(range, "0 mm", 4) == 0;
        if (zero) {
            snprintf(b, sizeof(b), "Chance today %.0f%%", (double)wx->day[0].rain_chance.value);
        } else {
            snprintf(b, sizeof(b), "Chance today %.0f%%, %s", (double)wx->day[0].rain_chance.value, range);
        }
    } else {
        b[0] = 0;
    }
    set_text(r_pop, b);
}

void ui_pointer(int x, int y, bool down)
{
    /* Touch goes to LVGL's own pointer device on this board. */
    (void)x;
    (void)y;
    (void)down;
}

void ui_tick(void)
{
    int64_t now = now_ms();
    if (s_paused) {
        if (now - s_touch_at >= RESUME_MS) {
            s_paused = false;
            show_page(PAGE_NOW);
        }
    } else if (now - s_shown_at >= ROTATE_MS) {
        show_page(s_cur + 1);
    }

    weather_t wx;
    uint32_t gen = station_copy(&wx);
    bool changed = gen != s_gen;
    s_gen = gen;
    s_wx = wx;

    bool night = is_night(&s_wx);
    scene_t scene = pick_scene(&s_wx);
    if ((int)scene != s_scene) {
        s_scene = scene;
        lv_obj_set_style_bg_grad(s_bg, &s_bg_grad[scene], 0);
        lv_obj_invalidate(s_bg);
    }

    update_header(&s_wx);
    update_footer(&s_wx);
    (void)changed;
    {
        switch (s_cur) {
        case PAGE_NOW:
            update_now(&s_wx, night);
            break;
        case PAGE_TODAY:
            update_today(&s_wx);
            break;
        case PAGE_FORECAST:
            update_forecast(&s_wx);
            break;
        default:
            update_pwr(&s_wx);
            break;
        }
    }
}
