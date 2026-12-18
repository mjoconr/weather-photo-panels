/* The embedded sample photos: the offline fallback photo source. */
#include <stdint.h>

#include "ui_photos.h"

#define EMB(sym)                                                          \
    extern const uint8_t emb_##sym##_s[] asm("_binary_" #sym "_start");   \
    extern const uint8_t emb_##sym##_e[] asm("_binary_" #sym "_end");
EMB(sunny_jpg)
EMB(rain_jpg)
EMB(storm_jpg)
EMB(night_jpg)
EMB(sunny_json)
EMB(rain_json)
EMB(storm_json)
EMB(night_json)

static bool embedded_get(const photo_req_t *req, photo_data_t *out)
{
    const int kind = req->kind; /* one sample per kind: the daypart is ignored */
    const uint8_t *js[PHOTO_COUNT] = {emb_sunny_jpg_s, emb_rain_jpg_s, emb_storm_jpg_s, emb_night_jpg_s};
    const uint8_t *je[PHOTO_COUNT] = {emb_sunny_jpg_e, emb_rain_jpg_e, emb_storm_jpg_e, emb_night_jpg_e};
    const uint8_t *cs[PHOTO_COUNT] = {emb_sunny_json_s, emb_rain_json_s, emb_storm_json_s, emb_night_json_s};
    if (kind < 0 || kind >= PHOTO_COUNT) {
        return false;
    }
    out->jpeg = js[kind];
    out->jpeg_len = (size_t)(je[kind] - js[kind]);
    out->json = (const char *)cs[kind];
    out->ctx = NULL;
    return true;
}

static const photo_source_t s_embedded = {.name = "embedded", .get = embedded_get, .release = NULL};

const photo_source_t *photo_embedded_source(void)
{
    return &s_embedded;
}

bool photo_is_embedded(const void *jpeg)
{
    const uint8_t *p = jpeg;
    return p != NULL && ((p >= emb_sunny_jpg_s && p < emb_sunny_jpg_e) || (p >= emb_rain_jpg_s && p < emb_rain_jpg_e) ||
                         (p >= emb_storm_jpg_s && p < emb_storm_jpg_e) || (p >= emb_night_jpg_s && p < emb_night_jpg_e));
}
