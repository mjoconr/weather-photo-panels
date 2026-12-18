#pragma once
/* Photo backgrounds for the ESP32-P4 panels (7" weather console, 10.1" frame).
 *
 * The UI asks for a photo by kind (sunny, rain, storm, night) and time of day
 * (photo_req_t), and gets an
 * RGB565 picture in PSRAM plus the caption sidecar (JSON: location, credit,
 * licence). Where the JPEG bytes come from is a photo_source_t:
 *
 *   - the embedded samples (photo_embedded.c): the offline fallback, always there;
 *   - galah (HTTP, frame token, like preview's /7in?bg=galah): location is the
 *     chat name and credit is the sender; needs Wi-Fi over esp_hosted;
 *   - microSD (/bg/<scene>/photo.jpg + photo.json).
 *
 * galah (or microSD) will replace the embedded samples by calling
 * photo_set_source(); the UI does not change. No network code lives here.
 * The JPEG is decoded by the ESP32-P4 hardware engine; it must be baseline and
 * exactly PHOTO_W x PHOTO_H: 1024x600 on the 7", 800x1280 on the 10.1" (the
 * source resizes or the server serves that size). */
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#include "lvgl.h"

/* Panel size, set per board by main/CMakeLists.txt (default: the 7"). */
#ifndef PANEL_W
#define PANEL_W 1024
#define PANEL_H 600
#endif
#define PHOTO_W PANEL_W
#define PHOTO_H PANEL_H
#ifdef WEATHER_BOARD_JC8012P4A1
#define PHOTO_JSON_MAX 448 /* the frame's sidecar also carries caption and sender */
#else
#define PHOTO_JSON_MAX 256
#endif

/* Photo kinds the UI asks for (microSD folders and embedded samples). */
enum { PHOTO_SUNNY, PHOTO_RAIN, PHOTO_STORM, PHOTO_NIGHT, PHOTO_COUNT };

/* Weather condition for sources that tag photos by condition (galah). 0 when
 * the UI does not say; a source then derives one from the kind. */
enum {
    PHOTO_WX_UNSET = 0,
    PHOTO_WX_CLEAR,
    PHOTO_WX_PARTLY,
    PHOTO_WX_OVERCAST,
    PHOTO_WX_RAIN,
    PHOTO_WX_STORM,
    PHOTO_WX_FOG,
    PHOTO_WX_WIND,
};

/* Time of day, from the station's sunrise and sunset (photo_daypart()).
 * Sources may use it to pick a photo tagged for that light; none does yet,
 * and a source without a match should fall back to any photo of the kind. */
typedef enum {
    PHOTO_DAWN,    /* 45 min before sunrise to 30 min after */
    PHOTO_MORNING, /* until 2 h before solar noon */
    PHOTO_MIDDAY,  /* solar noon -2 h until golden hour */
    PHOTO_GOLDEN,  /* 75 to 15 min before sunset */
    PHOTO_DUSK,    /* 15 min before sunset to 45 min after */
    PHOTO_NIGHTTIME,
    PHOTO_DAYPART_COUNT
} photo_daypart_t;

/* What the UI asks a source for. */
typedef struct {
    int kind;                /* PHOTO_SUNNY ... */
    photo_daypart_t daypart; /* light at the panel right now */
    int cond;                /* PHOTO_WX_* condition now, or PHOTO_WX_UNSET */
} photo_req_t;

/* Daypart for minutes since local midnight; rise/set in the same units
 * (pass -1 when unknown: 06:00 and 20:00 are assumed). */
photo_daypart_t photo_daypart(int now_min, int rise_min, int set_min);
const char *photo_daypart_name(photo_daypart_t d);

/* What a source returns. The pointers must stay valid until release(). */
typedef struct {
    const uint8_t *jpeg;
    size_t jpeg_len;
    const char *json; /* caption sidecar, NUL-terminated; may be NULL */
    void *ctx;        /* the source's own bookkeeping */
} photo_data_t;

typedef struct {
    const char *name;
    /* Fetch a photo for req (kind, daypart). Return false when there is none (the embedded
     * samples are then used). Called from the UI task: keep it quick, or
     * return a photo that was fetched earlier in the background. */
    bool (*get)(const photo_req_t *req, photo_data_t *out);
    void (*release)(photo_data_t *data); /* may be NULL */
} photo_source_t;

typedef struct {
    void *buf; /* decoder-aligned PSRAM buffer, allocated on first use */
    size_t buf_size;
    const void *src;           /* JPEG bytes the picture was decoded from */
    lv_image_dsc_t dsc;        /* valid after a successful photo_load() */
    char json[PHOTO_JSON_MAX]; /* caption sidecar of the loaded photo */
} photo_slot_t;

/* Use src for photos from now on; NULL goes back to the embedded samples. */
void photo_set_source(const photo_source_t *src);

/* Tried when the active source has no photo, before the embedded samples
 * (galah first, microSD as fallback). NULL = none. */
void photo_set_fallback(const photo_source_t *src);

/* Counts changes of the photo sources: a new source or fallback, or a source
 * that had no photo and now has one (photo_sources_changed()). The UI reloads
 * the background when it changes, so e.g. the first cached galah photo
 * replaces the embedded sample without waiting for the weather kind to change.
 * It also changes whenever galah caches another photo, so the UI can retry a
 * galah photo that failed to decode or was not there yet. */
uint32_t photo_sources_generation(void);

/* Called by a source when it gets its first photo. */
void photo_sources_changed(void);

/* The embedded samples (assets/photos). */
const photo_source_t *photo_embedded_source(void);

/* True if jpeg (photo_slot_t.src) is one of the embedded sample photos. */
bool photo_is_embedded(const void *jpeg);

/* Get a photo for req from the active source (falling back to the embedded samples),
 * decode it into slot. Returns false (and logs) on failure. */
bool photo_load(const photo_req_t *req, photo_slot_t *slot);

/* As photo_load(); *fallback is set false when the preferred source (galah)
 * supplied the photo, true when a fallback (microSD or embedded) did. */
bool photo_load_ex(const photo_req_t *req, photo_slot_t *slot, bool *fallback);

