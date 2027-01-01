/* Shared night blackout controller for the ESP32-P4 panels (7" jc1060p470 and
 * 10.1" jc8012p4a1). It decides only; each UI draws the result.
 *
 *  - Dark boot: from power-up the screen stays black with the backlight off
 *    until the clock is known (NTP), Wi-Fi setup needs the screen, or 30 s
 *    pass. After 30 s without a clock it stays dark only if the panel was in
 *    the night blackout when it last knew the time (kept in NVS).
 *  - Night: inside the configured window (default 21:00-06:00) the screen is
 *    black with the backlight off (NIGHT_MODE_DARK).
 *  - Stage 1, dim clock (NIGHT_MODE_DIM_CLOCK): a tap on the dark screen, or a
 *    presence further away than near_cm but within far_cm, shows a dim clock
 *    at bl_wake_dim for wake_sec.
 *  - Stage 2, night read (NIGHT_MODE_NIGHT_READ): a second tap while the dim
 *    clock is up, or a presence within near_cm, shows the full weather/photo
 *    screen at bl_night_read for read_sec.
 *  - While Wi-Fi setup needs the screen it is shown at day brightness.
 *
 * Settings live in NVS (namespace "night"); unset keys use the defaults.
 * night_mode_on_presence() is fed by the LD2410B radar over UART1 on the 7". */
#pragma once

#include <stdbool.h>
#include <stdint.h>
#include <time.h>

typedef enum {
    NIGHT_MODE_DAY = 0,    /* normal screen at bl_day */
    NIGHT_MODE_DARK,       /* black overlay, backlight 0 % */
    NIGHT_MODE_DIM_CLOCK,  /* black overlay with a dim clock, backlight bl_wake_dim */
    NIGHT_MODE_NIGHT_READ, /* full UI visible, backlight bl_night_read */
} night_mode_state_t;

typedef struct {
    bool enabled;          /* night blackout on, default true */
    uint16_t start_min;    /* minutes after midnight, default 21:00 */
    uint16_t end_min;      /* default 06:00 */
    uint8_t bl_day;        /* day backlight %, default 100 */
    uint8_t bl_wake_dim;   /* dim clock backlight %, default 30 */
    uint8_t bl_night_read; /* night-read backlight %, default 45 */
    uint16_t wake_sec;     /* dim clock duration, default 30 */
    uint16_t read_sec;     /* night-read duration, default 45 */
    uint16_t far_cm;       /* presence within this wakes the dim clock, default 250 */
    uint16_t near_cm;      /* presence within this shows night read, default 100 */
} night_mode_config_t;

typedef struct {
    night_mode_state_t state;
    int backlight;    /* % to set */
    bool overlay;     /* black overlay visible (DARK, DIM_CLOCK) */
    bool dim_clock;   /* dim clock visible (DIM_CLOCK) */
    bool hold_slides; /* pause photo/page rotation (DARK, DIM_CLOCK) */
    bool boot_dark;   /* still in the dark boot (clock text unknown: "--:--") */
} night_mode_out_t;

void night_mode_get_config(night_mode_config_t *out);
/* Saves the settings (values are clamped to sensible ranges). */
void night_mode_set_config(const night_mode_config_t *cfg);

/* Call once per UI tick, before night_mode_tick(). */
void night_mode_tick(const struct tm *tm, bool time_ok, bool setup_needs_screen, night_mode_out_t *out);

/* A tap on the screen. */
void night_mode_on_tap(void);

/* Presence sensor hook: distance to the nearest person in cm (<= 0: none). */
void night_mode_on_presence(int distance_cm);

night_mode_state_t night_mode_state(void);
const char *night_mode_state_name(night_mode_state_t s);
