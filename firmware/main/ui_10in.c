/* 800x1280 portrait photo frame for the 10.1" JC8012P4A1C (ESP32-P4).
 *
 * Laid out like preview/panel10 (index.html, style.css, app.js) and
 * docs/DESIGN-10IN-JC8012P4A1.md section 6:
 *
 *  - Photos: full screen, exactly as galah renders them (800x1280 baseline
 *    JPEG: portrait photos fill, landscape ones sit over a blurred backdrop).
 *    Decoded by the P4 JPEG engine into two PSRAM slots (ui_photos.c); the
 *    next photo is decoded into the back slot and crossfaded in with the PPA
 *    (CSS: .photo opacity transition 1500 ms). galah (photo_galah.c, frame
 *    mode) shows every photo of the frame in turn; without galah the microSD
 *    or the embedded samples (assets/photos10) take turns every 30 s.
 *  - Caption (.caption): 34 px caption and 24 px "from <sender>" at 28/36 px
 *    padding over a 160 px gradient from black 55 % to clear. The gradient is
 *    multiplied into the decoded photo once, only when there is a caption.
 *    Typographic quotes are swapped for ASCII (the fonts lack them).
 *  - Weather strip (.strip, optional): 290 px at the bottom, a vertical scrim
 *    from rgba(6,9,14,0.55) at the top to rgba(4,6,10,0.94) at the bottom,
 *    with a 1 px rgba(255,255,255,0.22) top border, padding 22/40/22.
 *      r1: 12-hour clock (118 px bold) + am/pm (48 px semibold); weekday
 *          (46 px bold) and date (38 px) right-aligned.
 *      r2: weather icon + whole-number outside temperature (76 px bold);
 *          today's high and low (32 px semibold) right-aligned, or humidity
 *          if high/low are missing. No air pressure.
 *      r3: today's or tomorrow's forecast (26 px semibold, wraps if long) and a Live / last
 *          reading marker (22 px, green or amber dot).
 *    Hidden when there is no outside temperature (photo-only mode), so the
 *    photo uses all 1280 rows. Build with FRAME_WEATHER_STRIP=0 to drop it.
 *  - Night (.night): 21:00-06:00 the screen goes black and the backlight off.
 *    A tap wakes a dim 150 px clock for 30 s.
 *  - Touch: a tap shows the next photo. Long-press opens Wi-Fi setup; galah
 *    pairing shows its QR code (both ui_wifi.c, portrait aware).
 *
 * Fonts: Inter (assets/fonts, tools/gen_assets.js). Icons: the 74 px PNGs
 * shared with the 7" (the preview draws them at 70 px). */
#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <time.h>

#include "assets/fonts/inter_fonts.h"
#include "driver/ppa.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "lvgl.h"
#include "nvs.h"
#include "ota.h"
#include "photo_galah.h"
#include "wifi_setup.h"
#include "station.h"
#include "ui.h"
#include "ui_photos.h"
#include "ui_wifi.h"
#include "weather.h"

#ifndef FRAME_WEATHER_STRIP
#define FRAME_WEATHER_STRIP 1
#endif

static const char *TAG = "ui10";

#define W PHOTO_W
#define H PHOTO_H
#define CAP_H 160
#define STRIP_H 290
#define FADE_MS 1500
#define SLIDE_MS 30000        /* fallback photos (microSD, samples); galah uses its slide time */
#define STALE_S (20 * 60)
#define WAKE_MS 30000
#define NIGHT_START_MIN (21 * 60)
#define NIGHT_END_MIN (6 * 60)
#define BL_DAY 100
#define BL_WAKE 30
#define BOOT_WAIT_MS 30000 /* dark boot: longest wait for NTP before showing the clock anyway */
#define BOOT_NIGHT_NS "ui10"
#define BOOT_NIGHT_KEY "night"

#define FNT(x) (&inter_##x)

static const char *DAYS[] = {"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"};
static const char *MONTHS[] = {"January", "February", "March", "April", "May", "June",
                               "July", "August", "September", "October", "November", "December"};

/* ---- embedded icons (the 74 px set) ------------------------------------- */
#define EMB(sym)                                                        \
    extern const uint8_t emb_##sym##_s[] asm("_binary_" #sym "_start"); \
    extern const uint8_t emb_##sym##_e[] asm("_binary_" #sym "_end");
EMB(icon_sun_74_png)
EMB(icon_moon_74_png)
EMB(icon_cloud_74_png)
EMB(icon_rain_74_png)

typedef enum { ICON_SUN, ICON_MOON, ICON_CLOUD, ICON_RAIN, ICON_COUNT } icon_t;
static lv_image_dsc_t s_icon[ICON_COUNT];

static void png_dsc(lv_image_dsc_t *d, const uint8_t *s, const uint8_t *e)
{
    memset(d, 0, sizeof(*d));
    d->header.magic = LV_IMAGE_HEADER_MAGIC;
    d->header.cf = LV_COLOR_FORMAT_RAW_ALPHA;
    d->header.w = 74;
    d->header.h = 74;
    d->data = s;
    d->data_size = (uint32_t)(e - s);
}

/* ---- small helpers ------------------------------------------------------ */

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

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
    if (hhmm && sscanf(hhmm, "%d:%d", &h, &m) == 2) {
        return h * 60 + m;
    }
    return -1;
}

static bool has(const char *text, const char *needle)
{
    size_t n = strlen(needle);
    for (const char *p = text; *p; ++p) {
        if (strncasecmp(p, needle, n) == 0) {
            return true;
        }
    }
    return false;
}

static void clock12(int h, int m, char *t, size_t tn, char *ap, size_t an)
{
    snprintf(t, tn, "%d:%02d", (h % 12) ? (h % 12) : 12, m);
    snprintf(ap, an, "%s", h < 12 ? "am" : "pm");
}

/* Pull a string value out of a flat JSON object without a JSON parser. */
static bool json_field(const char *json, const char *key, char *out, size_t n)
{
    out[0] = 0;
    if (!json) {
        return false;
    }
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

/* Curly quotes -> ASCII, ellipsis -> "..." (same 3 bytes, never grows). */
static void ascii_punct(char *s)
{
    char *w = s;
    for (const unsigned char *r = (const unsigned char *)s; *r;) {
        if (r[0] == 0xE2 && r[1] == 0x80 && r[2]) {
            unsigned char c = r[2];
            if (c >= 0x98 && c <= 0x9B) {
                *w++ = '\'';
                r += 3;
                continue;
            }
            if (c >= 0x9C && c <= 0x9E) {
                *w++ = '"';
                r += 3;
                continue;
            }
            if (c == 0xA6) {
                *w++ = '.';
                *w++ = '.';
                *w++ = '.';
                r += 3;
                continue;
            }
        }
        *w++ = (char)*r++;
    }
    *w = 0;
}

static void inert(lv_obj_t *o)
{
    lv_obj_set_clickable(o, false);
    lv_obj_set_scrollable(o, false);
}

static lv_obj_t *label(lv_obj_t *p, const lv_font_t *f, uint32_t color)
{
    lv_obj_t *l = lv_label_create(p);
    lv_obj_set_style_text_font(l, f, 0);
    lv_obj_set_style_text_color(l, lv_color_hex(color), 0);
    lv_label_set_text(l, "");
    inert(l);
    return l;
}

/* CSS text-shadow: 0 2px 8px rgba(0,0,0,0.75). */
static void text_shadow(lv_obj_t *o)
{
    lv_obj_set_style_drop_shadow_radius(o, 8, 0);
    lv_obj_set_style_drop_shadow_offset_x(o, 0, 0);
    lv_obj_set_style_drop_shadow_offset_y(o, 2, 0);
    lv_obj_set_style_drop_shadow_color(o, lv_color_black(), 0);
    lv_obj_set_style_drop_shadow_opa(o, 191, 0);
}

static lv_obj_t *box(lv_obj_t *p)
{
    lv_obj_t *o = lv_obj_create(p);
    lv_obj_remove_style_all(o);
    inert(o);
    lv_obj_set_overflow_visible(o, true);
    lv_obj_set_size(o, LV_SIZE_CONTENT, LV_SIZE_CONTENT);
    return o;
}

static lv_obj_t *flex(lv_obj_t *p, lv_flex_flow_t flow, lv_flex_align_t main, lv_flex_align_t cross, int gap)
{
    lv_obj_t *o = box(p);
    lv_obj_set_flex_flow(o, flow);
    lv_obj_set_flex_align(o, main, cross, cross);
    lv_obj_set_style_pad_row(o, gap, 0);
    lv_obj_set_style_pad_column(o, gap, 0);
    return o;
}

/* Distance from the label's bottom edge up to its baseline. */
static int below_baseline(lv_obj_t *l)
{
    const lv_font_t *f = lv_obj_get_style_text_font(l, 0);
    return f->base_line + lv_obj_get_style_pad_bottom(l, 0);
}

/* CSS "align-items: baseline" inside a bottom-aligned flex row. */
static void baseline_with(lv_obj_t *small, lv_obj_t *big)
{
    lv_obj_set_style_translate_y(small, below_baseline(small) - below_baseline(big), 0);
}

/* ---- state -------------------------------------------------------------- */

static lv_obj_t *s_bg[2], *s_mixc;
static photo_slot_t s_slot[2];
static int s_front;
static int s_kind = -1;            /* kind of the photo on screen (-1 = none yet) */
static int s_next_kind;            /* kind asked for next (fallback slideshow) */
static uint32_t s_photo_gen;
static bool s_photo_fallback = true;
static const void *s_photo_src;
static int64_t s_photo_at;         /* when the photo on screen was loaded */
static bool s_want_next;           /* tap: next photo */
static int64_t s_load_fail_at = -100000; /* first photo failed: retry every 5 s */

static lv_obj_t *s_cap, *s_cap_title, *s_cap_who;
static char s_cap_text[2][2][160]; /* per slot: title, sender line */

static lv_obj_t *s_strip, *s_clock, *s_ampm, *s_wday, *s_date;
static lv_obj_t *s_icon_img, *s_temp, *s_hl;
static lv_obj_t *s_fc, *s_live_dot, *s_live;
static int s_strip_key = -1;

static lv_obj_t *s_calm;            /* full-screen clock while there is no photo */
static lv_obj_t *s_night, *s_night_clock;
static bool s_blackout;
static int64_t s_wake_until;
static int s_backlight = -1;

static bool s_wifi_owned, s_finger_down;

/* Dark boot: stay black with the backlight off until NTP sets the clock, so a
 * restart during the night blackout never lights up. Ends when the time is
 * known, when Wi-Fi setup needs the screen, or after BOOT_WAIT_MS (then the
 * last known night state decides: dark at night, dim otherwise). */
static bool s_boot_dark = true;
static bool s_boot_last_night;
static bool s_night_loaded;
static int8_t s_night_saved_val = -1;

static void backlight(int pct)
{
    if (pct != s_backlight) {
        s_backlight = pct;
        p4_backlight_set(pct);
    }
}

/* ---- crossfade (PPA) ---------------------------------------------------- */

#define MIX_BYTES ((size_t)W * H * 2)
static ppa_client_handle_t s_ppa;
static uint8_t *s_mix[2];
static lv_image_dsc_t s_mix_dsc[2];
static int s_mix_w;
static bool s_mix_active, s_fading, s_cap_swapped;
static int s_fade_to = -1, s_fade_pending = -1, s_fade_steps;
static int64_t s_fade_t0;

static bool mix_init(void)
{
    if (!s_ppa) {
        const ppa_client_config_t cc = {.oper_type = PPA_OPERATION_BLEND, .max_pending_trans_num = 1};
        if (ppa_register_client(&cc, &s_ppa) != ESP_OK) {
            s_ppa = NULL;
            ESP_LOGW(TAG, "PPA not available, LVGL crossfade");
            return false;
        }
    }
    for (int i = 0; i < 2; ++i) {
        if (!s_mix[i]) {
            s_mix[i] = heap_caps_aligned_calloc(128, 1, MIX_BYTES, MALLOC_CAP_SPIRAM);
            if (!s_mix[i]) {
                ESP_LOGW(TAG, "no PSRAM for the crossfade buffers, LVGL crossfade");
                return false;
            }
        }
        memset(&s_mix_dsc[i], 0, sizeof(s_mix_dsc[i]));
        s_mix_dsc[i].header.magic = LV_IMAGE_HEADER_MAGIC;
        s_mix_dsc[i].header.cf = LV_COLOR_FORMAT_RGB565;
        s_mix_dsc[i].header.w = W;
        s_mix_dsc[i].header.h = H;
        s_mix_dsc[i].header.stride = W * 2;
        s_mix_dsc[i].data = s_mix[i];
        s_mix_dsc[i].data_size = MIX_BYTES;
    }
    return true;
}

/* Blend the outgoing and incoming photos at alpha v into the free mix buffer
 * and show it: two buffers, so the panel never reads one being written. */
static void mix_frame(int v)
{
    ppa_blend_oper_config_t c;
    memset(&c, 0, sizeof(c));
    c.in_bg = (ppa_in_pic_blk_config_t){.buffer = s_slot[s_front].dsc.data, .pic_w = W, .pic_h = H, .block_w = W, .block_h = H, .blend_cm = PPA_BLEND_COLOR_MODE_RGB565};
    c.in_fg = (ppa_in_pic_blk_config_t){.buffer = s_slot[s_fade_to].dsc.data, .pic_w = W, .pic_h = H, .block_w = W, .block_h = H, .blend_cm = PPA_BLEND_COLOR_MODE_RGB565};
    c.out = (ppa_out_pic_blk_config_t){.buffer = s_mix[s_mix_w], .buffer_size = MIX_BYTES, .pic_w = W, .pic_h = H, .blend_cm = PPA_BLEND_COLOR_MODE_RGB565};
    c.bg_alpha_update_mode = PPA_ALPHA_NO_CHANGE;
    c.fg_alpha_update_mode = PPA_ALPHA_FIX_VALUE;
    c.fg_alpha_fix_val = (uint32_t)v;
    c.mode = PPA_TRANS_MODE_BLOCKING;
    if (ppa_do_blend(s_ppa, &c) != ESP_OK) {
        ESP_LOGW(TAG, "PPA blend failed");
        return;
    }
    lv_image_set_src(s_mixc, &s_mix_dsc[s_mix_w]);
    s_mix_w ^= 1;
}

static void set_caption(int slot)
{
    const char *t = s_cap_text[slot][0], *w = s_cap_text[slot][1];
    lv_label_set_text(s_cap_title, t);
    lv_label_set_text(s_cap_who, w);
    lv_obj_set_hidden(s_cap_who, w[0] == 0);
    lv_obj_set_hidden(s_cap, t[0] == 0);
}

static void fade_exec(void *var, int32_t v)
{
    (void)var;
    ++s_fade_steps;
    if (!s_cap_swapped && v >= 128) {
        s_cap_swapped = true;
        set_caption(s_fade_to);
    }
    if (s_mix_active) {
        mix_frame(v);
    } else {
        lv_obj_set_style_opa(s_bg[s_fade_to], v, 0);
    }
}

static void fade_done(lv_anim_t *a)
{
    (void)a;
    ESP_LOGI(TAG, "crossfade (%s): %d steps in %d ms", s_mix_active ? "PPA" : "LVGL", s_fade_steps,
             (int)((esp_timer_get_time() - s_fade_t0) / 1000));
    int old = s_front;
    s_front = s_fade_to;
    lv_obj_set_style_opa(s_bg[s_front], 255, 0);
    lv_obj_set_hidden(s_bg[s_front], false);
    lv_obj_set_hidden(s_bg[old], true);
    if (s_mix_active) {
        lv_obj_set_hidden(s_mixc, true);
        s_mix_active = false;
    }
    if (!s_cap_swapped) {
        set_caption(s_front);
    }
    s_fading = false;
    s_fade_to = -1;
}

static void start_fade(int n)
{
    s_fading = true;
    s_fade_to = n;
    s_cap_swapped = false;
    s_fade_steps = 0;
    s_fade_t0 = esp_timer_get_time();
    s_mix_active = mix_init();
    if (s_mix_active) {
        mix_frame(0);
        lv_obj_set_hidden(s_mixc, false);
    } else {
        lv_obj_move_to_index(s_bg[n], 1); /* above the outgoing photo */
        lv_obj_set_style_opa(s_bg[n], 0, 0);
        lv_obj_set_hidden(s_bg[n], false);
    }
    lv_anim_t a;
    lv_anim_init(&a);
    lv_anim_set_var(&a, s_bg[n]);
    lv_anim_set_exec_cb(&a, fade_exec);
    lv_anim_set_values(&a, 0, 255);
    lv_anim_set_duration(&a, FADE_MS);
    lv_anim_set_completed_cb(&a, fade_done);
    lv_anim_start(&a);
}

/* The caption's soft top gradient (black 55 % -> clear over 160 px),
 * multiplied into the decoded photo once instead of drawn every frame. */
static void bake_caption_gradient(const lv_image_dsc_t *dsc)
{
    uint8_t *base = (uint8_t *)dsc->data;
    int stride = (int)dsc->header.stride;
    for (int y = 0; y < CAP_H && y < (int)dsc->header.h; ++y) {
        int a = 140 * (CAP_H - y) / CAP_H; /* 0.55 * 255 at the top */
        uint32_t k = (uint32_t)(256 - a);
        uint16_t *row = (uint16_t *)(base + (size_t)y * stride);
        for (int x = 0; x < (int)dsc->header.w; ++x) {
            uint32_t v = row[x];
            uint32_t r = ((v >> 11) * k) >> 8;
            uint32_t g = (((v >> 5) & 0x3f) * k) >> 8;
            uint32_t b = ((v & 0x1f) * k) >> 8;
            row[x] = (uint16_t)((r << 11) | (g << 5) | b);
        }
    }
}

/* Caption and sender from the sidecar: "caption" and "sender" (galah, the
 * 10.1" samples); older sidecars only have location and credit. */
static void caption_from_json(const char *json, char *title, size_t tn, char *who, size_t wn)
{
    char cap[160], snd[64];
    json_field(json, "caption", cap, sizeof(cap));
    if (!json_field(json, "sender", snd, sizeof(snd))) {
        json_field(json, "credit", snd, sizeof(snd));
    }
    if (!cap[0]) {
        json_field(json, "location", cap, sizeof(cap));
    }
    ascii_punct(cap);
    ascii_punct(snd);
    char from[80] = "";
    if (snd[0]) {
        snprintf(from, sizeof(from), "from %s", snd);
    }
    /* As the preview: the title is the caption, else "from <sender>"; the
     * sender line only shows under a caption. */
    snprintf(title, tn, "%s", cap[0] ? cap : from);
    snprintf(who, wn, "%s", cap[0] ? from : "");
}

/* Load the photo for kind into the back slot and crossfade to it. galah
 * ignores the kind (frame mode); the fallbacks pick their photo by it. */
static void show_photo(int kind)
{
    if (s_fading || s_fade_pending >= 0) {
        return; /* the back slot is busy; try again next tick */
    }
    if (now_ms() - s_load_fail_at < 5000) {
        return;
    }
    uint32_t gen = photo_sources_generation();
    bool first = s_kind < 0;
    if (!first && kind == s_kind && gen == s_photo_gen) {
        return;
    }
    int n = first ? s_front : (s_front ^ 1);
    const photo_req_t req = {.kind = kind, .daypart = PHOTO_MIDDAY, .cond = PHOTO_WX_UNSET};
    bool fallback = true;
    int64_t t0 = esp_timer_get_time();
    if (!photo_load_ex(&req, &s_slot[n], &fallback)) {
        s_photo_gen = gen;
        s_load_fail_at = now_ms();
        s_kind = first ? -1 : kind; /* no retry loop; the next slide or source change tries again */
        return;
    }
    if (fallback && photo_galah_configured() && photo_is_embedded(s_slot[n].src)) {
        /* galah is configured: never show the stock samples while waiting for
         * a galah photo (from the SD cache or the network). Stay on the calm
         * clock until one is ready. */
        s_photo_gen = gen;
        s_load_fail_at = now_ms();
        return;
    }
    s_photo_gen = gen;
    if (!first && !fallback && !s_photo_fallback && s_slot[n].src == s_photo_src) {
        s_kind = kind; /* the same galah photo (the next one is still downloading) */
        return;
    }
    s_kind = kind;
    s_photo_fallback = fallback;
    s_photo_src = s_slot[n].src;
    s_photo_at = now_ms();
    s_cap_text[n][0][0] = s_cap_text[n][1][0] = 0;
    caption_from_json(s_slot[n].json, s_cap_text[n][0], sizeof(s_cap_text[n][0]), s_cap_text[n][1],
                      sizeof(s_cap_text[n][1]));
    if (s_cap_text[n][0][0]) {
        bake_caption_gradient(&s_slot[n].dsc);
    }
    lv_image_set_src(s_bg[n], &s_slot[n].dsc);
    ESP_LOGI(TAG, "photo kind %d from %s ready in %d ms%s", kind, fallback ? "a fallback" : "galah",
             (int)((esp_timer_get_time() - t0) / 1000), s_cap_text[n][0][0] ? ", with caption" : "");
    lv_obj_set_hidden(s_calm, true);
    if (first) {
        lv_obj_set_style_opa(s_bg[n], 255, 0);
        lv_obj_set_hidden(s_bg[n], false);
        set_caption(n);
        return;
    }
    s_fade_pending = n; /* started at the end of the tick */
}

/* ---- weather strip ------------------------------------------------------ */

static icon_t icon_for(const char *precis, bool night, bool raining)
{
    if (raining || has(precis, "rain") || has(precis, "shower") || has(precis, "storm") || has(precis, "thunder") ||
        has(precis, "drizzle")) {
        return ICON_RAIN;
    }
    if (night) {
        return ICON_MOON;
    }
    if (strncasecmp(precis, "cloudy", 6) == 0 || has(precis, "overcast") || has(precis, "fog") ||
        has(precis, "mostly cloudy")) {
        return ICON_CLOUD;
    }
    return ICON_SUN;
}

static bool has_weather(const weather_t *wx)
{
    return FRAME_WEATHER_STRIP && wx->valid && wx->out_temp.has;
}

static void f0(char *out, size_t n, opt_f v)
{
    if (v.has) {
        snprintf(out, n, "%ld", lroundf(v.value));
    } else {
        snprintf(out, n, "--");
    }
}

static void strip_precis(char *s)
{
    size_t n = strlen(s);
    while (n && (s[n - 1] == '.' || s[n - 1] == ' ')) {
        s[--n] = 0;
    }
}

static void update_strip(const weather_t *wx, const struct tm *tm, bool time_ok)
{
    char a[96], b[16], hi0[8], lo0[8];
    if (time_ok) {
        clock12(tm->tm_hour, tm->tm_min, a, sizeof(a), b, sizeof(b));
        lv_label_set_text(s_clock, a);
        lv_label_set_text(s_ampm, b);
        lv_label_set_text(s_wday, DAYS[tm->tm_wday]);
        snprintf(a, sizeof(a), "%d %s", tm->tm_mday, MONTHS[tm->tm_mon]);
        lv_label_set_text(s_date, a);
    } else {
        lv_label_set_text(s_clock, "--:--");
        lv_label_set_text(s_ampm, "");
        lv_label_set_text(s_wday, "");
        lv_label_set_text(s_date, "");
    }
    baseline_with(s_ampm, s_clock);

    int mins = time_ok ? tm->tm_hour * 60 + tm->tm_min : minutes_of(wx->iso_clock);
    int rise = minutes_of(wx->sun_rise), set = minutes_of(wx->sun_set);
    bool night = mins >= 0 && (mins < (rise >= 0 ? rise : 360) || mins >= (set >= 0 ? set : 1200));
    const char *p0 = wx->days > 0 ? wx->day[0].precis : "";
    bool raining = wx->rain_rate.has && wx->rain_rate.value > 0;
    lv_image_set_src(s_icon_img, &s_icon[icon_for(p0, night, raining)]);
    f0(b, sizeof(b), wx->out_temp);
    snprintf(a, sizeof(a), "%s\xC2\xB0", b);
    lv_label_set_text(s_temp, a);
    /* Right side of row 2: today's high and low, or humidity if they are missing.
     * Air pressure was dropped from the strip (18 Dec 2026). */
    if (wx->tmax.has && wx->tmin.has) {
        f0(hi0, sizeof(hi0), wx->tmax);
        f0(lo0, sizeof(lo0), wx->tmin);
        snprintf(a, sizeof(a), "High %s\xC2\xB0  \xC2\xB7  Low %s\xC2\xB0", hi0, lo0);
    } else if (wx->out_hum.has) {
        f0(b, sizeof(b), wx->out_hum);
        snprintf(a, sizeof(a), "%s%% humidity", b);
    } else {
        a[0] = 0;
    }
    lv_label_set_text(s_hl, a);

    /* Forecast line: tomorrow after 3 pm, else today. */
    char pr[48], lo[8], hi[8];
    a[0] = 0;
    if (time_ok && tm->tm_hour >= 15 && wx->days > 1) {
        snprintf(pr, sizeof(pr), "%s", wx->day[1].precis);
        strip_precis(pr);
        f0(lo, sizeof(lo), wx->day[1].min_c);
        f0(hi, sizeof(hi), wx->day[1].max_c);
        snprintf(a, sizeof(a), "Tomorrow: %s %s\xE2\x80\x93%s\xC2\xB0", pr, lo, hi);
    } else if (wx->days > 0) {
        snprintf(pr, sizeof(pr), "%s", wx->day[0].precis);
        strip_precis(pr);
        if (wx->day[0].max_c.has) {
            f0(hi, sizeof(hi), wx->day[0].max_c);
            snprintf(a, sizeof(a), "Today: %s, up to %s\xC2\xB0", pr, hi);
        } else {
            snprintf(a, sizeof(a), "Today: %s", pr);
        }
    }
    ascii_punct(a);
    lv_label_set_text(s_fc, a);

    /* Live, or the time of the last reading when it is over 20 min old. */
    time_t now = time(NULL);
    bool live = wx->epoch > 0 && now > 1700000000 && (int64_t)now - wx->epoch <= STALE_S;
    if (live) {
        lv_label_set_text(s_live, "Live");
    } else {
        int at = minutes_of(wx->iso_clock);
        if (at >= 0) {
            char t[8], ap[4];
            clock12(at / 60, at % 60, t, sizeof(t), ap, sizeof(ap));
            snprintf(a, sizeof(a), "%s %s", t, ap);
            lv_label_set_text(s_live, a);
        } else {
            lv_label_set_text(s_live, "Old reading");
        }
    }
    lv_obj_set_style_text_color(s_live, lv_color_hex(live ? 0x9fe3b0 : 0xffc56b), 0);
    lv_obj_set_style_bg_color(s_live_dot, lv_color_hex(live ? 0x3dd07a : 0xffb020), 0);
}

/* ---- touch -------------------------------------------------------------- */

/* The Wi-Fi setup gesture (long-press) and view (ui_wifi.c) take raw touch
 * points; poll LVGL's pointer each tick. While it owns the touch, taps here
 * stand down. */
static void wifi_touch_poll(void)
{
    lv_indev_t *in = lv_indev_get_next(NULL);
    while (in != NULL && lv_indev_get_type(in) != LV_INDEV_TYPE_POINTER) {
        in = lv_indev_get_next(in);
    }
    if (in != NULL) {
        lv_point_t p;
        lv_indev_get_point(in, &p);
        bool down = lv_indev_get_state(in) == LV_INDEV_STATE_PRESSED;
        /* One line per press and per release, to check touch coordinates. */
        if (down && !s_finger_down) {
            ESP_LOGI("touch", "down at x=%d y=%d (panel 800x1280)", (int)p.x, (int)p.y);
        } else if (!down && s_finger_down) {
            ESP_LOGI("touch", "up at x=%d y=%d", (int)p.x, (int)p.y);
        }
        s_wifi_owned = ui_wifi_pointer(p.x, p.y, down);
        s_finger_down = down;
    }
    ui_wifi_tick();
}

static void on_screen_clicked(lv_event_t *e)
{
    (void)e;
    if (s_wifi_owned || s_blackout) {
        return;
    }
    ESP_LOGI(TAG, "tap: next photo");
    s_want_next = true;
}

static void on_night_clicked(lv_event_t *e)
{
    (void)e;
    if (s_wifi_owned) {
        return;
    }
    s_wake_until = now_ms() + WAKE_MS;
    ESP_LOGI(TAG, "tap %s: clock for %d s", s_boot_dark ? "during dark boot" : "at night", WAKE_MS / 1000);
}

/* ---- build -------------------------------------------------------------- */

void ui_init(void)
{
    png_dsc(&s_icon[ICON_SUN], emb_icon_sun_74_png_s, emb_icon_sun_74_png_e);
    png_dsc(&s_icon[ICON_MOON], emb_icon_moon_74_png_s, emb_icon_moon_74_png_e);
    png_dsc(&s_icon[ICON_CLOUD], emb_icon_cloud_74_png_s, emb_icon_cloud_74_png_e);
    png_dsc(&s_icon[ICON_RAIN], emb_icon_rain_74_png_s, emb_icon_rain_74_png_e);

    lv_obj_t *scr = lv_screen_active();
    lv_obj_set_style_bg_color(scr, lv_color_black(), 0);
    lv_obj_set_style_bg_opa(scr, LV_OPA_COVER, 0);
    lv_obj_set_scrollable(scr, false);
    lv_obj_add_event_cb(scr, on_screen_clicked, LV_EVENT_CLICKED, NULL);

    /* Photos (children 0 and 1) and the crossfade picture (2). */
    for (int i = 0; i < 2; ++i) {
        s_bg[i] = lv_image_create(scr);
        lv_obj_set_pos(s_bg[i], 0, 0);
        lv_obj_set_size(s_bg[i], W, H);
        inert(s_bg[i]);
        lv_obj_set_hidden(s_bg[i], true);
    }
    s_mixc = lv_image_create(scr);
    lv_obj_set_pos(s_mixc, 0, 0);
    lv_obj_set_size(s_mixc, W, H);
    inert(s_mixc);
    lv_obj_set_hidden(s_mixc, true);

    /* Calm clock while there is no photo at all. */
    s_calm = label(scr, FNT(bn150), 0xffffff);
    lv_obj_set_style_text_opa(s_calm, 200, 0);
    lv_obj_align(s_calm, LV_ALIGN_CENTER, 0, -120);
    lv_label_set_text(s_calm, "");

    /* Caption: padding 28 36, 34 px title, 24 px sender. */
    s_cap = flex(scr, LV_FLEX_FLOW_COLUMN, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_START, 2);
    lv_obj_set_pos(s_cap, 36, 28);
    lv_obj_set_width(s_cap, W - 72);
    s_cap_title = label(s_cap, FNT(s34), 0xffffff);
    lv_obj_set_width(s_cap_title, W - 72);
    lv_label_set_long_mode(s_cap_title, LV_LABEL_LONG_MODE_DOTS);
    text_shadow(s_cap_title);
    s_cap_who = label(s_cap, FNT(r24), 0xe3e8ef);
    text_shadow(s_cap_who);
    lv_obj_set_hidden(s_cap, true);

    /* Weather strip. */
    s_strip = lv_obj_create(scr);
    lv_obj_remove_style_all(s_strip);
    inert(s_strip);
    lv_obj_set_pos(s_strip, 0, H - STRIP_H);
    lv_obj_set_size(s_strip, W, STRIP_H);
    /* Slimmer frosted scrim: lighter at the top, darker at the bottom, hairline edge. */
    lv_obj_set_style_bg_color(s_strip, lv_color_hex(0x06090e), 0);
    lv_obj_set_style_bg_main_opa(s_strip, 140, 0);
    lv_obj_set_style_bg_grad_color(s_strip, lv_color_hex(0x04060a), 0);
    lv_obj_set_style_bg_grad_opa(s_strip, 240, 0);
    lv_obj_set_style_bg_grad_dir(s_strip, LV_GRAD_DIR_VER, 0);
    lv_obj_set_style_bg_opa(s_strip, LV_OPA_COVER, 0);
    lv_obj_set_style_border_side(s_strip, LV_BORDER_SIDE_TOP, 0);
    lv_obj_set_style_border_width(s_strip, 1, 0);
    lv_obj_set_style_border_color(s_strip, lv_color_white(), 0);
    lv_obj_set_style_border_opa(s_strip, 56, 0);
    lv_obj_set_style_pad_top(s_strip, 22, 0);
    lv_obj_set_style_pad_bottom(s_strip, 22, 0);
    lv_obj_set_style_pad_hor(s_strip, 40, 0);
    lv_obj_set_flex_flow(s_strip, LV_FLEX_FLOW_COLUMN);
    lv_obj_set_flex_align(s_strip, LV_FLEX_ALIGN_SPACE_BETWEEN, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_START);

    lv_obj_t *r1 = flex(s_strip, LV_FLEX_FLOW_ROW, LV_FLEX_ALIGN_SPACE_BETWEEN, LV_FLEX_ALIGN_END, 0);
    lv_obj_set_width(r1, LV_PCT(100));
    lv_obj_t *ck = flex(r1, LV_FLEX_FLOW_ROW, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_END, 10);
    s_clock = label(ck, FNT(bn118), 0xffffff);
    lv_obj_set_style_text_letter_space(s_clock, -2, 0);
    s_ampm = label(ck, FNT(s48), 0xffffff);
    lv_obj_t *dt = flex(r1, LV_FLEX_FLOW_COLUMN, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_END, 0);
    lv_obj_set_style_pad_bottom(dt, 8, 0);
    s_wday = label(dt, FNT(b46), 0xffffff);
    s_date = label(dt, FNT(r38), 0xd8dee8);

    lv_obj_t *r2 = flex(s_strip, LV_FLEX_FLOW_ROW, LV_FLEX_ALIGN_SPACE_BETWEEN, LV_FLEX_ALIGN_CENTER, 0);
    lv_obj_set_width(r2, LV_PCT(100));
    lv_obj_t *tg = flex(r2, LV_FLEX_FLOW_ROW, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, 14);
    s_icon_img = lv_image_create(tg);
    inert(s_icon_img);
    lv_image_set_src(s_icon_img, &s_icon[ICON_SUN]);
    s_temp = label(tg, FNT(bn76), 0xffffff);
    s_hl = label(r2, FNT(s32), 0xe3e8ef);
    lv_obj_set_style_text_align(s_hl, LV_TEXT_ALIGN_RIGHT, 0);

    lv_obj_t *r3 = flex(s_strip, LV_FLEX_FLOW_ROW, LV_FLEX_ALIGN_SPACE_BETWEEN, LV_FLEX_ALIGN_CENTER, 0);
    lv_obj_set_width(r3, LV_PCT(100));
    s_fc = label(r3, FNT(s26), 0xffffff);
    lv_obj_set_width(s_fc, 620);
    /* Wrap a long forecast onto a second line instead of clipping it with dots. */
    lv_label_set_long_mode(s_fc, LV_LABEL_LONG_MODE_WRAP);
    lv_obj_t *lv = flex(r3, LV_FLEX_FLOW_ROW, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, 10);
    s_live_dot = lv_obj_create(lv);
    lv_obj_remove_style_all(s_live_dot);
    inert(s_live_dot);
    lv_obj_set_size(s_live_dot, 18, 18);
    lv_obj_set_style_radius(s_live_dot, 9, 0);
    lv_obj_set_style_bg_opa(s_live_dot, LV_OPA_COVER, 0);
    lv_obj_set_style_bg_color(s_live_dot, lv_color_hex(0x3dd07a), 0);
    s_live = label(lv, FNT(r22), 0x9fe3b0);
    lv_obj_set_hidden(s_strip, true);

    /* Night blackout: black, on top, tap for the dim clock. */
    s_night = lv_obj_create(scr);
    lv_obj_remove_style_all(s_night);
    lv_obj_set_pos(s_night, 0, 0);
    lv_obj_set_size(s_night, W, H);
    lv_obj_set_style_bg_color(s_night, lv_color_black(), 0);
    lv_obj_set_style_bg_opa(s_night, LV_OPA_COVER, 0);
    lv_obj_set_scrollable(s_night, false);
    lv_obj_set_clickable(s_night, true);
    lv_obj_add_event_cb(s_night, on_night_clicked, LV_EVENT_CLICKED, NULL);
    s_night_clock = label(s_night, FNT(bn150), 0xffffff);
    lv_obj_set_style_text_opa(s_night_clock, 56, 0); /* rgba(255,255,255,0.22) */
    lv_obj_center(s_night_clock);
    lv_obj_set_hidden(s_night_clock, true);
    lv_obj_set_hidden(s_night, true);

    ESP_LOGI(TAG, "photo frame UI %dx%d (portrait), strip %s", W, H, FRAME_WEATHER_STRIP ? "when weather is configured" : "off");
}

void ui_pointer(int x, int y, bool down)
{
    /* Touch goes to LVGL's own pointer device on this board. */
    (void)x;
    (void)y;
    (void)down;
}

/* ---- tick --------------------------------------------------------------- */

static void boot_night_load(void)
{
    nvs_handle_t h;
    uint8_t v = 0;
    if (nvs_open(BOOT_NIGHT_NS, NVS_READONLY, &h) == ESP_OK) {
        if (nvs_get_u8(h, BOOT_NIGHT_KEY, &v) == ESP_OK) {
            s_boot_last_night = v != 0;
        }
        nvs_close(h);
    }
    s_night_saved_val = (int8_t)s_boot_last_night;
}

/* Remember whether the panel is in the night blackout, for the next boot. */
static void boot_night_save(bool black)
{
    if (s_night_saved_val == (int8_t)black) {
        return;
    }
    nvs_handle_t h;
    if (nvs_open(BOOT_NIGHT_NS, NVS_READWRITE, &h) == ESP_OK) {
        if (nvs_set_u8(h, BOOT_NIGHT_KEY, black ? 1 : 0) == ESP_OK && nvs_commit(h) == ESP_OK) {
            s_night_saved_val = (int8_t)black;
        }
        nvs_close(h);
    }
}

/* Before NTP: black screen, backlight off. A tap shows the dim "--:--" clock. */
static void boot_dark_show(void)
{
    if (!s_blackout) {
        s_blackout = true;
        lv_obj_set_hidden(s_night, false);
    }
    bool awake = now_ms() < s_wake_until;
    if (awake) {
        lv_label_set_text(s_night_clock, "--:--");
    }
    lv_obj_set_hidden(s_night_clock, !awake);
    backlight(awake ? BL_WAKE : 0);
}

static void night_tick(const struct tm *tm, bool time_ok)
{
    if (!s_night_loaded) {
        s_night_loaded = true; /* NVS is up once the UI ticks (after Wi-Fi start) */
        boot_night_load();
        ESP_LOGI(TAG, "dark boot: backlight stays off until the time is known (night at last power-off: %s)",
                 s_boot_last_night ? "yes" : "no");
    }
    wifi_setup_status_t st;
    wifi_setup_status(&st);
    bool setup = st.portal || !st.has_credentials || ui_wifi_dialog_open();
    if (!time_ok && !setup) {
        /* No clock yet. Dark for the first BOOT_WAIT_MS; after that keep dark
         * only if the panel was in the night blackout when it last knew the time. */
        bool waiting = now_ms() < BOOT_WAIT_MS;
        if (waiting || s_boot_last_night) {
            if (!waiting && s_boot_dark) {
                ESP_LOGI(TAG, "dark boot: no time after %d s, staying dark (night at last power-off)",
                         BOOT_WAIT_MS / 1000);
            }
            s_boot_dark = true;
            boot_dark_show();
            return;
        }
    }
    if (s_boot_dark) {
        s_boot_dark = false;
        ESP_LOGI(TAG, "dark boot over: %s", time_ok ? "time known" : setup ? "Wi-Fi setup needs the screen" : "no time, showing the clock");
        if (!time_ok) {
            /* Day (or setup): leave the black overlay used by the dark boot. */
            s_blackout = false;
            lv_obj_set_hidden(s_night, true);
            s_wake_until = 0;
        }
    }
    int t = time_ok ? tm->tm_hour * 60 + tm->tm_min : -1;
    bool black = t >= 0 && (NIGHT_START_MIN > NIGHT_END_MIN ? (t >= NIGHT_START_MIN || t < NIGHT_END_MIN)
                                                            : (t >= NIGHT_START_MIN && t < NIGHT_END_MIN));
    if (time_ok) {
        boot_night_save(black);
    }
    if (black != s_blackout) {
        s_blackout = black;
        lv_obj_set_hidden(s_night, !black);
        ESP_LOGI(TAG, "night blackout %s", black ? "on" : "off");
        if (!black) {
            s_wake_until = 0;
        }
    }
    if (!black) {
        backlight(BL_DAY);
        return;
    }
    bool awake = now_ms() < s_wake_until;
    if (awake) {
        char c[8], ap[4];
        clock12(tm->tm_hour, tm->tm_min, c, sizeof(c), ap, sizeof(ap));
        lv_label_set_text(s_night_clock, c);
    }
    lv_obj_set_hidden(s_night_clock, !awake);
    backlight(awake ? BL_WAKE : 0);
}

static void ui_tick_body(void)
{
    struct tm tm;
    bool time_ok = local_time(&tm);
    night_tick(&tm, time_ok);

    /* Photos: not while dark (as the preview: no slides in the blackout). */
    if (!s_blackout) {
        int kind = s_kind < 0 ? s_next_kind : s_kind;
        bool next = s_want_next || (s_photo_fallback && s_kind >= 0 && now_ms() - s_photo_at >= SLIDE_MS);
        if (next && !s_fading && s_fade_pending < 0) {
            s_want_next = false;
            if (s_photo_fallback) {
                s_next_kind = (kind + 1) % PHOTO_COUNT; /* the fallbacks take turns by kind */
                kind = s_next_kind;
            } else {
                photo_galah_next(); /* galah moves on and bumps the generation */
            }
        }
        show_photo(kind);
    }

    /* Calm full-screen clock until the first photo is up. */
    if (s_kind < 0) {
        char c[8], ap[4];
        if (time_ok) {
            clock12(tm.tm_hour, tm.tm_min, c, sizeof(c), ap, sizeof(ap));
        } else {
            snprintf(c, sizeof(c), "--:--");
        }
        lv_label_set_text(s_calm, c);
        lv_obj_set_hidden(s_calm, false);
    }

    /* Strip: redraw on new data or a new minute. */
    weather_t wx;
    uint32_t gen = station_copy(&wx);
    bool show = has_weather(&wx);
    int key = show ? (int)((gen * 2654435761u) ^ (uint32_t)((time_ok ? tm.tm_hour * 60 + tm.tm_min : 0) * 31)) : -2;
    if (key != s_strip_key) {
        s_strip_key = key;
        if (show) {
            update_strip(&wx, &tm, time_ok);
        }
        lv_obj_set_hidden(s_strip, !show);
    }
}

void ui_tick(void)
{
    ota_ui_poll();
    wifi_touch_poll();
    ui_tick_body();
    if (s_fade_pending >= 0) {
        int n = s_fade_pending;
        s_fade_pending = -1;
        start_fade(n);
    }
}
