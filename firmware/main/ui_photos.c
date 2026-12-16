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

void photo_set_source(const photo_source_t *src)
{
    s_src = src;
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

static bool load_from(const photo_source_t *src, int kind, photo_slot_t *slot)
{
    photo_data_t d = {0};
    if (!src->get(kind, &d) || !d.jpeg || d.jpeg_len == 0) {
        return false;
    }
    bool ok = decode(&d, kind, slot);
    if (src->release) {
        src->release(&d);
    }
    return ok;
}

bool photo_load(int kind, photo_slot_t *slot)
{
    if (kind < 0 || kind >= PHOTO_COUNT) {
        return false;
    }
    const photo_source_t *emb = photo_embedded_source();
    if (s_src && s_src != emb && load_from(s_src, kind, slot)) {
        return true;
    }
    return load_from(emb, kind, slot);
}

