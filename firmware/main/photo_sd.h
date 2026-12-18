#pragma once
/* microSD photo source (photo_sd.c). Card layout: /bg/<sunny|rain|storm|night>/
 * <name>.jpg (baseline, PHOTO_W x PHOTO_H) plus an optional <name>.json caption sidecar. */
#include <stdbool.h>

#include "ui_photos.h"

/* Mount the card and, if it holds any photos, make it the photo source.
 * Returns false (and leaves the embedded samples) when there is no card or
 * no photos. Call once, before Wi-Fi starts. Never formats the card. */
bool photo_sd_start(void);

const photo_source_t *photo_sd_source(void);

/* True once the microSD is mounted, even if it holds no /bg photos. */
bool photo_sd_mounted(void);

/* The card's mount point ("/sdcard"). */
const char *photo_sd_root(void);

typedef enum {
    PHOTO_SD_FORMAT_OK = 0,  /* formatted as FAT32 and mounted */
    PHOTO_SD_FORMAT_NO_CARD, /* no card in the slot */
    PHOTO_SD_FORMAT_ERROR,   /* card found but the format or remount failed */
} photo_sd_format_result_t;

/* Erase the microSD card in SDMMC slot 0 and format it as FAT32 (MBR, one
 * partition), then mount it. Works when the card is mounted and when a card
 * is inserted but did not mount at boot (exFAT, unformatted). Only call it
 * after the user confirmed. Blocks for a few seconds: not from the UI task.
 * Never touches SDMMC slot 1 (the ESP32-C6 Wi-Fi). */
photo_sd_format_result_t photo_sd_format(void);

/* True while photo_sd_format() runs: /sdcard is not usable meanwhile. */
bool photo_sd_formatting(void);
