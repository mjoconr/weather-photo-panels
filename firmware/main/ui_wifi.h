#pragma once

#include <stdbool.h>

/* On-screen Wi-Fi setup: the long-press gesture, the "Wi-Fi setup?" dialog
 * and the setup view with the hotspot name, password and QR code. Call
 * everything from the UI task. */

/* Feed raw touch points. Returns true while the gesture or the setup view
 * owns the touch, so the console should ignore it (no swipe, no click). */
bool ui_wifi_pointer(int x, int y, bool down);

/* Build, refresh or remove the setup view from wifi_setup_status(). */
void ui_wifi_tick(void);

/* True while the "Wi-Fi setup?" dialog (or one of its confirmations) is open. */
bool ui_wifi_dialog_open(void);
