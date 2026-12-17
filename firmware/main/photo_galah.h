#pragma once
/* galah photo source (photo_galah.c): landscape 1024x600 photos from a galah
 * server at GALAH_URL (wifi_secret.h), with the token from galah_pair.h. */
#include <stdbool.h>

#include "ui_photos.h"

bool photo_galah_configured(void);

/* Start the background fetch and make galah the first photo source.
 * Returns false when galah is not configured. Call after Wi-Fi setup starts. */
bool photo_galah_start(void);
