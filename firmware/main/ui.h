#pragma once

#include <stdbool.h>

/* Build the console on the active screen. Call only from the UI task. */
void ui_init(void);

/* Apply a new snapshot, advance the rotation, and refresh the clock. */
void ui_tick(void);

/* Raw panel coordinates from the touch controller. Call only from the UI task. */
void ui_pointer(int x, int y, bool down);
