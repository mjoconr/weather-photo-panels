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

#include "diskio_impl.h"
#include "diskio_sdmmc.h"
#include "driver/sdmmc_host.h"
#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_vfs_fat.h"
#include "ff.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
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
static SemaphoreHandle_t s_io_lock; /* sd_get()/sd_release() vs photo_sd_format() */
static volatile bool s_formatting;
static bool s_started;
static uint8_t s_pdrv = FF_DRV_NOT_USED; /* FatFs drive of the mounted card */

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

static bool sd_get_locked(const photo_req_t *req, photo_data_t *out);

static bool sd_get(const photo_req_t *req, photo_data_t *out)
{
    if (s_io_lock == NULL) {
        return sd_get_locked(req, out);
    }
    if (xSemaphoreTake(s_io_lock, pdMS_TO_TICKS(3000)) != pdTRUE) {
        return false; /* a format is running */
    }
    bool ok = !s_formatting && s_card != NULL && sd_get_locked(req, out);
    xSemaphoreGive(s_io_lock);
    return ok;
}

static bool sd_get_locked(const photo_req_t *req, photo_data_t *out)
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

static sd_pwr_ctrl_handle_t s_pwr; /* LDO 4, kept for a later format */

/* SDMMC slot 0 only. On failure release only slot 0: slot 1 is the ESP32-C6. */
static void slot0_config(sdmmc_host_t *host, sdmmc_slot_config_t *slot)
{
    *host = (sdmmc_host_t)SDMMC_HOST_DEFAULT();
    host->slot = SDMMC_HOST_SLOT_0;
    host->max_freq_khz = SDMMC_FREQ_HIGHSPEED;
    host->flags |= SDMMC_HOST_FLAG_DEINIT_ARG;
    host->deinit_p = sdmmc_host_deinit_slot;
    host->pwr_ctrl_handle = s_pwr;
    *slot = (sdmmc_slot_config_t)SDMMC_SLOT_CONFIG_DEFAULT();
    slot->width = 4;
    slot->flags |= SDMMC_SLOT_FLAG_INTERNAL_PULLUP;
}

static const esp_vfs_fat_sdmmc_mount_config_t s_mount = {
    .format_if_mount_failed = false, /* never touch the card's contents */
    .max_files = 6, /* /bg photos plus the galah cache (photo_galah.c) */
    .allocation_unit_size = 16 * 1024,
};

static int scan_all(void)
{
    int total = 0;
    for (int k = 0; k < PHOTO_COUNT; ++k) {
        free(s_names[k]);
        s_names[k] = NULL;
        s_count[k] = 0;
        s_next[k] = 0;
        scan_kind(k);
        total += s_count[k];
    }
    return total;
}

static void remember_pdrv(void)
{
    s_pdrv = s_card != NULL ? ff_diskio_get_pdrv_card(s_card) : FF_DRV_NOT_USED;
}

bool photo_sd_start(void)
{
    s_io_lock = xSemaphoreCreateMutex();
    s_started = true;
    sdmmc_host_t host;
    sdmmc_slot_config_t slot;
    sd_pwr_ctrl_ldo_config_t ldo = {.ldo_chan_id = 4};
    if (sd_pwr_ctrl_new_on_chip_ldo(&ldo, &s_pwr) != ESP_OK) {
        s_pwr = NULL;
        ESP_LOGW(TAG, "SD power (LDO 4) failed");
        return false;
    }
    slot0_config(&host, &slot);
    esp_err_t err = esp_vfs_fat_sdmmc_mount(MOUNT, &host, &slot, &s_mount, &s_card);
    if (err != ESP_OK) {
        s_card = NULL;
        /* The card power stays on: a card inserted later can be formatted
         * from the Wi-Fi setup dialog (photo_sd_format()). */
        ESP_LOGI(TAG, "no microSD (%s)", esp_err_to_name(err));
        return false;
    }
    remember_pdrv();
    int total = scan_all();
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
    return s_card != NULL && !s_formatting;
}

bool photo_sd_formatting(void)
{
    return s_formatting;
}

const char *photo_sd_root(void)
{
    return MOUNT;
}

/* ---- manual format (Wi-Fi setup dialog) ---------------------------------- */

typedef struct {
    uint8_t pdrv;
    bool registered;
    sdmmc_card_t *card;
} raw_t;

/* A card that did not mount: bring up slot 0 and the card without a
 * filesystem, and give it a FatFs drive so it can be formatted. */
static esp_err_t raw_open(raw_t *r, bool *no_card)
{
    sdmmc_host_t host;
    sdmmc_slot_config_t slot;
    slot0_config(&host, &slot);
    *no_card = false;
    r->card = calloc(1, sizeof(sdmmc_card_t));
    if (r->card == NULL) {
        return ESP_ERR_NO_MEM;
    }
    esp_err_t err = host.init();
    if (err != ESP_OK) {
        free(r->card);
        r->card = NULL;
        return err;
    }
    err = sdmmc_host_init_slot(SDMMC_HOST_SLOT_0, &slot);
    if (err == ESP_OK) {
        err = sdmmc_card_init(&host, r->card);
    }
    if (err != ESP_OK) {
        ESP_LOGI(TAG, "format: no card in slot 0 (%s)", esp_err_to_name(err));
        sdmmc_host_deinit_slot(SDMMC_HOST_SLOT_0);
        free(r->card);
        r->card = NULL;
        *no_card = true;
        return err;
    }
    BYTE pdrv = FF_DRV_NOT_USED;
    if (ff_diskio_get_drive(&pdrv) != ESP_OK || pdrv == FF_DRV_NOT_USED) {
        sdmmc_host_deinit_slot(SDMMC_HOST_SLOT_0);
        free(r->card);
        r->card = NULL;
        return ESP_ERR_NO_MEM;
    }
    ff_diskio_register_sdmmc(pdrv, r->card);
    r->pdrv = pdrv;
    r->registered = true;
    return ESP_OK;
}

static void raw_close(raw_t *r)
{
    if (r->registered) {
        ff_diskio_unregister(r->pdrv);
    }
    if (r->card != NULL) {
        sdmmc_host_deinit_slot(SDMMC_HOST_SLOT_0);
        free(r->card);
    }
}

/* FAT32 on the whole card: a new MBR with one partition (type 0x0C). */
static esp_err_t format_fat32(uint8_t pdrv)
{
    void *work = ff_memalloc(4096);
    if (work == NULL) {
        return ESP_ERR_NO_MEM;
    }
    const MKFS_PARM opt = {FM_FAT32, 2, 0, 0, 16 * 1024};
    char drv[3] = {(char)('0' + pdrv), ':', 0};
    FRESULT res = f_mkfs(drv, &opt, work, 4096);
    ff_memfree(work);
    if (res != FR_OK) {
        ESP_LOGE(TAG, "format: f_mkfs failed (%d)", (int)res);
        return ESP_FAIL;
    }
    return ESP_OK;
}

static bool mount_again(void)
{
    sdmmc_host_t host;
    sdmmc_slot_config_t slot;
    slot0_config(&host, &slot);
    esp_err_t err = esp_vfs_fat_sdmmc_mount(MOUNT, &host, &slot, &s_mount, &s_card);
    if (err != ESP_OK) {
        s_card = NULL;
        ESP_LOGE(TAG, "format: cannot mount the card (%s)", esp_err_to_name(err));
        return false;
    }
    remember_pdrv();
    return true;
}

photo_sd_format_result_t photo_sd_format(void)
{
    if (!s_started) {
        return PHOTO_SD_FORMAT_ERROR;
    }
    if (s_pwr == NULL) {
        sd_pwr_ctrl_ldo_config_t ldo = {.ldo_chan_id = 4};
        if (sd_pwr_ctrl_new_on_chip_ldo(&ldo, &s_pwr) != ESP_OK) {
            s_pwr = NULL;
            ESP_LOGE(TAG, "format: SD power (LDO 4) failed");
            return PHOTO_SD_FORMAT_ERROR;
        }
    }
    photo_galah_sd_pause();
    if (s_io_lock != NULL) {
        xSemaphoreTake(s_io_lock, portMAX_DELAY);
    }
    s_formatting = true;
    ESP_LOGI(TAG, "format: erasing the microSD card and formatting it as FAT32");
    photo_sd_format_result_t result = PHOTO_SD_FORMAT_ERROR;
    bool ok = false;
    if (s_card != NULL) {
        /* Format in place (it writes a new partition table), then unmount
         * and mount again so the new FAT32 is read fresh. The unmount
         * releases slot 0 and frees the card object. */
        uint8_t pdrv = s_pdrv;
        esp_err_t ferr = pdrv == FF_DRV_NOT_USED ? ESP_FAIL : format_fat32(pdrv);
        if (ferr != ESP_OK) {
            ESP_LOGE(TAG, "format: failed on the mounted card (%s)", esp_err_to_name(ferr));
        }
        esp_err_t uerr = esp_vfs_fat_sdcard_unmount(MOUNT, s_card);
        s_card = NULL;
        s_pdrv = FF_DRV_NOT_USED;
        if (uerr != ESP_OK) {
            ESP_LOGW(TAG, "format: unmount failed (%s)", esp_err_to_name(uerr));
        }
        ok = mount_again() && ferr == ESP_OK;
    } else {
        raw_t raw = {.pdrv = FF_DRV_NOT_USED};
        bool no_card = false;
        if (raw_open(&raw, &no_card) == ESP_OK) {
            ok = format_fat32(raw.pdrv) == ESP_OK;
            raw_close(&raw);
            if (ok) {
                ok = mount_again();
            }
        } else if (no_card) {
            result = PHOTO_SD_FORMAT_NO_CARD;
        }
    }
    if (ok) {
        result = PHOTO_SD_FORMAT_OK;
        int total = scan_all();
        ESP_LOGI(TAG, "format: done, microSD %s formatted as FAT32 and mounted (%d /bg photos)", s_card->cid.name,
                 total);
    } else if (result == PHOTO_SD_FORMAT_NO_CARD) {
        ESP_LOGW(TAG, "format: no SD card found");
    } else {
        ESP_LOGE(TAG, "format: failed");
    }
    s_formatting = false;
    if (s_io_lock != NULL) {
        xSemaphoreGive(s_io_lock);
    }
    photo_galah_sd_resume(result == PHOTO_SD_FORMAT_OK);
    return result;
}
