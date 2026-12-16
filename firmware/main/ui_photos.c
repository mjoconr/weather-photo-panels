/* Photo decode: turns the JPEG bytes of the active photo source into an
 * RGB565 picture with the ESP32-P4 hardware JPEG engine (see ui_photos.h). */
#include <stdio.h>
#include <string.h>

#include "driver/jpeg_decode.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "ui_photos.h"

/* The engine writes RGB565 in one of two element orders; LVGL wants the
 * one where red is in the top bits. Verified on the board (see the boot log). */
#ifndef PHOTO_RGB_ORDER
#define PHOTO_RGB_ORDER JPEG_DEC_RGB_ELEMENT_ORDER_BGR
#endif

static const char *TAG = "photos";
static jpeg_decoder_handle_t s_dec;
static const photo_source_t *s_src; /* NULL = embedded samples */
static const photo_source_t *s_fallback; /* tried when s_src has no photo (galah -> microSD) */

static uint32_t s_generation;

uint32_t photo_sources_generation(void)
{
    return s_generation;
}

void photo_sources_changed(void)
{
    s_generation++;
}

void photo_set_source(const photo_source_t *src)
{
    if (src != s_src) {
        s_src = src;
        s_generation++;
    }
}

void photo_set_fallback(const photo_source_t *src)
{
    if (src != s_fallback) {
        s_fallback = src;
        s_generation++;
    }
}

static bool decode(const photo_data_t *d, int kind, photo_slot_t *slot)
{
    if (!s_dec) {
        jpeg_decode_engine_cfg_t cfg = {.timeout_ms = 500};
        esp_err_t err = jpeg_new_decoder_engine(&cfg, &s_dec);
        if (err != ESP_OK) {
            ESP_LOGE(TAG, "jpeg engine: %s", esp_err_to_name(err));
            return false;
        }
    }
    jpeg_decode_picture_info_t info = {0};
    esp_err_t err = jpeg_decoder_get_info(d->jpeg, (uint32_t)d->jpeg_len, &info);
    if (err != ESP_OK || info.width != PHOTO_W || info.height != PHOTO_H) {
        ESP_LOGE(TAG, "photo %d: bad header (%s, %ux%u)", kind, esp_err_to_name(err), (unsigned)info.width,
                 (unsigned)info.height);
        return false;
    }
    /* The engine reads its input by DMA: the bitstream must sit in an aligned buffer. */
    jpeg_decode_memory_alloc_cfg_t mc = {.buffer_direction = JPEG_DEC_ALLOC_INPUT_BUFFER};
    size_t in_sz = 0;
    uint8_t *in = jpeg_alloc_decoder_mem(d->jpeg_len, &mc, &in_sz);
    if (!in) {
        ESP_LOGE(TAG, "no memory for the bitstream (%u bytes)", (unsigned)d->jpeg_len);
        return false;
    }
    memcpy(in, d->jpeg, d->jpeg_len);
    if (!slot->buf) {
        mc.buffer_direction = JPEG_DEC_ALLOC_OUTPUT_BUFFER;
        slot->buf = jpeg_alloc_decoder_mem(PHOTO_W * PHOTO_H * 2, &mc, &slot->buf_size);
        if (!slot->buf) {
            ESP_LOGE(TAG, "no memory for the picture (%u bytes)", PHOTO_W * PHOTO_H * 2);
            heap_caps_free(in);
            return false;
        }
    }
    jpeg_decode_cfg_t dc = {
        .output_format = JPEG_DECODE_OUT_FORMAT_RGB565,
        .rgb_order = PHOTO_RGB_ORDER,
        .conv_std = JPEG_YUV_RGB_CONV_STD_BT601,
    };
    uint32_t out = 0;
    int64_t t0 = esp_timer_get_time();
    err = jpeg_decoder_process(s_dec, &dc, in, (uint32_t)d->jpeg_len, slot->buf, (uint32_t)slot->buf_size, &out);
    int64_t us = esp_timer_get_time() - t0;
    heap_caps_free(in);
    if (err != ESP_OK) {
        ESP_LOGE(TAG, "photo %d: decode failed: %s", kind, esp_err_to_name(err));
        return false;
    }
    memset(&slot->dsc, 0, sizeof(slot->dsc));
    slot->dsc.header.magic = LV_IMAGE_HEADER_MAGIC;
    slot->dsc.header.cf = LV_COLOR_FORMAT_RGB565;
    slot->dsc.header.w = PHOTO_W;
    slot->dsc.header.h = PHOTO_H;
    slot->dsc.header.stride = PHOTO_W * 2;
    slot->dsc.data_size = PHOTO_W * PHOTO_H * 2;
    slot->dsc.data = slot->buf;
    snprintf(slot->json, sizeof(slot->json), "%s", d->json ? d->json : "");
    const uint16_t *px = (const uint16_t *)slot->buf;
    ESP_LOGI(TAG, "photo %d: %ux%u decoded in %lld ms, %u bytes, px(10,10)=0x%04x px(512,300)=0x%04x", kind,
             (unsigned)info.width, (unsigned)info.height, (long long)(us / 1000), (unsigned)out,
             px[10 * PHOTO_W + 10], px[300 * PHOTO_W + 512]);
    return true;
}

static bool load_from(const photo_source_t *src, const photo_req_t *req, photo_slot_t *slot)
{
    photo_data_t d = {0};
    if (!src->get(req, &d) || !d.jpeg || d.jpeg_len == 0) {
        return false;
    }
    bool ok = decode(&d, req->kind, slot);
    if (src->release) {
        src->release(&d);
    }
    return ok;
}

bool photo_load(const photo_req_t *req, photo_slot_t *slot)
{
    if (req == NULL || req->kind < 0 || req->kind >= PHOTO_COUNT) {
        return false;
    }
    const photo_source_t *emb = photo_embedded_source();
    if (s_src && s_src != emb && load_from(s_src, req, slot)) {
        return true;
    }
    if (s_fallback && s_fallback != emb && s_fallback != s_src && load_from(s_fallback, req, slot)) {
        return true;
    }
    return load_from(emb, req, slot);
}

photo_daypart_t photo_daypart(int now_min, int rise_min, int set_min)
{
    if (rise_min < 0) {
        rise_min = 6 * 60;
    }
    if (set_min < 0 || set_min <= rise_min) {
        set_min = 20 * 60;
    }
    const int noon = (rise_min + set_min) / 2;
    if (now_min < rise_min - 45 || now_min >= set_min + 45) {
        return PHOTO_NIGHTTIME;
    }
    if (now_min < rise_min + 30) {
        return PHOTO_DAWN;
    }
    if (now_min < noon - 120) {
        return PHOTO_MORNING;
    }
    if (now_min < set_min - 75) {
        return PHOTO_MIDDAY;
    }
    if (now_min < set_min - 15) {
        return PHOTO_GOLDEN;
    }
    return PHOTO_DUSK;
}

const char *photo_daypart_name(photo_daypart_t d)
{
    static const char *N[PHOTO_DAYPART_COUNT] = {"dawn", "morning", "midday", "golden", "dusk", "night"};
    return (unsigned)d < PHOTO_DAYPART_COUNT ? N[d] : "?";
}

