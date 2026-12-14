#include "ui_wifi.h"

#include <stdio.h>
#include <string.h>

#include "esp_timer.h"
#include "lvgl.h"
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

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

bool ui_wifi_pointer(int x, int y, bool down)
{
    bool busy = s_view != NULL || s_dialog != NULL;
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
}

static void open_dialog(int kind);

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
    case ACT_CANCEL:
    default:
        break;
    }
}

static void add_button(lv_obj_t *box, const char *text, action_t act, bool primary)
{
    lv_obj_t *btn = lv_msgbox_add_footer_button(box, text);
    lv_obj_add_event_cb(btn, on_action, LV_EVENT_CLICKED, (void *)(intptr_t)act);
    if (primary) {
        lv_obj_set_style_bg_color(btn, lv_color_hex(COL_ACCENT), 0);
    } else {
        lv_obj_set_style_bg_color(btn, lv_color_hex(0x2c3846), 0);
    }
    lv_obj_set_style_text_font(btn, FONT_S, 0);
}

static void style_box(lv_obj_t *box)
{
    int32_t w = lv_display_get_horizontal_resolution(NULL);
    int32_t width = w - 40 < 440 ? w - 40 : 440;
    if (w >= 800) {
        width = w / 2;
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
    }
}

/* kind 0: "Wi-Fi setup?"  kind 1: confirm forgetting the saved network. */
static void open_dialog(int kind)
{
    if (s_dialog != NULL) {
        return;
    }
    wifi_setup_status_t st;
    wifi_setup_status(&st);
    char text[128];
    s_dialog = lv_msgbox_create(NULL);
    if (kind == 0) {
        lv_msgbox_add_title(s_dialog, "Wi-Fi setup?");
        if (st.has_credentials) {
            snprintf(text, sizeof(text), "Set up Wi-Fi from your phone.\nSaved network: %.32s%s", st.sta_ssid,
                     st.sta_connected ? " (connected)" : "");
        } else {
            snprintf(text, sizeof(text), "Set up Wi-Fi from your phone.");
        }
        lv_msgbox_add_text(s_dialog, text);
        add_button(s_dialog, "Set up", ACT_SETUP, true);
        if (st.has_credentials) {
            add_button(s_dialog, "Forget Wi-Fi", ACT_FORGET_ASK, false);
        }
        add_button(s_dialog, "Cancel", ACT_CANCEL, false);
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

void ui_wifi_tick(void)
{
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
    if (seq == s_seq) {
        return;
    }
    s_seq = seq;
    if (!st.portal) {
        destroy_view();
        return;
    }
    if (s_view == NULL || strcmp(s_view_pass, st.ap_pass) != 0 || s_view_creds != st.has_credentials) {
        build_view(&st);
    }
    refresh_status(&st);
    memset(&st, 0, sizeof(st));
}
