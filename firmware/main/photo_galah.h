#pragma once
/* galah photo source (photo_galah.c): landscape 1024x600 photos from a galah
 * server, using GALAH_URL and GALAH_FRAME_TOKEN from wifi_secret.h. */
#include <stdbool.h>

#include "ui_photos.h"

bool photo_galah_configured(void);

/* Start the background fetch and make galah the first photo source.
 * Returns false when galah is not configured. Call after Wi-Fi setup starts. */
bool photo_galah_start(void);
