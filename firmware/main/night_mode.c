#include "night_mode.h"

#include "esp_log.h"
#include "esp_timer.h"
#include "nvs.h"

static const char *TAG = "night";

#define BOOT_WAIT_MS 30000 /* dark boot: longest wait for NTP */
#define LAST_NS "ui10"     /* last known night blackout, kept from the 10.1" build */
#define LAST_KEY "night"
#define CFG_NS "night"

static night_mode_config_t s_cfg = {
    .enabled = true,
    .start_min = 21 * 60,
    .end_min = 6 * 60,
    .bl_day = 100,
    .bl_wake_dim = 30,
    .bl_night_read = 45,
    .wake_sec = 30,
    .read_sec = 45,
    .far_cm = 250,
    .near_cm = 100,
};
static bool s_loaded;

static night_mode_state_t s_state = NIGHT_MODE_DARK; /* dark boot */
static int64_t s_until;                              /* end of the active wake/read, ms */
static bool s_boot = true;
static bool s_last_night;
static int8_t s_last_saved = -1;
static bool s_in_night;
static bool s_setup_was;

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

static uint16_t clamp16(uint16_t v, uint16_t lo, uint16_t hi)
{
    return v < lo ? lo : v > hi ? hi : v;
}

static void sanitize(night_mode_config_t *c)
{
    c->start_min = clamp16(c->start_min, 0, 24 * 60 - 1);
    c->end_min = clamp16(c->end_min, 0, 24 * 60 - 1);
    c->bl_day = (uint8_t)clamp16(c->bl_day, 5, 100);
    c->bl_wake_dim = (uint8_t)clamp16(c->bl_wake_dim, 1, 100);
    c->bl_night_read = (uint8_t)clamp16(c->bl_night_read, 1, 100);
    c->wake_sec = clamp16(c->wake_sec, 5, 3600);
    c->read_sec = clamp16(c->read_sec, 5, 3600);
    c->far_cm = clamp16(c->far_cm, 10, 1000);
    c->near_cm = clamp16(c->near_cm, 10, 1000);
    if (c->near_cm > c->far_cm) {
        c->near_cm = c->far_cm;
    }
}

static void load(void)
{
    if (s_loaded) {
        return;
    }
    s_loaded = true; /* NVS is up once the UI ticks (after Wi-Fi start) */
    nvs_handle_t h;
    uint8_t v8;
    uint16_t v16;
    if (nvs_open(LAST_NS, NVS_READONLY, &h) == ESP_OK) {
        if (nvs_get_u8(h, LAST_KEY, &v8) == ESP_OK) {
            s_last_night = v8 != 0;
        }
        nvs_close(h);
    }
    s_last_saved = (int8_t)s_last_night;
    if (nvs_open(CFG_NS, NVS_READONLY, &h) == ESP_OK) {
        if (nvs_get_u8(h, "enabled", &v8) == ESP_OK) {
            s_cfg.enabled = v8 != 0;
        }
        if (nvs_get_u16(h, "start_min", &v16) == ESP_OK) {
            s_cfg.start_min = v16;
        }
        if (nvs_get_u16(h, "end_min", &v16) == ESP_OK) {
            s_cfg.end_min = v16;
        }
        if (nvs_get_u8(h, "bl_day", &v8) == ESP_OK) {
            s_cfg.bl_day = v8;
        }
        if (nvs_get_u8(h, "bl_wake", &v8) == ESP_OK) {
            s_cfg.bl_wake_dim = v8;
        }
        if (nvs_get_u8(h, "bl_read", &v8) == ESP_OK) {
            s_cfg.bl_night_read = v8;
        }
        if (nvs_get_u16(h, "wake_sec", &v16) == ESP_OK) {
            s_cfg.wake_sec = v16;
        }
        if (nvs_get_u16(h, "read_sec", &v16) == ESP_OK) {
            s_cfg.read_sec = v16;
        }
        if (nvs_get_u16(h, "far_cm", &v16) == ESP_OK) {
            s_cfg.far_cm = v16;
        }
        if (nvs_get_u16(h, "near_cm", &v16) == ESP_OK) {
            s_cfg.near_cm = v16;
        }
        nvs_close(h);
    }
    sanitize(&s_cfg);
    ESP_LOGI(TAG, "dark boot: backlight stays off until the time is known (night at last power-off: %s); night %s %02u:%02u-%02u:%02u",
             s_last_night ? "yes" : "no", s_cfg.enabled ? "on" : "off", s_cfg.start_min / 60, s_cfg.start_min % 60,
             s_cfg.end_min / 60, s_cfg.end_min % 60);
}

void night_mode_get_config(night_mode_config_t *out)
{
    load();
    *out = s_cfg;
}

void night_mode_set_config(const night_mode_config_t *cfg)
{
    load();
    night_mode_config_t c = *cfg;
    sanitize(&c);
    nvs_handle_t h;
    if (nvs_open(CFG_NS, NVS_READWRITE, &h) != ESP_OK) {
        ESP_LOGW(TAG, "cannot open NVS to save the night settings");
        return;
    }
    bool ok = nvs_set_u8(h, "enabled", c.enabled ? 1 : 0) == ESP_OK &&
              nvs_set_u16(h, "start_min", c.start_min) == ESP_OK && nvs_set_u16(h, "end_min", c.end_min) == ESP_OK &&
              nvs_set_u8(h, "bl_day", c.bl_day) == ESP_OK && nvs_set_u8(h, "bl_wake", c.bl_wake_dim) == ESP_OK &&
              nvs_set_u8(h, "bl_read", c.bl_night_read) == ESP_OK && nvs_set_u16(h, "wake_sec", c.wake_sec) == ESP_OK &&
              nvs_set_u16(h, "read_sec", c.read_sec) == ESP_OK && nvs_set_u16(h, "far_cm", c.far_cm) == ESP_OK &&
              nvs_set_u16(h, "near_cm", c.near_cm) == ESP_OK && nvs_commit(h) == ESP_OK;
    nvs_close(h);
    if (ok) {
        s_cfg = c;
    } else {
        ESP_LOGW(TAG, "saving the night settings failed");
    }
}

/* Remember whether the panel is in the night blackout, for the next boot. */
static void last_night_save(bool black)
{
    if (s_last_saved == (int8_t)black) {
        return;
    }
    nvs_handle_t h;
    if (nvs_open(LAST_NS, NVS_READWRITE, &h) == ESP_OK) {
        if (nvs_set_u8(h, LAST_KEY, black ? 1 : 0) == ESP_OK && nvs_commit(h) == ESP_OK) {
            s_last_saved = (int8_t)black;
        }
        nvs_close(h);
    }
}

static void set_state(night_mode_state_t s, const char *why)
{
    if (s != s_state) {
        ESP_LOGI(TAG, "%s -> %s (%s)", night_mode_state_name(s_state), night_mode_state_name(s), why);
        s_state = s;
    }
}

static bool night_active(void)
{
    return s_boot || s_in_night;
}

static void wake_dim(const char *why)
{
    if (!night_active() || s_state == NIGHT_MODE_NIGHT_READ) {
        return; /* never downgrade an active night read */
    }
    set_state(NIGHT_MODE_DIM_CLOCK, why);
    s_until = now_ms() + (int64_t)s_cfg.wake_sec * 1000;
}

static void wake_read(const char *why)
{
    if (!night_active() || s_boot) {
        return;
    }
    set_state(NIGHT_MODE_NIGHT_READ, why);
    s_until = now_ms() + (int64_t)s_cfg.read_sec * 1000;
}

void night_mode_on_tap(void)
{
    if (!night_active()) {
        return;
    }
    switch (s_state) {
    case NIGHT_MODE_DARK:
        wake_dim("tap");
        break;
    case NIGHT_MODE_DIM_CLOCK:
        if (s_boot) {
            wake_dim("tap during dark boot"); /* no clock yet: keep the dim "--:--" */
        } else {
            wake_read("second tap");
        }
        break;
    case NIGHT_MODE_NIGHT_READ:
        wake_read("tap");
        break;
    default:
        break;
    }
}

void night_mode_on_presence(int distance_cm)
{
    if (distance_cm <= 0 || !night_active()) {
        return;
    }
    if (distance_cm <= s_cfg.near_cm) {
        wake_read("close presence");
    } else if (distance_cm <= s_cfg.far_cm) {
        wake_dim("presence");
    }
}

static void fill(night_mode_out_t *out, night_mode_state_t shown)
{
    out->state = shown;
    out->boot_dark = s_boot;
    out->overlay = shown == NIGHT_MODE_DARK || shown == NIGHT_MODE_DIM_CLOCK;
    out->dim_clock = shown == NIGHT_MODE_DIM_CLOCK;
    out->hold_slides = out->overlay;
    switch (shown) {
    case NIGHT_MODE_DARK:
        out->backlight = 0;
        break;
    case NIGHT_MODE_DIM_CLOCK:
        out->backlight = s_cfg.bl_wake_dim;
        break;
    case NIGHT_MODE_NIGHT_READ:
        out->backlight = s_cfg.bl_night_read;
        break;
    default:
        out->backlight = s_cfg.bl_day;
        break;
    }
}

void night_mode_tick(const struct tm *tm, bool time_ok, bool setup_needs_screen, night_mode_out_t *out)
{
    load();
    int64_t now = now_ms();

    if (s_boot && !time_ok && !setup_needs_screen) {
        /* No clock yet. Dark for the first BOOT_WAIT_MS; after that keep dark
         * only if the panel was in the night blackout when it last knew the time. */
        bool waiting = now < BOOT_WAIT_MS;
        if (waiting || s_last_night) {
            if (!waiting) {
                static bool logged;
                if (!logged) {
                    logged = true;
                    ESP_LOGI(TAG, "dark boot: no time after %d s, staying dark (night at last power-off)",
                             BOOT_WAIT_MS / 1000);
                }
            }
            if (s_state == NIGHT_MODE_DIM_CLOCK && now >= s_until) {
                set_state(NIGHT_MODE_DARK, "wake timeout");
            }
            fill(out, s_state == NIGHT_MODE_DIM_CLOCK ? NIGHT_MODE_DIM_CLOCK : NIGHT_MODE_DARK);
            out->boot_dark = true;
            return;
        }
    }
    if (s_boot) {
        s_boot = false;
        ESP_LOGI(TAG, "dark boot over: %s",
                 time_ok ? "time known" : setup_needs_screen ? "Wi-Fi setup needs the screen" : "no time, showing the screen");
        if (!(s_state == NIGHT_MODE_DIM_CLOCK && now < s_until)) {
            s_state = NIGHT_MODE_DAY;
            s_until = 0;
        }
    }

    int t = time_ok ? tm->tm_hour * 60 + tm->tm_min : -1;
    bool in_window = t >= 0 && (s_cfg.start_min > s_cfg.end_min ? (t >= s_cfg.start_min || t < s_cfg.end_min)
                                 : (t >= s_cfg.start_min && t < s_cfg.end_min));
    if (time_ok) {
        last_night_save(s_cfg.enabled && in_window);
    }
    bool night = s_cfg.enabled && in_window;
    if (night != s_in_night) {
        s_in_night = night;
        ESP_LOGI(TAG, "night blackout %s", night ? "on" : "off");
        /* A dim clock woken during the dark boot stays up for the rest of its time. */
        if (!(night && s_state == NIGHT_MODE_DIM_CLOCK && now < s_until)) {
            s_state = night ? NIGHT_MODE_DARK : NIGHT_MODE_DAY;
            s_until = 0;
        }
    }
    if (setup_needs_screen != s_setup_was) {
        s_setup_was = setup_needs_screen;
        if (night) {
            /* Back to dark when setup closes. */
            s_state = NIGHT_MODE_DARK;
            s_until = 0;
        }
    }

    if (!night) {
        s_state = NIGHT_MODE_DAY;
        fill(out, NIGHT_MODE_DAY);
        return;
    }
    if ((s_state == NIGHT_MODE_DIM_CLOCK || s_state == NIGHT_MODE_NIGHT_READ) && now >= s_until) {
        set_state(NIGHT_MODE_DARK, "timeout");
    }
    if (s_state == NIGHT_MODE_DAY) {
        s_state = NIGHT_MODE_DARK;
    }
    if (setup_needs_screen) {
        fill(out, NIGHT_MODE_DAY); /* Wi-Fi setup dialog: light the screen */
        out->hold_slides = false;
        return;
    }
    fill(out, s_state);
}

night_mode_state_t night_mode_state(void)
{
    return s_state;
}

const char *night_mode_state_name(night_mode_state_t s)
{
    switch (s) {
    case NIGHT_MODE_DARK:
        return "dark";
    case NIGHT_MODE_DIM_CLOCK:
        return "dim clock";
    case NIGHT_MODE_NIGHT_READ:
        return "night read";
    default:
        return "day";
    }
}
