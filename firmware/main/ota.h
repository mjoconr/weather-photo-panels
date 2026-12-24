#pragma once

#include <stdbool.h>
#include <stddef.h>

/* Over-the-air updates from galah (see ota.c and firmware/README.md).
 *
 * ota_start() runs the health check of a freshly updated app and starts the
 * update check. Settings come from the gitignored wifi_secret.h (GALAH_URL,
 * optional GALAH_OTA_CHANNEL) and the token from galah_pair.h; without
 * GALAH_URL the update check is off, but a pending app is still verified. */
void ota_start(void);

/* Called from the UI task on every tick: proves the UI is alive for the
 * health check and draws the small "Updating..." note on the top layer.
 * Call with the LVGL lock held (the UI tick already holds it). */
void ota_ui_poll(void);

/* The running firmware version (esp_app_desc_t.version). */
const char *ota_version(void);

/* Wake the update task now so it checks galah for newer firmware on the
 * configured channel straight away (installs only a newer version, as the
 * periodic check does). False when the update check is off. */
bool ota_check_now(void);

/* True only when galah's manifest last served this panel names the test
 * channel. Starts false and stays false on stable (or before the first
 * successful manifest), so runtime-only features can fail closed. */
bool ota_channel_is_test(void);
