#pragma once
/* microSD photo source (photo_sd.c). Card layout: /bg/<sunny|rain|storm|night>/
 * <name>.jpg (baseline, PHOTO_W x PHOTO_H) plus an optional <name>.json caption sidecar. */
#include <stdbool.h>

#include "ui_photos.h"

/* Mount the card and, if it holds any photos, make it the photo source.
 * Returns false (and leaves the embedded samples) when there is no card or
 * no photos. Call once, before Wi-Fi starts. */
bool photo_sd_start(void);

const photo_source_t *photo_sd_source(void);

/* True once the microSD is mounted, even if it holds no /bg photos. */
bool photo_sd_mounted(void);

/* The card's mount point ("/sdcard"). */
const char *photo_sd_root(void);
