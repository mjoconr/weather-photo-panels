#pragma once
/* galah photo source (photo_galah.c): PHOTO_W x PHOTO_H photos (1024x600 on
 * the 7", 800x1280 on the 10.1") from a galah
 * server at GALAH_URL (wifi_secret.h), with the token from galah_pair.h. */
#include <stdbool.h>

#include "ui_photos.h"

bool photo_galah_configured(void);

/* Start the background fetch and make galah the first photo source.
 * Returns false when galah is not configured. Call after Wi-Fi setup starts. */
bool photo_galah_start(void);

/* Move on to the next photo now (a tap on the 10.1" frame); the UI hears of
 * it through photo_sources_changed() once that photo is cached. */
void photo_galah_next(void);

/* microSD cache status: *sd_ready = a card is mounted, *sd_count = galah
 * photos stored on it. Cheap (no card access), safe from the UI. */
void photo_galah_cache_stats(bool *sd_ready, int *sd_count);

/* microSD format (photo_sd_format()): pause blocks until the galah task is
 * not using the card and keeps it off the card; resume lets it continue.
 * formatted: the card was formatted and mounted again, so the SD cache count
 * and state start from zero and the photos in RAM are saved to it again. */
void photo_galah_sd_pause(void);
void photo_galah_sd_resume(bool formatted);
