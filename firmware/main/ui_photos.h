#pragma once
/* Photo backgrounds for the 7" panel.
 *
 * The UI asks for a photo by kind (sunny, rain, storm, night) and gets an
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
 * The JPEG is decoded by the ESP32-P4 hardware engine; it must be baseline,
 * 1024x600 (the source resizes or the server serves that size). */
#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#include "lvgl.h"

#define PHOTO_W 1024
#define PHOTO_H 600
#define PHOTO_JSON_MAX 256

/* Photo kinds the UI asks for. A galah source may ignore the kind and hand
 * out its next photo. */
enum { PHOTO_SUNNY, PHOTO_RAIN, PHOTO_STORM, PHOTO_NIGHT, PHOTO_COUNT };

/* What a source returns. The pointers must stay valid until release(). */
typedef struct {
    const uint8_t *jpeg;
    size_t jpeg_len;
    const char *json; /* caption sidecar, NUL-terminated; may be NULL */
    void *ctx;        /* the source's own bookkeeping */
} photo_data_t;

typedef struct {
    const char *name;
    /* Fetch a photo for kind. Return false when there is none (the embedded
     * samples are then used). Called from the UI task: keep it quick, or
     * return a photo that was fetched earlier in the background. */
    bool (*get)(int kind, photo_data_t *out);
    void (*release)(photo_data_t *data); /* may be NULL */
} photo_source_t;

typedef struct {
    void *buf; /* decoder-aligned PSRAM buffer, allocated on first use */
    size_t buf_size;
    lv_image_dsc_t dsc;        /* valid after a successful photo_load() */
    char json[PHOTO_JSON_MAX]; /* caption sidecar of the loaded photo */
} photo_slot_t;

/* Use src for photos from now on; NULL goes back to the embedded samples. */
void photo_set_source(const photo_source_t *src);

/* The embedded samples (assets/photos). */
const photo_source_t *photo_embedded_source(void);

/* Get a photo from the active source (falling back to the embedded samples),
 * decode it into slot. Returns false (and logs) on failure. */
bool photo_load(int kind, photo_slot_t *slot);

