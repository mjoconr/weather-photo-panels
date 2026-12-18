#include "ui_wifi.h"

#include <stdio.h>
#include <string.h>

#include "esp_timer.h"
#include "galah_pair.h"
#if CONFIG_IDF_TARGET_ESP32P4
#include "photo_galah.h" /* microSD galah cache status */
#include "photo_sd.h"    /* manual microSD format */
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#endif
#include "lvgl.h"
#include "ota.h" /* running firmware version */
#include "sdkconfig.h"
#include "wifi_setup.h"

#ifndef CONFIG_WEATHER_WIFI_SETUP_LONG_PRESS_MS
#define CONFIG_WEATHER_WIFI_SETUP_LONG_PRESS_MS 5000
#endif

#define COL_BG 0x0c1014
#define COL_PANEL 0x171e27
#define COL_TEXT 0xf4f7fb
#define COL_DIM 0x8e9bab
#define COL_OK 0x7ddc8a
#define COL_BAD 0xff9a6c
#define COL_BUSY 0xffc14d
#define COL_ACCENT 0x4c8dff

#define MOVE_SLOP 30

/* Fonts: the 4.3" build enables Montserrat 14, 28 and 48. Fall back to the
 * LVGL default font for any size a board build leaves out. */
#if LV_FONT_MONTSERRAT_14
#define FONT_S (&lv_font_montserrat_14)
#else
#define FONT_S LV_FONT_DEFAULT
#endif
#if LV_FONT_MONTSERRAT_28
#define FONT_M (&lv_font_montserrat_28)
#else
#define FONT_M LV_FONT_DEFAULT
#endif
#if LV_FONT_MONTSERRAT_48
#define FONT_L (&lv_font_montserrat_48)
#else
#define FONT_L FONT_M
#endif

typedef enum {
    ACT_SETUP = 1,
    ACT_FORGET_ASK,
    ACT_FORGET,
    ACT_CANCEL,
    ACT_CLOSE_SETUP,
    ACT_PAIR,
#if CONFIG_IDF_TARGET_ESP32P4
    ACT_FORMAT_ASK,
    ACT_FORMAT,
#endif
} action_t;

static bool s_down;
static bool s_fired;
static bool s_moved;
static int64_t s_down_at;
static int s_x0;
static int s_y0;
static bool s_want_dialog;

static lv_obj_t *s_dialog;
static lv_obj_t *s_view;
static lv_obj_t *s_status;
static lv_obj_t *s_left;
static char s_view_pass[16];
static bool s_view_creds;
static uint32_t s_seq = UINT32_MAX;
static int64_t s_poll_at;

/* galah pairing view */
static lv_obj_t *s_pview;
static lv_obj_t *s_pstatus;
static char s_pview_code[16];
static uint32_t s_pseq = UINT32_MAX;
static bool s_portal_up;

#if CONFIG_IDF_TARGET_ESP32P4
/* Manual SD format: 0 idle, 1 running, 2 done (s_fmt_result set). */
static volatile int s_fmt_state;
static volatile int s_fmt_result;
static lv_obj_t *s_fmt_text; /* text label of the format status dialog */
static int s_fmt_shown = -1;
#endif

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

bool ui_wifi_dialog_open(void)
{
    return s_dialog != NULL || s_want_dialog;
}

bool ui_wifi_pointer(int x, int y, bool down)
{
    bool busy = s_view != NULL || s_dialog != NULL || s_pview != NULL;
    if (down) {
        if (!s_down) {
            s_down = true;
            s_fired = false;
            s_moved = false;
            s_down_at = now_ms();
            s_x0 = x;
            s_y0 = y;
        } else if (!s_fired) {
            int dx = x - s_x0;
            int dy = y - s_y0;
            if (dx * dx + dy * dy > MOVE_SLOP * MOVE_SLOP) {
                s_moved = true;
            }
            if (!s_moved && !busy && wifi_setup_supported() &&
                now_ms() - s_down_at >= CONFIG_WEATHER_WIFI_SETUP_LONG_PRESS_MS) {
                s_fired = true;
                s_want_dialog = true;
            }
        }
        return s_fired || busy;
    }
    bool owned = s_fired || busy;
    s_down = false;
    s_fired = false;
    return owned;
}

static void close_dialog(void)
{
    if (s_dialog != NULL) {
        lv_msgbox_close(s_dialog);
        s_dialog = NULL;
    }
#if CONFIG_IDF_TARGET_ESP32P4
    s_fmt_text = NULL;
    s_fmt_shown = -1;
#endif
}

static void open_dialog(int kind);
#if CONFIG_IDF_TARGET_ESP32P4
static void format_start(void);
#endif

static void on_action(lv_event_t *event)
{
    action_t act = (action_t)(intptr_t)lv_event_get_user_data(event);
    close_dialog();
    switch (act) {
    case ACT_SETUP:
        wifi_setup_open();
        break;
    case ACT_FORGET_ASK:
        open_dialog(1);
        break;
    case ACT_FORGET:
        wifi_setup_forget();
        break;
    case ACT_CLOSE_SETUP:
        wifi_setup_close();
        break;
    case ACT_PAIR:
        galah_pair_request(false);
        break;
#if CONFIG_IDF_TARGET_ESP32P4
    case ACT_FORMAT_ASK:
        open_dialog(2);
        break;
    case ACT_FORMAT:
        format_start();
        break;
#endif
    case ACT_CANCEL:
    default:
        break;
    }
}

static void add_button(lv_obj_t *box, const char *text, action_t act, bool primary)
{
    lv_obj_t *btn = lv_msgbox_add_footer_button(box, text);
    lv_obj_add_event_cb(btn, on_action, LV_EVENT_CLICKED, (void *)(intptr_t)act);
    const bool portrait = lv_display_get_vertical_resolution(NULL) > lv_display_get_horizontal_resolution(NULL);
    if (primary) {
        lv_obj_set_style_bg_color(btn, lv_color_hex(COL_ACCENT), 0);
    } else {
        lv_obj_set_style_bg_color(btn, lv_color_hex(0x2c3846), 0);
    }
    lv_obj_set_style_text_font(btn, portrait ? FONT_M : FONT_S, 0);
    if (portrait) {
        /* 10.1" portrait: one full-width button per row, stacked in the footer. */
        lv_obj_set_width(btn, LV_PCT(100));
        /* LVGL sizes footer buttons to 100% height; in the content-sized column
         * footer that is circular and clips the label text. Size to the label. */
        lv_obj_set_height(btn, LV_SIZE_CONTENT);
        lv_obj_set_style_min_height(btn, 68, 0);
        lv_obj_set_style_pad_hor(btn, 22, 0);
    }
}

static void style_box(lv_obj_t *box)
{
    int32_t w = lv_display_get_horizontal_resolution(NULL);
    int32_t width = w - 40 < 440 ? w - 40 : 440;
    if (w >= 800) {
        width = w / 2;
    }
    const bool portrait = lv_display_get_vertical_resolution(NULL) > lv_display_get_horizontal_resolution(NULL);
    if (portrait && w >= 800) {
        /* 10.1" portrait: wider box, and let it grow to fit every button. */
        width = 640;
        lv_obj_set_height(box, LV_SIZE_CONTENT);
    }
    lv_obj_set_width(box, width);
    lv_obj_set_style_bg_color(box, lv_color_hex(COL_PANEL), 0);
    lv_obj_set_style_text_color(box, lv_color_hex(COL_TEXT), 0);
    lv_obj_set_style_text_font(box, FONT_S, 0);
    lv_obj_set_style_border_color(box, lv_color_hex(0x2c3846), 0);
    lv_obj_set_style_border_width(box, 1, 0);
    lv_obj_t *footer = lv_msgbox_get_footer(box);
    if (footer != NULL) {
        lv_obj_set_style_bg_color(footer, lv_color_hex(COL_PANEL), 0);
        if (portrait) {
            /* Stack the buttons vertically; the default single-row footer
             * height clipped the wrapped buttons on the 10.1". */
            lv_obj_set_width(footer, LV_PCT(100));
            lv_obj_set_height(footer, LV_SIZE_CONTENT);
            lv_obj_set_flex_flow(footer, LV_FLEX_FLOW_COLUMN);
            lv_obj_set_style_pad_all(footer, 16, 0);
            lv_obj_set_style_pad_row(footer, 14, 0);
            lv_obj_set_scrollable(footer, false);
        }
    }
}

#if CONFIG_IDF_TARGET_ESP32P4
static void format_show_result(void);

static void format_task(void *arg)
{
    (void)arg;
    photo_sd_format_result_t r = photo_sd_format();
    s_fmt_result = (int)r;
    s_fmt_state = 2;
    vTaskDelete(NULL);
}

static void format_start(void)
{
    if (s_fmt_state != 1) {
        s_fmt_state = 1;
        if (xTaskCreate(format_task, "sd_format", 6144, NULL, 2, NULL) != pdPASS) {
            s_fmt_result = PHOTO_SD_FORMAT_ERROR;
            s_fmt_state = 2;
        }
    }
    open_dialog(3);
}

static void format_show_result(void)
{
    if (s_fmt_text == NULL) {
        return;
    }
    const char *msg = "Format failed.";
    if (s_fmt_result == PHOTO_SD_FORMAT_OK) {
        msg = "SD card formatted.";
    } else if (s_fmt_result == PHOTO_SD_FORMAT_NO_CARD) {
        msg = "No SD card found.";
    }
    lv_label_set_text(s_fmt_text, msg);
    add_button(s_dialog, "Close", ACT_CANCEL, false);
    s_fmt_shown = 2;
}
#endif

/* kind 0: "Wi-Fi setup?"  kind 1: confirm forgetting the saved network.
 * kind 2: confirm formatting the SD card.  kind 3: SD format status. */
static void open_dialog(int kind)
{
    if (s_dialog != NULL) {
        return;
    }
    wifi_setup_status_t st;
    wifi_setup_status(&st);
    char text[224];
    s_dialog = lv_msgbox_create(NULL);
    if (kind == 0) {
        lv_msgbox_add_title(s_dialog, "Wi-Fi setup?");
        if (st.has_credentials) {
            snprintf(text, sizeof(text), "Set up Wi-Fi from your phone.\nSaved network: %.32s%s", st.sta_ssid,
                     st.sta_connected ? " (connected)" : "");
        } else {
            snprintf(text, sizeof(text), "Set up Wi-Fi from your phone.");
        }
#if CONFIG_IDF_TARGET_ESP32P4
        if (photo_galah_configured()) {
            bool sd_ready = false;
            int sd_count = 0;
            photo_galah_cache_stats(&sd_ready, &sd_count);
            size_t l = strlen(text);
            if (sd_ready) {
                snprintf(text + l, sizeof(text) - l, "\nSD cache: %d photo%s", sd_count, sd_count == 1 ? "" : "s");
            } else {
                snprintf(text + l, sizeof(text) - l, "\nSD cache: no card");
            }
        }
#endif
        {
            /* Running firmware version (same string galah shows for the panel). */
            size_t l = strlen(text);
            snprintf(text + l, sizeof(text) - l, "\nFirmware: %.31s", ota_version());
        }
        lv_msgbox_add_text(s_dialog, text);
        add_button(s_dialog, "Set up", ACT_SETUP, true);
        if (galah_configured() && st.sta_connected) {
            add_button(s_dialog, galah_token_kind() == GALAH_TOKEN_PANEL ? "Re-pair galah" : "Pair galah", ACT_PAIR, false);
        }
        if (st.has_credentials) {
            add_button(s_dialog, "Forget Wi-Fi", ACT_FORGET_ASK, false);
        }
#if CONFIG_IDF_TARGET_ESP32P4
        add_button(s_dialog, "Format SD", ACT_FORMAT_ASK, false);
#endif
        add_button(s_dialog, "Cancel", ACT_CANCEL, false);
#if CONFIG_IDF_TARGET_ESP32P4
    } else if (kind == 2) {
        lv_msgbox_add_title(s_dialog, "Format SD card?");
        lv_msgbox_add_text(s_dialog, "Format SD card? This erases everything on the card and formats it as FAT32.");
        add_button(s_dialog, "Format", ACT_FORMAT, true);
        add_button(s_dialog, "Cancel", ACT_CANCEL, false);
    } else if (kind == 3) {
        lv_msgbox_add_title(s_dialog, "Format SD card");
        s_fmt_text = lv_msgbox_add_text(s_dialog, "Formatting…");
        s_fmt_shown = 1;
        if (s_fmt_state != 1) {
            format_show_result();
        }
#endif
    } else {
        lv_msgbox_add_title(s_dialog, "Forget Wi-Fi?");
        snprintf(text, sizeof(text), "The panel forgets %.32s, goes offline and starts Wi-Fi setup.", st.sta_ssid);
        lv_msgbox_add_text(s_dialog, text);
        add_button(s_dialog, "Forget", ACT_FORGET, true);
        add_button(s_dialog, "Keep", ACT_CANCEL, false);
    }
    style_box(s_dialog);
}

static lv_obj_t *label(lv_obj_t *parent, const char *text, const lv_font_t *font, uint32_t color)
{
    lv_obj_t *l = lv_label_create(parent);
    lv_label_set_text(l, text);
    lv_obj_set_style_text_font(l, font, 0);
    lv_obj_set_style_text_color(l, lv_color_hex(color), 0);
    lv_obj_set_width(l, LV_PCT(100));
    lv_label_set_long_mode(l, LV_LABEL_LONG_MODE_WRAP);
    return l;
}

static void plain(lv_obj_t *obj)
{
    lv_obj_set_style_bg_opa(obj, LV_OPA_TRANSP, 0);
    lv_obj_set_style_border_width(obj, 0, 0);
    lv_obj_set_style_pad_all(obj, 0, 0);
    lv_obj_set_style_radius(obj, 0, 0);
    lv_obj_set_scrollable(obj, false);
}

static void destroy_view(void)
{
    if (s_view != NULL) {
        lv_obj_delete(s_view);
        s_view = NULL;
        s_status = NULL;
        s_left = NULL;
    }
    s_view_pass[0] = '\0';
}

static void on_close(lv_event_t *event)
{
    (void)event;
    wifi_setup_close();
}

static void build_view(const wifi_setup_status_t *st)
{
    destroy_view();
    close_dialog();

    const int32_t w = lv_display_get_horizontal_resolution(NULL);
    const int32_t h = lv_display_get_vertical_resolution(NULL);
    const bool big = w >= 800 || h >= 800;
    const int32_t pad = big ? 32 : 10;
    const lv_font_t *title_font = big ? FONT_L : FONT_M;
    const lv_font_t *body_font = big ? FONT_M : FONT_S;
    const lv_font_t *value_font = big ? FONT_L : FONT_M;

    /* A portrait panel stacks the QR code under the text. */
    const bool portrait = h > w;
    int32_t qr = portrait ? w / 2 : (h - 2 * pad) * 3 / 5;
    if (!portrait && qr > w / 3) {
        qr = w / 3;
    }

    s_view = lv_obj_create(lv_layer_top());
    plain(s_view);
    lv_obj_set_size(s_view, w, h);
    lv_obj_set_style_bg_color(s_view, lv_color_hex(COL_BG), 0);
    lv_obj_set_style_bg_opa(s_view, LV_OPA_COVER, 0);
    lv_obj_set_style_pad_all(s_view, pad, 0);
    lv_obj_set_clickable(s_view, true);
    lv_obj_set_layout(s_view, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(s_view, portrait ? LV_FLEX_FLOW_COLUMN : LV_FLEX_FLOW_ROW);
    lv_obj_set_flex_align(s_view, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
    lv_obj_set_style_pad_column(s_view, pad, 0);
    lv_obj_set_style_pad_row(s_view, pad, 0);

    s_left = lv_obj_create(s_view);
    plain(s_left);
    lv_obj_set_flex_grow(s_left, 1);
    if (portrait) {
        lv_obj_set_width(s_left, LV_PCT(100));
        lv_obj_set_height(s_left, LV_SIZE_CONTENT);
    } else {
        lv_obj_set_height(s_left, LV_PCT(100));
    }
    lv_obj_set_layout(s_left, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(s_left, LV_FLEX_FLOW_COLUMN);
    lv_obj_set_style_pad_row(s_left, big ? 10 : 2, 0);

    label(s_left, "Wi-Fi setup", title_font, COL_TEXT);
    label(s_left, "Join this network on your phone", body_font, COL_DIM);
    label(s_left, st->ap_ssid, value_font, COL_TEXT);
    char line[64];
    snprintf(line, sizeof(line), "Password  %s", st->ap_pass);
    label(s_left, line, body_font, COL_TEXT);
#if LV_USE_QRCODE
    label(s_left, "or scan the code with the camera.", body_font, COL_DIM);
#endif
    snprintf(line, sizeof(line), "The setup page opens. If not, go to %s", st->ap_ip);
    label(s_left, line, body_font, COL_DIM);
    s_status = label(s_left, "", body_font, COL_BUSY);

    if (st->has_credentials) {
        lv_obj_t *btn = lv_button_create(s_left);
        lv_obj_set_style_bg_color(btn, lv_color_hex(0x2c3846), 0);
        lv_obj_set_style_pad_hor(btn, big ? 24 : 12, 0);
        lv_obj_set_style_pad_ver(btn, big ? 12 : 4, 0);
        lv_obj_add_event_cb(btn, on_close, LV_EVENT_CLICKED, NULL);
        lv_obj_t *t = lv_label_create(btn);
        lv_label_set_text(t, "Close");
        lv_obj_set_style_text_font(t, body_font, 0);
    }

#if LV_USE_QRCODE
    char payload[96];
    snprintf(payload, sizeof(payload), "WIFI:T:WPA;S:%s;P:%s;;", st->ap_ssid, st->ap_pass);
    lv_obj_t *code = lv_qrcode_create(s_view);
    lv_qrcode_set_size(code, qr);
    lv_qrcode_set_dark_color(code, lv_color_hex(0x000000));
    lv_qrcode_set_light_color(code, lv_color_hex(0xffffff));
    lv_qrcode_update(code, payload, (uint32_t)strlen(payload));
    /* Quiet zone: a white border so phone cameras find the code. */
    lv_obj_set_style_border_color(code, lv_color_hex(0xffffff), 0);
    lv_obj_set_style_border_width(code, big ? 16 : 6, 0);
    memset(payload, 0, sizeof(payload));
#else
    (void)qr;
#endif

    snprintf(s_view_pass, sizeof(s_view_pass), "%s", st->ap_pass);
    s_view_creds = st->has_credentials;
}

static void refresh_status(const wifi_setup_status_t *st)
{
    if (s_status == NULL) {
        return;
    }
    char text[160];
    uint32_t color = COL_BUSY;
    switch (st->phase) {
    case WIFI_SETUP_PHASE_OK:
        color = COL_OK;
        snprintf(text, sizeof(text), "%s", st->message);
        break;
    case WIFI_SETUP_PHASE_FAILED:
        color = COL_BAD;
        snprintf(text, sizeof(text), "%s", st->message);
        break;
    case WIFI_SETUP_PHASE_TESTING:
        snprintf(text, sizeof(text), "%s...", st->message);
        break;
    default:
        if (st->ap_clients > 0) {
            snprintf(text, sizeof(text), "Phone connected. Pick your network on the page.");
        } else if (st->why == WIFI_SETUP_WHY_JOIN_FAILED) {
            snprintf(text, sizeof(text), "Can't reach %.32s. Still trying in the background.", st->sta_ssid);
        } else {
            snprintf(text, sizeof(text), "Waiting for your phone");
        }
        break;
    }
    if (st->seconds_left > 0 && st->phase != WIFI_SETUP_PHASE_OK) {
        size_t used = strlen(text);
        snprintf(text + used, sizeof(text) - used, "  (closes in %d:%02d)", st->seconds_left / 60,
                 st->seconds_left % 60);
    }
    lv_label_set_text(s_status, text);
    lv_obj_set_style_text_color(s_status, lv_color_hex(color), 0);
}

/* ---- galah pairing view (galah_pair.h) ---- */

static void destroy_pair_view(void)
{
    if (s_pview != NULL) {
        lv_obj_delete(s_pview);
        s_pview = NULL;
        s_pstatus = NULL;
    }
    s_pview_code[0] = '\0';
}

static void on_pair_close(lv_event_t *event)
{
    (void)event;
    galah_pair_cancel();
}

static void on_pair_new(lv_event_t *event)
{
    (void)event;
    galah_pair_new_code();
}

static void pair_button(lv_obj_t *parent, const char *text, lv_event_cb_t cb, bool big, const lv_font_t *font)
{
    lv_obj_t *btn = lv_button_create(parent);
    lv_obj_set_style_bg_color(btn, lv_color_hex(0x2c3846), 0);
    lv_obj_set_style_pad_hor(btn, big ? 24 : 12, 0);
    lv_obj_set_style_pad_ver(btn, big ? 12 : 4, 0);
    lv_obj_add_event_cb(btn, cb, LV_EVENT_CLICKED, NULL);
    lv_obj_t *t = lv_label_create(btn);
    lv_label_set_text(t, text);
    lv_obj_set_style_text_font(t, font, 0);
}

/* Same layout as the Wi-Fi setup view: text on the left (or on top of a
 * portrait panel) and the QR code with a white quiet zone. No secret is shown:
 * the QR code is galah's approve link and the code only identifies the panel. */
static void build_pair_view(const galah_pair_status_t *ps)
{
    destroy_pair_view();
    close_dialog();

    const int32_t w = lv_display_get_horizontal_resolution(NULL);
    const int32_t h = lv_display_get_vertical_resolution(NULL);
    const bool big = w >= 800 || h >= 800;
    const int32_t pad = big ? 32 : 10;
    const lv_font_t *title_font = big ? FONT_L : FONT_M;
    const lv_font_t *body_font = big ? FONT_M : FONT_S;
    const lv_font_t *value_font = big ? FONT_L : FONT_M;
    const bool portrait = h > w;
    int32_t qr = portrait ? w / 2 : (h - 2 * pad) * 3 / 5;
    if (!portrait && qr > w / 3) {
        qr = w / 3;
    }

    s_pview = lv_obj_create(lv_layer_top());
    plain(s_pview);
    lv_obj_set_size(s_pview, w, h);
    lv_obj_set_style_bg_color(s_pview, lv_color_hex(COL_BG), 0);
    lv_obj_set_style_bg_opa(s_pview, LV_OPA_COVER, 0);
    lv_obj_set_style_pad_all(s_pview, pad, 0);
    lv_obj_set_clickable(s_pview, true);
    lv_obj_set_layout(s_pview, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(s_pview, portrait ? LV_FLEX_FLOW_COLUMN : LV_FLEX_FLOW_ROW);
    lv_obj_set_flex_align(s_pview, LV_FLEX_ALIGN_START, LV_FLEX_ALIGN_CENTER, LV_FLEX_ALIGN_CENTER);
    lv_obj_set_style_pad_column(s_pview, pad, 0);
    lv_obj_set_style_pad_row(s_pview, pad, 0);

    lv_obj_t *left = lv_obj_create(s_pview);
    plain(left);
    lv_obj_set_flex_grow(left, 1);
    if (portrait) {
        lv_obj_set_width(left, LV_PCT(100));
        lv_obj_set_height(left, LV_SIZE_CONTENT);
    } else {
        lv_obj_set_height(left, LV_PCT(100));
    }
    lv_obj_set_layout(left, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(left, LV_FLEX_FLOW_COLUMN);
    lv_obj_set_style_pad_row(left, big ? 10 : 2, 0);

    const bool have_code = ps->user_code[0] != '\0';
    label(left, "Pair with galah", title_font, COL_TEXT);
    label(left, "Scan with your phone on your home network to approve this panel.", body_font, COL_DIM);
    if (have_code) {
        label(left, ps->user_code, value_font, COL_TEXT);
        label(left, "Check that galah shows the same code.", body_font, COL_DIM);
    }
    s_pstatus = label(left, "", body_font, COL_BUSY);

    lv_obj_t *row = lv_obj_create(left);
    plain(row);
    lv_obj_set_size(row, LV_PCT(100), LV_SIZE_CONTENT);
    lv_obj_set_layout(row, LV_LAYOUT_FLEX);
    lv_obj_set_flex_flow(row, LV_FLEX_FLOW_ROW);
    lv_obj_set_style_pad_column(row, big ? 16 : 8, 0);
    lv_obj_set_style_pad_top(row, big ? 12 : 4, 0);
    if (have_code) {
        pair_button(row, "New code", on_pair_new, big, body_font);
    }
    pair_button(row, "Close", on_pair_close, big, body_font);

#if LV_USE_QRCODE
    if (have_code && ps->approve_url[0] != '\0') {
        lv_obj_t *code = lv_qrcode_create(s_pview);
        lv_qrcode_set_size(code, qr);
        lv_qrcode_set_dark_color(code, lv_color_hex(0x000000));
        lv_qrcode_set_light_color(code, lv_color_hex(0xffffff));
        lv_qrcode_update(code, ps->approve_url, (uint32_t)strlen(ps->approve_url));
        /* Quiet zone: a white border so phone cameras find the code. */
        lv_obj_set_style_border_color(code, lv_color_hex(0xffffff), 0);
        lv_obj_set_style_border_width(code, big ? 16 : 6, 0);
    }
#else
    (void)qr;
#endif
    snprintf(s_pview_code, sizeof(s_pview_code), "%s", ps->user_code);
}

static void pair_tick(bool portal)
{
    galah_pair_status_t ps;
    uint32_t seq = galah_pair_status(&ps);
    if (portal || ps.phase == GALAH_PAIR_OFF) {
        destroy_pair_view(); /* the Wi-Fi setup view comes first */
        s_pseq = UINT32_MAX;
        return;
    }
    if (seq == s_pseq && s_pview != NULL) {
        return;
    }
    s_pseq = seq;
    if (s_pview == NULL || strcmp(s_pview_code, ps.user_code) != 0) {
        build_pair_view(&ps);
    }
    if (s_pstatus != NULL) {
        uint32_t color = ps.phase == GALAH_PAIR_PAIRED ? COL_OK : ps.phase == GALAH_PAIR_RETRY ? COL_BAD : COL_BUSY;
        lv_label_set_text(s_pstatus, ps.message);
        lv_obj_set_style_text_color(s_pstatus, lv_color_hex(color), 0);
    }
}

void ui_wifi_tick(void)
{
#if CONFIG_IDF_TARGET_ESP32P4
    if (s_fmt_state == 2 && s_fmt_shown == 1 && s_dialog != NULL && s_fmt_text != NULL) {
        format_show_result();
    }
#endif
    if (s_want_dialog) {
        s_want_dialog = false;
        open_dialog(0);
    }
    int64_t now = now_ms();
    if (now - s_poll_at < 250) {
        return;
    }
    s_poll_at = now;
    wifi_setup_status_t st;
    uint32_t seq = wifi_setup_status(&st);
    if (seq != s_seq) {
        s_seq = seq;
        s_portal_up = st.portal;
        if (!st.portal) {
            destroy_view();
        } else {
            if (s_view == NULL || strcmp(s_view_pass, st.ap_pass) != 0 || s_view_creds != st.has_credentials) {
                build_view(&st);
            }
            refresh_status(&st);
        }
    }
    memset(&st, 0, sizeof(st));
    pair_tick(s_portal_up);
}
