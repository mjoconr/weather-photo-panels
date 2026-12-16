/* galah photo source for the 7" panel (see ui_photos.h).
 *
 * Settings come from the gitignored wifi_secret.h:
 *   #define GALAH_URL          "https://galah.example.com"
 *   #define GALAH_FRAME_TOKEN  "..."      (a frame token; sent as a bearer token)
 * Without both, galah is off and photos come from the microSD or the
 * embedded samples.
 *
 * A background task reads /api/v1/photos.json and downloads photos as
 * landscape 1024x600 baseline JPEGs (?size=1024x600, served by galah), with
 * a caption sidecar built like the preview's: location = chat name, credit =
 * sender. The UI only ever gets photos that were downloaded earlier, so it
 * never waits for the network. Until the first photo is ready, or whenever
 * galah cannot be reached, get() fails and the next source (microSD, then the
 * embedded samples) is used. */
#include "photo_galah.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "cJSON.h"
#include "esp_crt_bundle.h"
#include "esp_heap_caps.h"
#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_random.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "sdkconfig.h"
#include "wifi_setup.h"

#if __has_include("wifi_secret.h")
#include "wifi_secret.h"
#endif

#ifndef GALAH_URL
#define GALAH_URL ""
#endif
#ifndef GALAH_FRAME_TOKEN
#define GALAH_FRAME_TOKEN ""
#endif

static const char *TAG = "photo_galah";

#define MAX_LIST 200
#define ID_MAX 65
#define CACHE_N 4
#define JPEG_MAX (2 * 1024 * 1024)
#define LIST_MAX (256 * 1024)
#define REFRESH_MS (10 * 60 * 1000)
#define RETRY_MS (60 * 1000)

typedef struct {
    char id[ID_MAX];
    char json[PHOTO_JSON_MAX];
} entry_t;

typedef struct {
    char id[ID_MAX];
    uint8_t *jpeg;
    size_t len;
    char caption[PHOTO_JSON_MAX];
    uint32_t used; /* for LRU */
} cached_t;

static entry_t *s_list;
static int s_list_n;
static int s_next;
static cached_t s_cache[CACHE_N];
static uint32_t s_clock;
static SemaphoreHandle_t s_lock;
static char s_base[160];
static char s_auth[200];

static void *ps_alloc(size_t n)
{
    return heap_caps_malloc(n, MALLOC_CAP_SPIRAM | MALLOC_CAP_8BIT);
}

/* GET url into a PSRAM buffer. Returns the length, or -1. */
static int http_get(const char *url, uint8_t **out, size_t max)
{
    esp_http_client_config_t cfg = {
        .url = url,
        .timeout_ms = 15000,
        .crt_bundle_attach = esp_crt_bundle_attach,
    };
    esp_http_client_handle_t c = esp_http_client_init(&cfg);
    if (c == NULL) {
        return -1;
    }
    esp_http_client_set_header(c, "Authorization", s_auth);
    int total = -1;
    uint8_t *buf = NULL;
    if (esp_http_client_open(c, 0) == ESP_OK) {
        int64_t clen = esp_http_client_fetch_headers(c);
        int status = esp_http_client_get_status_code(c);
        if (status == 200 && clen < (int64_t)max) {
            size_t cap = clen > 0 ? (size_t)clen : 64 * 1024;
            buf = ps_alloc(cap + 1);
            total = 0;
            while (buf != NULL) {
                if ((size_t)total == cap) {
                    if (cap * 2 > max) {
                        break;
                    }
                    uint8_t *nb = ps_alloc(cap * 2 + 1);
                    if (nb == NULL) {
                        break;
                    }
                    memcpy(nb, buf, (size_t)total);
                    free(buf);
                    buf = nb;
                    cap *= 2;
                }
                int n = esp_http_client_read(c, (char *)buf + total, (int)(cap - (size_t)total));
                if (n < 0) {
                    total = -1;
                    break;
                }
                if (n == 0) {
                    break;
                }
                total += n;
            }
            if (buf != NULL && total >= 0) {
                buf[total] = 0;
            }
        } else {
            ESP_LOGW(TAG, "HTTP %d%s", status, clen >= (int64_t)max ? " (too large)" : "");
        }
        esp_http_client_close(c);
    } else {
        ESP_LOGW(TAG, "cannot connect to galah");
    }
    esp_http_client_cleanup(c);
    if (total <= 0) {
        free(buf);
        return -1;
    }
    *out = buf;
    return total;
}

static bool id_ok(const char *id)
{
    size_t n = strlen(id);
    if (n == 0 || n >= ID_MAX) {
        return false;
    }
    for (const char *p = id; *p; ++p) {
        if (!((*p >= 'a' && *p <= 'z') || (*p >= 'A' && *p <= 'Z') || (*p >= '0' && *p <= '9') || *p == '_' || *p == '-')) {
            return false;
        }
    }
    return true;
}

/* Append src to dst as JSON string content (no quotes), dropping characters
 * that would need escaping. */
static void json_append(char *dst, size_t n, const char *src)
{
    size_t l = strlen(dst);
    for (; *src && l + 1 < n; ++src) {
        unsigned char ch = (unsigned char)*src;
        if (ch == '"' || ch == '\\' || ch < 0x20) {
            continue;
        }
        dst[l++] = (char)ch;
    }
    dst[l] = 0;
}

static const char *jstr(const cJSON *o, const char *k)
{
    const cJSON *v = cJSON_GetObjectItemCaseSensitive(o, k);
    return cJSON_IsString(v) && v->valuestring ? v->valuestring : "";
}

static bool phone_like(const char *s)
{
    if (*s == '+') {
        return true;
    }
    for (; *s; ++s) {
        if (!((*s >= '0' && *s <= '9') || *s == ' ' || *s == '(' || *s == ')' || *s == '-')) {
            return false;
        }
    }
    return true;
}

/* Caption sidecar as preview/serve.py background_caption(): location is the
 * chat (group) name, else the sender's first name; credit is the sender
 * unless it looks like a phone number; no licence. */
static void make_caption(const cJSON *p, char *out, size_t n)
{
    const char *sender = jstr(p, "sender");
    while (*sender == ' ') {
        sender++;
    }
    const char *group = jstr(p, "group");
    char first[48] = "";
    snprintf(first, sizeof(first), "%s", sender);
    char *sp = strchr(first, ' ');
    if (sp) {
        *sp = 0;
    }
    const char *where = group[0] ? group : first;
    const char *credit = phone_like(sender) ? "" : sender;
    if (credit[0] && strcmp(where, first) == 0) {
        where = "";
    }
    snprintf(out, n, "{\"location\":\"");
    json_append(out, n, where);
    strncat(out, "\",\"credit\":\"", n - strlen(out) - 1);
    json_append(out, n, credit);
    strncat(out, "\",\"licence\":\"\"}", n - strlen(out) - 1);
}

static bool refresh_list(void)
{
    char url[200];
    snprintf(url, sizeof(url), "%s/api/v1/photos.json?limit=%d", s_base, MAX_LIST);
    uint8_t *body = NULL;
    int n = http_get(url, &body, LIST_MAX);
    if (n <= 0) {
        return false;
    }
    cJSON *root = cJSON_Parse((char *)body);
    free(body);
    if (root == NULL) {
        ESP_LOGW(TAG, "photos.json: bad JSON");
        return false;
    }
    const cJSON *photos = cJSON_GetObjectItemCaseSensitive(root, "photos");
    entry_t *list = ps_alloc(sizeof(entry_t) * MAX_LIST);
    int count = 0;
    const cJSON *p = NULL;
    if (list != NULL && cJSON_IsArray(photos)) {
        cJSON_ArrayForEach(p, photos) {
            if (count >= MAX_LIST) {
                break;
            }
            const char *id = jstr(p, "id");
            if (!id_ok(id)) {
                continue;
            }
            snprintf(list[count].id, ID_MAX, "%s", id);
            make_caption(p, list[count].json, PHOTO_JSON_MAX);
            count++;
        }
    }
    cJSON_Delete(root);
    if (count == 0) {
        free(list);
        ESP_LOGW(TAG, "photos.json: no photos for this frame");
        return false;
    }
    /* Start at a random photo so reboots don't always show the same ones. */
    xSemaphoreTake(s_lock, portMAX_DELAY);
    entry_t *old = s_list;
    s_list = list;
    s_list_n = count;
    s_next = (int)(esp_random() % (uint32_t)count);
    xSemaphoreGive(s_lock);
    free(old);
    ESP_LOGI(TAG, "photos.json: %d photos", count);
    return true;
}

static bool cached(const char *id)
{
    for (int i = 0; i < CACHE_N; ++i) {
        if (s_cache[i].jpeg && strcmp(s_cache[i].id, id) == 0) {
            return true;
        }
    }
    return false;
}

/* Download the next photos in list order into free or least-recently-used slots. */
static int fill_cache(void)
{
    int got = 0;
    for (int tries = 0; tries < s_list_n && got < CACHE_N; ++tries) {
        xSemaphoreTake(s_lock, portMAX_DELAY);
        entry_t e = s_list[s_next];
        s_next = (s_next + 1) % s_list_n;
        bool have = cached(e.id);
        xSemaphoreGive(s_lock);
        if (have) {
            got++;
            continue;
        }
        char url[280];
        snprintf(url, sizeof(url), "%s/api/v1/photos/%s.jpg?size=1024x600", s_base, e.id);
        uint8_t *jpeg = NULL;
        int n = http_get(url, &jpeg, JPEG_MAX);
        if (n <= 0) {
            return got > 0 ? got : -1;
        }
        if (n < 4 || jpeg[0] != 0xff || jpeg[1] != 0xd8) {
            free(jpeg);
            continue;
        }
        xSemaphoreTake(s_lock, portMAX_DELAY);
        int slot = 0;
        for (int i = 0; i < CACHE_N; ++i) {
            if (s_cache[i].jpeg == NULL) {
                slot = i;
                break;
            }
            if (s_cache[i].used < s_cache[slot].used) {
                slot = i;
            }
        }
        free(s_cache[slot].jpeg);
        s_cache[slot].jpeg = jpeg;
        s_cache[slot].len = (size_t)n;
        snprintf(s_cache[slot].id, ID_MAX, "%s", e.id);
        snprintf(s_cache[slot].caption, PHOTO_JSON_MAX, "%s", e.json);
        s_cache[slot].used = ++s_clock;
        bool first_cached = true;
        for (int i = 0; i < CACHE_N; ++i) {
            if (i != slot && s_cache[i].jpeg != NULL) {
                first_cached = false;
            }
        }
        xSemaphoreGive(s_lock);
        if (first_cached) {
            photo_sources_changed(); /* the UI can show a galah photo from now on */
        }
        ESP_LOGI(TAG, "cached photo %d (%d bytes, landscape)", slot, n);
        got++;
    }
    return got;
}

static int s_served = -1; /* cache slot handed out last */

static bool galah_get(const photo_req_t *req, photo_data_t *out)
{
    (void)req; /* galah hands out its next photo; kind and daypart are not used yet */
    bool ok = false;
    xSemaphoreTake(s_lock, portMAX_DELAY);
    for (int k = 1; k <= CACHE_N; ++k) {
        int i = (s_served + k) % CACHE_N;
        if (s_cache[i].jpeg != NULL) {
            s_served = i;
            s_cache[i].used = ++s_clock;
            out->jpeg = s_cache[i].jpeg;
            out->jpeg_len = s_cache[i].len;
            out->json = s_cache[i].caption;
            out->ctx = NULL;
            ok = true;
            break;
        }
    }
    xSemaphoreGive(s_lock);
    return ok;
}

static const photo_source_t s_galah = {.name = "galah", .get = galah_get, .release = NULL};

static void galah_task(void *arg)
{
    (void)arg;
    bool listed = false;
    for (;;) {
        if (!wifi_setup_wait_connected(5000)) {
            continue;
        }
        if (!listed) {
            listed = refresh_list();
        }
        int got = listed ? fill_cache() : -1;
        vTaskDelay(pdMS_TO_TICKS(got > 0 ? REFRESH_MS : RETRY_MS));
        if (got > 0) {
            listed = refresh_list() || listed;
        }
    }
}

bool photo_galah_configured(void)
{
    return GALAH_URL[0] != '\0' && GALAH_FRAME_TOKEN[0] != '\0';
}

bool photo_galah_start(void)
{
    if (!photo_galah_configured()) {
        ESP_LOGI(TAG, "galah not configured (GALAH_URL / GALAH_FRAME_TOKEN in wifi_secret.h)");
        return false;
    }
    snprintf(s_base, sizeof(s_base), "%s", GALAH_URL);
    size_t l = strlen(s_base);
    while (l > 0 && s_base[l - 1] == '/') {
        s_base[--l] = 0;
    }
    snprintf(s_auth, sizeof(s_auth), "Bearer %s", GALAH_FRAME_TOKEN);
    s_lock = xSemaphoreCreateMutex();
    if (s_lock == NULL || xTaskCreate(galah_task, "photo_galah", 8192, NULL, 3, NULL) != pdPASS) {
        ESP_LOGE(TAG, "galah task failed");
        return false;
    }
    photo_set_source(&s_galah); /* tried first; the microSD stays as the fallback */
    ESP_LOGI(TAG, "galah photos enabled (landscape 1024x600)");
    return true;
}
