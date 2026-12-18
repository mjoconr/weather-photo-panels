/* microSD photo source for the ESP32-P4 panels (see ui_photos.h).
 *
 * Card layout (FAT32): /bg/<kind>/<name>.jpg with an optional caption sidecar
 * /bg/<kind>/<name>.json ({"location": "...", "credit": "...", "licence": "..."}).
 * <kind> is sunny, rain, storm or night. JPEGs must be baseline, PHOTO_W x
 * PHOTO_H (1024x600 on the 7", 800x1280 on the 10.1").
 * Each kind's photos are shown in turn. A kind with no photos on the card
 * falls back to the embedded sample.
 *
 * The microSD sits on SDMMC slot 0 (IOMUX pins 39-44, 4-bit), powered from
 * the P4's on-chip LDO channel 4. Slot 1 of the same controller carries the
 * ESP32-C6 (esp_hosted), so a failed mount must only release slot 0. */
#include "photo_sd.h"
#include "photo_galah.h"

#include <ctype.h>
#include <dirent.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>

#include "driver/sdmmc_host.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_vfs_fat.h"
#include "sd_pwr_ctrl_by_on_chip_ldo.h"
#include "sdmmc_cmd.h"

static const char *TAG = "photo_sd";

#define MOUNT "/sdcard"
#define MAX_PER_KIND 64
#define NAME_MAX_LEN 64
#define JPEG_MAX (4 * 1024 * 1024)

static const char *KIND_DIR[PHOTO_COUNT] = {"sunny", "rain", "storm", "night"};

static char (*s_names[PHOTO_COUNT])[NAME_MAX_LEN];
static int s_count[PHOTO_COUNT];
static int s_next[PHOTO_COUNT];
static sdmmc_card_t *s_card;

typedef struct {
    uint8_t *jpeg;
    char *json;
} sd_ctx_t;

static bool ends_with_jpg(const char *n)
{
    size_t l = strlen(n);
    return (l > 4 && strcasecmp(n + l - 4, ".jpg") == 0) || (l > 5 && strcasecmp(n + l - 5, ".jpeg") == 0);
}

static int cmp_names(const void *a, const void *b)
{
    return strcmp((const char *)a, (const char *)b);
}

static void scan_kind(int kind)
{
    char path[48];
    snprintf(path, sizeof(path), MOUNT "/bg/%s", KIND_DIR[kind]);
    DIR *d = opendir(path);
    if (d == NULL) {
        return;
    }
    s_names[kind] = heap_caps_calloc(MAX_PER_KIND, NAME_MAX_LEN, MALLOC_CAP_SPIRAM);
    if (s_names[kind] == NULL) {
        closedir(d);
        return;
    }
    struct dirent *e;
    while ((e = readdir(d)) != NULL && s_count[kind] < MAX_PER_KIND) {
        if (e->d_name[0] == '.' || !ends_with_jpg(e->d_name) || strlen(e->d_name) >= NAME_MAX_LEN) {
            continue; /* skips macOS "._" files too */
        }
        snprintf(s_names[kind][s_count[kind]++], NAME_MAX_LEN, "%s", e->d_name);
    }
    closedir(d);
    qsort(s_names[kind], s_count[kind], NAME_MAX_LEN, cmp_names);
}

static void *read_file(const char *path, size_t max, size_t *len, bool text)
{
    FILE *f = fopen(path, "rb");
    if (f == NULL) {
        return NULL;
    }
    fseek(f, 0, SEEK_END);
    long n = ftell(f);
    fseek(f, 0, SEEK_SET);
    if (n <= 0 || (size_t)n > max) {
        fclose(f);
        return NULL;
    }
    uint8_t *buf = heap_caps_malloc((size_t)n + (text ? 1 : 0), MALLOC_CAP_SPIRAM);
    if (buf != NULL && fread(buf, 1, (size_t)n, f) != (size_t)n) {
        free(buf);
        buf = NULL;
    }
    fclose(f);
    if (buf != NULL && text) {
        buf[n] = 0;
    }
    *len = (size_t)n;
    return buf;
}

static bool sd_get(const photo_req_t *req, photo_data_t *out)
{
    const int kind = req->kind; /* the daypart is not used yet */
    if (kind < 0 || kind >= PHOTO_COUNT || s_count[kind] == 0) {
        return false;
    }
    const char *name = s_names[kind][s_next[kind]];
    s_next[kind] = (s_next[kind] + 1) % s_count[kind];
    char path[24 + NAME_MAX_LEN];
    snprintf(path, sizeof(path), MOUNT "/bg/%s/%s", KIND_DIR[kind], name);
    size_t len = 0;
    uint8_t *jpeg = read_file(path, JPEG_MAX, &len, false);
    if (jpeg == NULL) {
        ESP_LOGW(TAG, "cannot read %s", path);
        return false;
    }
    char *dot = strrchr(path, '.');
    snprintf(dot, sizeof(path) - (size_t)(dot - path), ".json");
    size_t jlen = 0;
    char *json = read_file(path, PHOTO_JSON_MAX - 1, &jlen, true);
    sd_ctx_t *ctx = calloc(1, sizeof(*ctx));
    if (ctx == NULL) {
        free(jpeg);
        free(json);
        return false;
    }
    ctx->jpeg = jpeg;
    ctx->json = json;
    out->jpeg = jpeg;
    out->jpeg_len = len;
    out->json = json;
    out->ctx = ctx;
    ESP_LOGI(TAG, "%s/%s (%u bytes)", KIND_DIR[kind], name, (unsigned)len);
    return true;
}

static void sd_release(photo_data_t *d)
{
    sd_ctx_t *ctx = d->ctx;
    if (ctx != NULL) {
        free(ctx->jpeg);
        free(ctx->json);
        free(ctx);
    }
    d->ctx = NULL;
}

static const photo_source_t s_sd = {.name = "microSD", .get = sd_get, .release = sd_release};

const photo_source_t *photo_sd_source(void)
{
    return &s_sd;
}

bool photo_sd_start(void)
{
    sdmmc_host_t host = SDMMC_HOST_DEFAULT();
    host.slot = SDMMC_HOST_SLOT_0;
    host.max_freq_khz = SDMMC_FREQ_HIGHSPEED;
    /* On failure release only slot 0: slot 1 is the ESP32-C6. */
    host.flags |= SDMMC_HOST_FLAG_DEINIT_ARG;
    host.deinit_p = sdmmc_host_deinit_slot;

    sd_pwr_ctrl_ldo_config_t ldo = {.ldo_chan_id = 4};
    sd_pwr_ctrl_handle_t pwr = NULL;
    if (sd_pwr_ctrl_new_on_chip_ldo(&ldo, &pwr) != ESP_OK) {
        ESP_LOGW(TAG, "SD power (LDO 4) failed");
        return false;
    }
    host.pwr_ctrl_handle = pwr;

    sdmmc_slot_config_t slot = SDMMC_SLOT_CONFIG_DEFAULT();
    slot.width = 4;
    slot.flags |= SDMMC_SLOT_FLAG_INTERNAL_PULLUP;
    const esp_vfs_fat_sdmmc_mount_config_t mount = {
        .format_if_mount_failed = false, /* never touch the card's contents */
        .max_files = 6, /* /bg photos plus the galah cache (photo_galah.c) */
        .allocation_unit_size = 16 * 1024,
    };
    esp_err_t err = esp_vfs_fat_sdmmc_mount(MOUNT, &host, &slot, &mount, &s_card);
    if (err != ESP_OK) {
        s_card = NULL;
        ESP_LOGI(TAG, "no microSD (%s)", esp_err_to_name(err));
        sd_pwr_ctrl_del_on_chip_ldo(pwr);
        return false;
    }
    int total = 0;
    for (int k = 0; k < PHOTO_COUNT; ++k) {
        scan_kind(k);
        total += s_count[k];
    }
    ESP_LOGI(TAG, "microSD %s: %d photos (sunny %d, rain %d, storm %d, night %d)", s_card->cid.name, total,
             s_count[PHOTO_SUNNY], s_count[PHOTO_RAIN], s_count[PHOTO_STORM], s_count[PHOTO_NIGHT]);
    if (total == 0) {
        return false;
    }
    /* Behind galah when galah is configured; otherwise the photo source. */
    photo_set_fallback(&s_sd);
    if (!photo_galah_configured()) {
        photo_set_source(&s_sd);
    }
    return true;
}

bool photo_sd_mounted(void)
{
    return s_card != NULL;
}

const char *photo_sd_root(void)
{
    return MOUNT;
}
