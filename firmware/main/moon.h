#pragma once

#include <stdbool.h>
#include <stdint.h>
#include <time.h>

#include "lvgl.h"

/* Moon phase, shared by the 4.3" console (ui.c) and the 7" Today page (ui_7in.c).
 * The phase is the fraction of the synodic month since the new moon of
 * 2000-01-06: 0 = new, 0.25 = first quarter, 0.5 = full, 0.75 = last quarter.
 * Returns a value in [0, 1), or -1 when the clock is not set (now < 2023-11-15). */
double moon_phase_at(time_t now);

/* "New", "Waxing crescent", ... "Waning crescent" (eight names). */
const char *moon_phase_name(float phase);

/* Lit fraction of the disc, 0..100 %. */
int moon_illumination(float phase);

/* Paint the moon's disc, px by px, into an ARGB8888 buffer (stride px * 4):
 * lit part 0xf4f0dc, dark part 0x3a4656, outside the disc transparent (or bg,
 * opaque, when bg_opaque). Pixels just inside the rim are partly transparent
 * for a smooth edge. Southern sky: a waxing moon is bright on the left. */
void moon_paint(uint8_t *argb, int px, float phase, bool bg_opaque, uint32_t bg);

/* The same picture as RGB565 (no transparency: outside the disc is bg). */
void moon_paint_rgb565(uint16_t *out, int px, float phase, uint16_t bg);
