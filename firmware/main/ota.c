/* Over-the-air updates from galah.
 *
 * Flash layout: two app slots (ota_0, ota_1) and otadata, with the
 * bootloader's rollback on (CONFIG_BOOTLOADER_APP_ROLLBACK_ENABLE). See
 * boards/<board>/partitions.csv.
 *
 * Update check, after Wi-Fi is up and then every OTA_CHECK_MS:
 *   GET {GALAH_URL}/api/v1/firmware/{board}/latest?channel=..&current=..&slot=..&state=..&device=..
 *   (bearer token from galah_pair.c: the panel's own token, or GALAH_FRAME_TOKEN).
 *   The query is also the panel's report to galah. HTTP 401 starts pairing.
 *   200 {"version","url","size","sha256"} or 204 (nothing published).
 * The update is taken when the offered version is newer (versions start with
 * a UTC build stamp, YYYYMMDDHHMM, see firmware/CMakeLists.txt) and it is not
 * the version that rolled back here before. The image is streamed into the
 * inactive slot, its SHA-256 is checked against the manifest, then the boot
 * slot is switched and the panel restarts.
 *
 * Health check: a new app boots "pending verify". It marks itself valid once
 * the UI has ticked recently, Wi-Fi has an IP address and either the station
 * data or galah answered, all within OTA_HEALTH_MS. Otherwise it marks itself
 * invalid and restarts, and the bootloader goes back to the previous app. A
 * crash or watchdog reset before that point also rolls back. */
#include "ota.h"

#include <inttypes.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "cJSON.h"
#include "esp_app_desc.h"
#include "esp_crt_bundle.h"
#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_mac.h"
#include "esp_ota_ops.h"
#include "esp_system.h"
#include "esp_task_wdt.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "galah_pair.h"
#include "lvgl.h"
#include "mbedtls/build_info.h"
#include "nvs.h"
#include "station.h"
#include "weather.h"
#include "wifi_setup.h"

#if MBEDTLS_VERSION_MAJOR >= 4
#include "psa/crypto.h"
#else
#include "mbedtls/sha256.h"
#endif

#if __has_include("wifi_secret.h")
#include "wifi_secret.h"
#endif
#ifndef GALAH_URL
#define GALAH_URL ""
#endif
#ifndef GALAH_FRAME_TOKEN
#define GALAH_FRAME_TOKEN ""
#endif
#ifndef GALAH_OTA_CHANNEL
#define GALAH_OTA_CHANNEL "stable"
#endif
#ifndef WEATHER_BOARD_ID
#error "WEATHER_BOARD_ID is set by main/CMakeLists.txt"
#endif

static const char *TAG = "ota";

#define OTA_FIRST_CHECK_MS (30 * 1000)
#define OTA_CHECK_MS (4 * 60 * 60 * 1000)
#define OTA_RETRY_MS (15 * 60 * 1000)
#define OTA_HEALTH_MS (4 * 60 * 1000)
#define OTA_UI_FRESH_US (10 * 1000 * 1000)
#define OTA_CHUNK 4096
#define OTA_NVS_NS "ota"
#define OTA_NVS_BAD "bad_ver"

typedef enum { NOTE_NONE, NOTE_CHECKING_DONE, NOTE_UPDATING, NOTE_RESTARTING, NOTE_FAILED } note_t;

static volatile int64_t s_ui_tick_us;
static volatile bool s_galah_ok;
static volatile note_t s_note = NOTE_NONE;
static volatile int s_percent = -1;
static volatile int64_t s_note_until_us;
static char s_base[160];
static TaskHandle_t s_ota_task;
static volatile bool s_ota_checking; /* the task is in (or heading for) its check loop */
static char s_device[13];
static char s_state[12] = "valid";
static volatile bool s_channel_test; /* fail closed until galah names the test channel */

const char *ota_version(void)
{
    return esp_app_get_description()->version;
}

/* ---- UI note ---- */

void ota_ui_poll(void)
{
    static lv_obj_t *label;
    static int shown = -2;
    s_ui_tick_us = esp_timer_get_time();
    note_t note = s_note;
    if (note == NOTE_FAILED && esp_timer_get_time() > s_note_until_us) {
        note = s_note = NOTE_NONE;
    }
    int key = note == NOTE_UPDATING ? 100 + s_percent : (int)note;
    if (key == shown) {
        return;
    }
    shown = key;
    if (note == NOTE_NONE || note == NOTE_CHECKING_DONE) {
        if (label != NULL) {
            lv_obj_add_flag(label, LV_OBJ_FLAG_HIDDEN);
        }
        return;
    }
    if (label == NULL) {
        label = lv_label_create(lv_layer_top());
        lv_obj_set_style_text_font(label, &lv_font_montserrat_14, 0);
        lv_obj_set_style_text_color(label, lv_color_white(), 0);
        lv_obj_set_style_bg_color(label, lv_color_black(), 0);
        lv_obj_set_style_bg_opa(label, LV_OPA_70, 0);
        lv_obj_set_style_pad_hor(label, 10, 0);
        lv_obj_set_style_pad_ver(label, 4, 0);
        lv_obj_set_style_radius(label, 6, 0);
        lv_obj_align(label, LV_ALIGN_BOTTOM_MID, 0, -6);
    }
    char text[48];
    if (note == NOTE_UPDATING) {
        if (s_percent >= 0) {
            snprintf(text, sizeof(text), "Updating... %d%%", s_percent);
        } else {
            snprintf(text, sizeof(text), "Updating...");
        }
    } else if (note == NOTE_RESTARTING) {
        snprintf(text, sizeof(text), "Update ready, restarting");
    } else {
        snprintf(text, sizeof(text), "Update failed, will retry");
    }
    lv_label_set_text(label, text);
    lv_obj_align(label, LV_ALIGN_BOTTOM_MID, 0, -6);
    lv_obj_remove_flag(label, LV_OBJ_FLAG_HIDDEN);
}

/* ---- helpers ---- */

/* The leading build stamp of a version ("202612161305-abc1234" -> 202612161305). */
static uint64_t stamp_of(const char *v)
{
    uint64_t n = 0;
    int digits = 0;
    for (; *v >= '0' && *v <= '9' && digits < 18; ++v, ++digits) {
        n = n * 10 + (uint64_t)(*v - '0');
    }
    return digits >= 8 ? n : 0;
}

static void bad_version_get(char *out, size_t n)
{
    out[0] = 0;
    nvs_handle_t h;
    if (nvs_open(OTA_NVS_NS, NVS_READONLY, &h) == ESP_OK) {
        size_t len = n;
        if (nvs_get_str(h, OTA_NVS_BAD, out, &len) != ESP_OK) {
            out[0] = 0;
        }
        nvs_close(h);
    }
}

static void bad_version_set(const char *v)
{
    nvs_handle_t h;
    if (nvs_open(OTA_NVS_NS, NVS_READWRITE, &h) == ESP_OK) {
        nvs_set_str(h, OTA_NVS_BAD, v);
        nvs_commit(h);
        nvs_close(h);
    }
}

/* After a rollback the previous app runs again; remember the version that
 * failed so it is not installed again (galah can publish a fixed one). */
static void note_rollback(void)
{
    const esp_partition_t *bad = esp_ota_get_last_invalid_partition();
    esp_app_desc_t desc;
    if (bad != NULL && esp_ota_get_partition_description(bad, &desc) == ESP_OK && desc.version[0]) {
        char prev[32];
        bad_version_get(prev, sizeof(prev));
        if (strcmp(prev, desc.version) != 0) {
            ESP_LOGW(TAG, "%s rolled back on this panel; it will not be installed again", desc.version);
            bad_version_set(desc.version);
        }
    }
}

static bool url_ok(const char *u)
{
    return strncmp(u, "http://", 7) == 0 || strncmp(u, "https://", 8) == 0;
}

/* ---- manifest ---- */

typedef struct {
    char version[32];
    char url[256];
    char sha256[65];
    char channel[16];
    int size;
} manifest_t;

/* 1 = manifest read, 0 = nothing published (204), -1 = error. */
static int fetch_manifest(manifest_t *m)
{
    const esp_partition_t *run = esp_ota_get_running_partition();
    char url[400];
    snprintf(url, sizeof(url), "%s/api/v1/firmware/%s/latest?channel=%s&current=%s&slot=%s&state=%s&device=%s", s_base,
             WEATHER_BOARD_ID, GALAH_OTA_CHANNEL, ota_version(), run ? run->label : "?", s_state, s_device);
    esp_http_client_config_t cfg = {.url = url, .timeout_ms = 15000, .crt_bundle_attach = esp_crt_bundle_attach};
    esp_http_client_handle_t c = esp_http_client_init(&cfg);
    if (c == NULL) {
        return -1;
    }
    char auth[200];
    if (!galah_auth_header(auth, sizeof(auth))) {
        esp_http_client_cleanup(c);
        return -1; /* no token yet: pairing */
    }
    esp_http_client_set_header(c, "Authorization", auth);
    memset(auth, 0, sizeof(auth));
    int ret = -1;
    char body[1024];
    int len = 0;
    if (esp_http_client_open(c, 0) == ESP_OK) {
        esp_http_client_fetch_headers(c);
        int status = esp_http_client_get_status_code(c);
        if (status == 204) {
            ret = 0;
        } else if (status == 200) {
            int n;
            while (len < (int)sizeof(body) - 1 && (n = esp_http_client_read(c, body + len, sizeof(body) - 1 - len)) > 0) {
                len += n;
            }
            body[len] = 0;
            cJSON *root = cJSON_Parse(body);
            const cJSON *v = cJSON_GetObjectItemCaseSensitive(root, "version");
            const cJSON *u = cJSON_GetObjectItemCaseSensitive(root, "url");
            const cJSON *h = cJSON_GetObjectItemCaseSensitive(root, "sha256");
            const cJSON *sz = cJSON_GetObjectItemCaseSensitive(root, "size");
            const cJSON *ch = cJSON_GetObjectItemCaseSensitive(root, "channel");
            if (cJSON_IsString(v) && cJSON_IsString(u) && cJSON_IsString(h) && cJSON_IsNumber(sz) &&
                strlen(h->valuestring) == 64 && sz->valuedouble > 0) {
                snprintf(m->version, sizeof(m->version), "%s", v->valuestring);
                snprintf(m->channel, sizeof(m->channel), "%s", cJSON_IsString(ch) ? ch->valuestring : "");
                if (u->valuestring[0] == '/') {
                    snprintf(m->url, sizeof(m->url), "%s%s", s_base, u->valuestring);
                } else {
                    snprintf(m->url, sizeof(m->url), "%s", u->valuestring);
                }
                snprintf(m->sha256, sizeof(m->sha256), "%s", h->valuestring);
                m->size = (int)sz->valuedouble;
                ret = url_ok(m->url) ? 1 : -1;
                if (ret == 1) {
                    s_channel_test = strcmp(m->channel, "test") == 0;
                }
            } else {
                ESP_LOGW(TAG, "manifest: unexpected JSON");
            }
            cJSON_Delete(root);
        } else {
            ESP_LOGW(TAG, "manifest: HTTP %d", status);
            if (status == 401) {
                galah_token_refused();
            }
        }
        if (status == 200 || status == 204) {
            s_galah_ok = true;
        }
        esp_http_client_close(c);
    } else {
        ESP_LOGW(TAG, "manifest: cannot reach galah");
    }
    esp_http_client_cleanup(c);
    return ret;
}

/* ---- download ---- */

typedef struct {
#if MBEDTLS_VERSION_MAJOR >= 4
    psa_hash_operation_t op;
#else
    mbedtls_sha256_context ctx;
#endif
} sha_t;

static void sha_start(sha_t *s)
{
#if MBEDTLS_VERSION_MAJOR >= 4
    psa_crypto_init();
    s->op = psa_hash_operation_init();
    psa_hash_setup(&s->op, PSA_ALG_SHA_256);
#else
    mbedtls_sha256_init(&s->ctx);
    mbedtls_sha256_starts(&s->ctx, 0);
#endif
}

static void sha_update(sha_t *s, const uint8_t *p, size_t n)
{
#if MBEDTLS_VERSION_MAJOR >= 4
    psa_hash_update(&s->op, p, n);
#else
    mbedtls_sha256_update(&s->ctx, p, n);
#endif
}

static void sha_hex(sha_t *s, char out[65])
{
    uint8_t d[32] = {0};
#if MBEDTLS_VERSION_MAJOR >= 4
    size_t len = 0;
    psa_hash_finish(&s->op, d, sizeof(d), &len);
#else
    mbedtls_sha256_finish(&s->ctx, d);
    mbedtls_sha256_free(&s->ctx);
#endif
    for (int i = 0; i < 32; ++i) {
        snprintf(out + i * 2, 3, "%02x", d[i]);
    }
}

static void sha_abort(sha_t *s)
{
#if MBEDTLS_VERSION_MAJOR >= 4
    psa_hash_abort(&s->op);
#else
    mbedtls_sha256_free(&s->ctx);
#endif
}

static bool install(const manifest_t *m)
{
    const esp_partition_t *target = esp_ota_get_next_update_partition(NULL);
    if (target == NULL) {
        ESP_LOGE(TAG, "no OTA slot to update (is the partition table the OTA one?)");
        return false;
    }
    if ((uint32_t)m->size > target->size) {
        ESP_LOGE(TAG, "image %d bytes does not fit %s (%" PRIu32 " bytes)", m->size, target->label, target->size);
        return false;
    }
    ESP_LOGI(TAG, "downloading %s (%d bytes) into %s", m->version, m->size, target->label);
    s_percent = 0;
    s_note = NOTE_UPDATING;

    esp_http_client_config_t cfg = {.url = m->url, .timeout_ms = 20000, .crt_bundle_attach = esp_crt_bundle_attach,
                                    .buffer_size = OTA_CHUNK};
    esp_http_client_handle_t c = esp_http_client_init(&cfg);
    if (c == NULL) {
        return false;
    }
    char auth[200];
    if (!galah_auth_header(auth, sizeof(auth))) {
        esp_http_client_cleanup(c);
        return false;
    }
    esp_http_client_set_header(c, "Authorization", auth);
    memset(auth, 0, sizeof(auth));
    uint8_t *buf = malloc(OTA_CHUNK);
    esp_ota_handle_t h = 0;
    bool begun = false;
    bool ok = false;
    sha_t sha;
    sha_start(&sha);
    /* The download takes a while: watch this task too, and feed it per chunk. */
    bool wdt = esp_task_wdt_add(NULL) == ESP_OK;
    int got = 0;
    if (buf != NULL && esp_http_client_open(c, 0) == ESP_OK) {
        int64_t clen = esp_http_client_fetch_headers(c);
        int status = esp_http_client_get_status_code(c);
        if (status != 200 || (clen > 0 && clen != m->size)) {
            ESP_LOGW(TAG, "download: HTTP %d, length %" PRId64, status, clen);
        } else if (esp_ota_begin(target, OTA_WITH_SEQUENTIAL_WRITES, &h) == ESP_OK) {
            begun = true;
            ok = true;
            while (got < m->size) {
                int n = esp_http_client_read(c, (char *)buf, OTA_CHUNK);
                if (n <= 0) {
                    ok = false;
                    ESP_LOGW(TAG, "download stopped at %d of %d bytes", got, m->size);
                    break;
                }
                sha_update(&sha, buf, (size_t)n);
                if (esp_ota_write(h, buf, (size_t)n) != ESP_OK) {
                    ok = false;
                    ESP_LOGW(TAG, "flash write failed at %d", got);
                    break;
                }
                got += n;
                s_percent = (int)((int64_t)got * 100 / m->size);
                if (wdt) {
                    esp_task_wdt_reset();
                }
                vTaskDelay(1); /* let the idle tasks feed their watchdog too */
            }
        }
        esp_http_client_close(c);
    } else {
        ESP_LOGW(TAG, "download: cannot connect");
    }
    esp_http_client_cleanup(c);
    free(buf);
    if (wdt) {
        esp_task_wdt_delete(NULL);
    }
    char hex[65];
    if (ok) {
        sha_hex(&sha, hex);
        if (strcasecmp(hex, m->sha256) != 0) {
            ESP_LOGE(TAG, "SHA-256 mismatch: got %s, manifest %s", hex, m->sha256);
            ok = false;
        }
    } else {
        sha_abort(&sha);
    }
    if (begun) {
        if (!ok) {
            esp_ota_abort(h);
        } else if (esp_ota_end(h) != ESP_OK) { /* also checks the image itself */
            ESP_LOGE(TAG, "image check failed");
            ok = false;
        }
    }
    if (ok && esp_ota_set_boot_partition(target) != ESP_OK) {
        ESP_LOGE(TAG, "cannot switch the boot slot");
        ok = false;
    }
    if (!ok) {
        s_note = NOTE_FAILED;
        s_note_until_us = esp_timer_get_time() + 60LL * 1000 * 1000;
        return false;
    }
    ESP_LOGI(TAG, "%s installed in %s, restarting", m->version, target->label);
    s_note = NOTE_RESTARTING;
    vTaskDelay(pdMS_TO_TICKS(1500));
    esp_restart();
    return true;
}

/* ---- health check ---- */

static bool healthy(weather_t *wx)
{
    bool ui = s_ui_tick_us > 0 && esp_timer_get_time() - s_ui_tick_us < OTA_UI_FRESH_US;
    bool net = wifi_setup_connected();
    station_copy(wx);
    bool data = wx->valid || s_galah_ok;
#ifdef WEATHER_OTA_FAIL_HEALTH
    /* Test build only: never healthy, to check that the bootloader rolls back. */
    data = false;
#endif
    return ui && net && data;
}

static void verify_pending(bool galah_on)
{
    ESP_LOGI(TAG, "new firmware %s is on probation: checking UI, Wi-Fi and data", ota_version());
    snprintf(s_state, sizeof(s_state), "pending");
    static weather_t wx;
    int64_t until = esp_timer_get_time() + (int64_t)OTA_HEALTH_MS * 1000;
    int64_t next_galah = 0;
    while (esp_timer_get_time() < until) {
        if (galah_on && !s_galah_ok && wifi_setup_connected() && esp_timer_get_time() >= next_galah) {
            manifest_t m;
            fetch_manifest(&m); /* only to see that galah answers; nothing is installed on probation */
            next_galah = esp_timer_get_time() + 20LL * 1000 * 1000;
        }
        if (healthy(&wx)) {
            esp_ota_mark_app_valid_cancel_rollback();
            snprintf(s_state, sizeof(s_state), "valid");
            ESP_LOGI(TAG, "health check passed; %s is now the good firmware", ota_version());
            return;
        }
        vTaskDelay(pdMS_TO_TICKS(2000));
    }
    bool ui = s_ui_tick_us > 0 && esp_timer_get_time() - s_ui_tick_us < OTA_UI_FRESH_US;
    ESP_LOGE(TAG, "health check failed (ui=%d wifi=%d data=%d): rolling back", ui, wifi_setup_connected(),
             wx.valid || s_galah_ok);
    esp_ota_mark_app_invalid_rollback_and_reboot();
}

/* ---- task ---- */

static void ota_task(void *arg)
{
    bool galah_on = (bool)(uintptr_t)arg;
    const esp_partition_t *run = esp_ota_get_running_partition();
    esp_ota_img_states_t st = ESP_OTA_IMG_UNDEFINED;
    if (run != NULL && esp_ota_get_state_partition(run, &st) == ESP_OK && st == ESP_OTA_IMG_PENDING_VERIFY) {
        verify_pending(galah_on);
    }
    if (!galah_on) {
        vTaskDelete(NULL);
        return;
    }
    s_ota_checking = true;
    vTaskDelay(pdMS_TO_TICKS(OTA_FIRST_CHECK_MS));
    for (;;) {
        if (!wifi_setup_wait_connected(60000)) {
            continue;
        }
        manifest_t m = {0};
        int r = fetch_manifest(&m);
        uint32_t wait = r < 0 ? OTA_RETRY_MS : OTA_CHECK_MS;
        if (r > 0) {
            char bad[32];
            bad_version_get(bad, sizeof(bad));
            uint64_t have = stamp_of(ota_version());
            uint64_t offer = stamp_of(m.version);
            if (strcmp(m.version, bad) == 0) {
                ESP_LOGI(TAG, "galah offers %s, which rolled back here; staying on %s", m.version, ota_version());
            } else if (offer > have) {
                if (!install(&m)) {
                    wait = OTA_RETRY_MS;
                }
            } else {
                ESP_LOGI(TAG, "up to date (%s; galah has %s)", ota_version(), m.version);
            }
        } else if (r == 0) {
            ESP_LOGI(TAG, "no firmware published for %s", WEATHER_BOARD_ID);
        }
        ulTaskNotifyTake(pdTRUE, pdMS_TO_TICKS(wait)); /* a new galah token wakes it early */
    }
}

static void ota_token_changed(void)
{
    if (s_ota_task != NULL) {
        xTaskNotifyGive(s_ota_task);
    }
}

bool ota_check_now(void)
{
    if (s_ota_task == NULL || !s_ota_checking) {
        return false;
    }
    xTaskNotifyGive(s_ota_task);
    return true;
}

bool ota_channel_is_test(void)
{
    return s_channel_test;
}

void ota_start(void)
{
    const esp_partition_t *run = esp_ota_get_running_partition();
    ESP_LOGI(TAG, "firmware %s, board %s, running from %s", ota_version(), WEATHER_BOARD_ID, run ? run->label : "?");
    note_rollback();
    uint8_t mac[6] = {0};
    esp_read_mac(mac, ESP_MAC_BASE);
    snprintf(s_device, sizeof(s_device), "%02x%02x%02x%02x%02x%02x", mac[0], mac[1], mac[2], mac[3], mac[4], mac[5]);
    /* The token comes from galah_pair.c (the panel's own, or the frame token). */
    bool galah_on = galah_configured();
    if (galah_on) {
        snprintf(s_base, sizeof(s_base), "%s", galah_base_url());
        galah_on_token_change(ota_token_changed);
        ESP_LOGI(TAG, "update check on (%s channel)", GALAH_OTA_CHANNEL);
    } else {
        ESP_LOGI(TAG, "update check off (GALAH_URL not set in wifi_secret.h)");
    }
    if (xTaskCreate(ota_task, "ota", 8192, (void *)(uintptr_t)galah_on, 2, &s_ota_task) != pdPASS) {
        ESP_LOGE(TAG, "ota task failed");
    }
}
