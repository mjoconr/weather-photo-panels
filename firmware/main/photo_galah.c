/* galah photo source for the ESP32-P4 panels (see ui_photos.h).
 *
 * Settings come from the gitignored wifi_secret.h:
 *   #define GALAH_URL          "https://galah.example.com"
 *   #define GALAH_FRAME_TOKEN  "..."      (optional: the frame's shared token; a
 *                                          paired panel uses its own, galah_pair.h)
 * Without both, galah is off and photos come from the microSD or the
 * embedded samples.
 *
 * A background task reads /api/v1/photos.json (each weather photo carries its
 * "condition" and "daypart" tags) and downloads photos as PHOTO_W x PHOTO_H
 * baseline JPEGs (?size=1024x600 on the 7", ?size=800x1280 on the 10.1",
 * galah's own frame size), with a caption sidecar built like the preview's:
 * location = chat name, credit = sender. The UI only
 * ever gets photos that were downloaded earlier, so it never waits for the
 * network. Until the first photo is ready, or whenever galah cannot be
 * reached, get() fails and the next source (microSD, then the embedded
 * samples) is used.
 *
 * Photos are matched to the weather: the UI asks with a condition
 * (photo_req_t.cond) and a daypart, and the panel rotates through the photos
 * tagged for that combination, or the closest fallback (photo_match.c). The
 * background task keeps the cache filled with photos from that bucket and
 * tells the UI (photo_sources_changed()) when the photo to show changes.
 *
 * The 10.1" photo frame (WEATHER_BOARD_JC8012P4A1) is not matched to the
 * weather: it shows every photo of the frame in turn, one every
 * frame.slide_seconds (from photos.json, 30 s by default), and its caption
 * sidecar also carries the photo's "caption" and "sender". */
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
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "photo_match.h"
#include "galah_pair.h"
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
#define POLL_MS 2000               /* how often the task looks for a new request */
#ifdef WEATHER_BOARD_JC8012P4A1
#define GALAH_FRAME_MODE 1
#define ROTATE_MS 30000            /* default slide time; photos.json frame.slide_seconds wins */
#else
#define GALAH_FRAME_MODE 0
#define ROTATE_MS 60000            /* next photo of the same bucket after a minute */
#endif
static int s_rotate_ms = ROTATE_MS;
#define FAILED_RETRY_US (10LL * 60 * 1000000)

typedef struct {
    char id[ID_MAX];
    char json[PHOTO_JSON_MAX];
    pm_tag_t tag;
} entry_t;

typedef struct {
    char id[ID_MAX];
    uint8_t *jpeg;
    size_t len;
    char caption[PHOTO_JSON_MAX];
    uint32_t used; /* for LRU */
    bool shown;    /* handed to the UI since it was downloaded */
} cached_t;

static entry_t *s_list;
static int s_list_n;
static cached_t s_cache[CACHE_N];
static uint32_t s_clock;
static SemaphoreHandle_t s_lock;
static TaskHandle_t s_task;
static char s_base[160];

/* What the UI wants (written by get(), read by the task). */
static bool s_want_known;
static int s_want_cond = PM_COND_UNKNOWN;
static int s_want_dp = PM_MIDDAY;
static bool s_rotate;            /* time to move to the next photo of the bucket */
static char s_cur_id[ID_MAX];    /* photo handed to the UI last ("" = none) */
static int64_t s_cur_at;         /* when the shown photo last changed */
static bool s_pending_valid;     /* the task chose a photo the UI has not taken yet */
static char s_pending_id[ID_MAX];

/* Downloads that failed (not a JPEG, too large): skipped for a while. */
static struct {
    char id[ID_MAX];
    int64_t at;
} s_failed[8];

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
    char auth[200];
    if (!galah_auth_header(auth, sizeof(auth))) {
        esp_http_client_cleanup(c);
        return -1; /* no token yet: pairing */
    }
    esp_http_client_set_header(c, "Authorization", auth);
    memset(auth, 0, sizeof(auth));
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
            if (status == 401) {
                galah_token_refused();
            }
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
#if GALAH_FRAME_MODE
    strncat(out, "\",\"licence\":\"\",\"sender\":\"", n - strlen(out) - 1);
    json_append(out, n, credit);
    strncat(out, "\",\"caption\":\"", n - strlen(out) - 1);
    /* Leave room for the closing quote and brace. */
    if (n > 3) {
        json_append(out, n - 2, jstr(p, "caption"));
    }
    strncat(out, "\"}", n - strlen(out) - 1);
#else
    strncat(out, "\",\"licence\":\"\"}", n - strlen(out) - 1);
#endif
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
#if GALAH_FRAME_MODE
    const cJSON *slide = cJSON_GetObjectItemCaseSensitive(cJSON_GetObjectItemCaseSensitive(root, "frame"), "slide_seconds");
    if (cJSON_IsNumber(slide) && slide->valueint >= 5 && slide->valueint <= 3600) {
        s_rotate_ms = slide->valueint * 1000;
    }
#endif
    entry_t *list = ps_alloc(sizeof(entry_t) * MAX_LIST);
    int count = 0, tagged = 0;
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
            list[count].tag.cond = (int8_t)pm_parse_condition(jstr(p, "condition"));
            list[count].tag.daypart = (int8_t)pm_parse_daypart(jstr(p, "daypart"));
            if (list[count].tag.cond != PM_COND_UNKNOWN || list[count].tag.daypart >= 0) {
                tagged++;
            }
            count++;
        }
    }
    cJSON_Delete(root);
    if (count == 0) {
        free(list);
        ESP_LOGW(TAG, "photos.json: no photos for this frame");
        return false;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    entry_t *old = s_list;
    s_list = list;
    s_list_n = count;
    xSemaphoreGive(s_lock);
    free(old);
    ESP_LOGI(TAG, "photos.json: %d photos, %d tagged with condition/daypart", count, tagged);
    return true;
}

/* ---- choosing photos (caller holds s_lock) ------------------------------- */

static int cache_slot_of(const char *id)
{
    for (int i = 0; i < CACHE_N; ++i) {
        if (s_cache[i].jpeg && strcmp(s_cache[i].id, id) == 0) {
            return i;
        }
    }
    return -1;
}

static bool recently_failed(const char *id)
{
    int64_t now = esp_timer_get_time();
    for (size_t i = 0; i < sizeof(s_failed) / sizeof(s_failed[0]); ++i) {
        if (s_failed[i].id[0] && strcmp(s_failed[i].id, id) == 0 && now - s_failed[i].at < FAILED_RETRY_US) {
            return true;
        }
    }
    return false;
}

static void mark_failed(const char *id)
{
    size_t oldest = 0;
    for (size_t i = 0; i < sizeof(s_failed) / sizeof(s_failed[0]); ++i) {
        if (s_failed[i].id[0] == 0 || strcmp(s_failed[i].id, id) == 0) {
            oldest = i;
            break;
        }
        if (s_failed[i].at < s_failed[oldest].at) {
            oldest = i;
        }
    }
    snprintf(s_failed[oldest].id, ID_MAX, "%s", id);
    s_failed[oldest].at = esp_timer_get_time();
}

static int find_entry(const char *id)
{
    for (int i = 0; i < s_list_n; ++i) {
        if (strcmp(s_list[i].id, id) == 0) {
            return i;
        }
    }
    return -1;
}

/* The bucket for the current request. Returns its size. */
static int current_bucket(int *bucket, int *level)
{
    if (s_list_n == 0 || !s_want_known) {
        *level = PM_CYCLING;
        return 0;
    }
#if GALAH_FRAME_MODE
    /* Photo frame: every photo of the frame, in galah's order. */
    for (int i = 0; i < s_list_n; ++i) {
        bucket[i] = i;
    }
    *level = PM_CYCLING;
    return s_list_n;
#endif
    pm_tag_t *tags = ps_alloc(sizeof(pm_tag_t) * (size_t)s_list_n);
    if (tags == NULL) {
        *level = PM_CYCLING;
        return 0;
    }
    for (int i = 0; i < s_list_n; ++i) {
        tags[i] = s_list[i].tag;
    }
    int k = photo_match_bucket(tags, s_list_n, s_want_cond, s_want_dp, bucket, s_list_n, level);
    free(tags);
    return k;
}

/* Position of photo id in the bucket, or -1. */
static int bucket_pos(const int *bucket, int k, const char *id)
{
    int idx = id[0] ? find_entry(id) : -1;
    for (int i = 0; idx >= 0 && i < k; ++i) {
        if (bucket[i] == idx) {
            return i;
        }
    }
    return -1;
}

static void log_choice(const char *id, int level)
{
    int idx = find_entry(id);
    pm_tag_t t = idx >= 0 ? s_list[idx].tag : (pm_tag_t){PM_COND_UNKNOWN, -1};
    if (level == PM_CYCLING) {
        ESP_LOGI(TAG, "photos: want %s/%s, using next photo (cycling, no tags)", pm_condition_name(s_want_cond),
                 pm_daypart_name(s_want_dp));
    } else if (level == PM_EXACT) {
        ESP_LOGI(TAG, "photos: want %s/%s, using %s/%s (exact)", pm_condition_name(s_want_cond), pm_daypart_name(s_want_dp),
                 pm_condition_name(t.cond), pm_daypart_name(t.daypart));
    } else {
        ESP_LOGI(TAG, "photos: want %s/%s, using %s/%s (fallback: %s)", pm_condition_name(s_want_cond),
                 pm_daypart_name(s_want_dp), pm_condition_name(t.cond), pm_daypart_name(t.daypart), pm_level_name(level));
    }
}

/* Decide which photo the UI should show next, and which bucket photo to
 * download next (prefetch). *notify: tell the UI to reload. */
static void plan(char *download_id, bool *notify)
{
    download_id[0] = 0;
    *notify = false;
    if (s_list_n == 0 || !s_want_known) {
        return;
    }
    int *bucket = ps_alloc(sizeof(int) * (size_t)s_list_n);
    if (bucket == NULL) {
        return;
    }
    int level = PM_CYCLING;
    int k = current_bucket(bucket, &level);
    if (k <= 0) {
        free(bucket);
        return;
    }
    const char *target = s_pending_valid ? s_pending_id : s_cur_id;
    int tpos = bucket_pos(bucket, k, target);
    bool change = false;
    int start = 0; /* bucket position to search from */
    if (tpos < 0) {
        /* Nothing shown yet, or the shown photo is not in this bucket any
         * more (weather or daypart changed, list refreshed): pick at random. */
        change = true;
        start = (int)(esp_random() % (uint32_t)k);
    } else if (s_rotate && !s_pending_valid && k > 1) {
        change = true;
        start = (tpos + 1) % k;
    } else if (s_rotate) {
        s_rotate = false; /* nothing to rotate to */
    }

    if (change) {
        int pick = -1, prefetch = -1;
        for (int j = 0; j < k; ++j) {
            int pos = (start + j) % k;
            const char *id = s_list[bucket[pos]].id;
            if (recently_failed(id)) {
                continue;
            }
            if (cache_slot_of(id) >= 0) {
                if (pick < 0 && !(tpos >= 0 && pos == tpos && s_rotate)) {
                    pick = pos;
                }
            } else if (prefetch < 0) {
                prefetch = pos;
            }
        }
        if (pick >= 0 && prefetch >= 0) {
            /* A not-yet-cached photo comes before the cached one in rotation
             * order: fetch it first so the rotation stays in order. Only when
             * something is already shown; the first photo should not wait. */
            int dp = (prefetch - start + k) % k, dc = (pick - start + k) % k;
            if (dp < dc && tpos >= 0) {
                pick = -1;
            }
        }
        if (pick >= 0) {
            const char *id = s_list[bucket[pick]].id;
            snprintf(s_pending_id, ID_MAX, "%s", id);
            s_pending_valid = true;
            s_rotate = false;
            *notify = true;
            log_choice(id, level);
            /* Prefetch the next photo of the bucket for the next rotation. */
            for (int j = 1; j < k; ++j) {
                const char *nid = s_list[bucket[(pick + j) % k]].id;
                if (cache_slot_of(nid) < 0 && !recently_failed(nid)) {
                    snprintf(download_id, ID_MAX, "%s", nid);
                    break;
                }
            }
        } else if (prefetch >= 0) {
            snprintf(download_id, ID_MAX, "%s", s_list[bucket[prefetch]].id);
        } else {
            s_rotate = false;
        }
    } else {
        /* Keep showing the target; prefetch the next photo for rotation. */
        if (tpos >= 0 && cache_slot_of(s_list[bucket[tpos]].id) < 0 && !recently_failed(s_list[bucket[tpos]].id)) {
            snprintf(download_id, ID_MAX, "%s", s_list[bucket[tpos]].id);
        } else {
            for (int j = 1; j < k; ++j) {
                const char *nid = s_list[bucket[(tpos + j) % k]].id;
                if (cache_slot_of(nid) < 0 && !recently_failed(nid)) {
                    snprintf(download_id, ID_MAX, "%s", nid);
                    break;
                }
            }
        }
    }
    free(bucket);
}

/* Download one photo into a free slot, else a slot that is not on screen and
 * was shown least recently. */
static bool download(const char *id)
{
    char url[280];
    snprintf(url, sizeof(url), "%s/api/v1/photos/%s.jpg?size=%dx%d", s_base, id, PHOTO_W, PHOTO_H);
    uint8_t *jpeg = NULL;
    int n = http_get(url, &jpeg, JPEG_MAX);
    if (n <= 0) {
        return false; /* network problem: try again later */
    }
    if (n < 4 || jpeg[0] != 0xff || jpeg[1] != 0xd8) {
        free(jpeg);
        xSemaphoreTake(s_lock, portMAX_DELAY);
        mark_failed(id);
        xSemaphoreGive(s_lock);
        return true;
    }
    int idx = find_entry(id);
    char caption[PHOTO_JSON_MAX];
    snprintf(caption, sizeof(caption), "%s", idx >= 0 ? s_list[idx].json : "");
    xSemaphoreTake(s_lock, portMAX_DELAY);
    int slot = -1;
    for (int i = 0; i < CACHE_N; ++i) {
        if (s_cache[i].jpeg == NULL) {
            slot = i;
            break;
        }
    }
    for (int pass = 0; slot < 0 && pass < 2; ++pass) {
        for (int i = 0; i < CACHE_N; ++i) {
            if (strcmp(s_cache[i].id, s_cur_id) == 0) {
                continue; /* on screen */
            }
            if (pass == 0 && !s_cache[i].shown) {
                continue; /* keep prefetched photos */
            }
            if (slot < 0 || s_cache[i].used < s_cache[slot].used) {
                slot = i;
            }
        }
    }
    if (slot < 0) {
        slot = 0;
    }
    free(s_cache[slot].jpeg);
    s_cache[slot].jpeg = jpeg;
    s_cache[slot].len = (size_t)n;
    snprintf(s_cache[slot].id, ID_MAX, "%s", id);
    snprintf(s_cache[slot].caption, PHOTO_JSON_MAX, "%s", caption);
    s_cache[slot].used = ++s_clock;
    s_cache[slot].shown = false;
    xSemaphoreGive(s_lock);
    ESP_LOGI(TAG, "cached photo %d (%d bytes, %dx%d)", slot, n, PHOTO_W, PHOTO_H);
    return true;
}

/* The panel's photo condition (ui_photos.h) as a matcher condition. */
static int cond_from_req(const photo_req_t *req)
{
    switch (req->cond) {
    case PHOTO_WX_CLEAR:
        return PM_CLEAR;
    case PHOTO_WX_PARTLY:
        return PM_PARTLY;
    case PHOTO_WX_OVERCAST:
        return PM_OVERCAST;
    case PHOTO_WX_RAIN:
        return PM_RAIN;
    case PHOTO_WX_STORM:
        return PM_STORM;
    case PHOTO_WX_FOG:
        return PM_FOG;
    case PHOTO_WX_WIND:
        return PM_WIND;
    default:
        break;
    }
    switch (req->kind) {
    case PHOTO_RAIN:
        return PM_RAIN;
    case PHOTO_STORM:
        return PM_STORM;
    default:
        return PM_CLEAR;
    }
}

static bool galah_get(const photo_req_t *req, photo_data_t *out)
{
    bool ok = false;
    xSemaphoreTake(s_lock, portMAX_DELAY);
    int cond = cond_from_req(req);
    int dp = (int)req->daypart;
#if GALAH_FRAME_MODE
    /* The frame shows every photo in turn, whatever the weather. */
    cond = PM_COND_UNKNOWN;
    dp = PM_MIDDAY;
#endif
    if (!s_want_known || cond != s_want_cond || dp != s_want_dp) {
        s_want_known = true;
        s_want_cond = cond;
        s_want_dp = dp;
        s_rotate = false;
        s_pending_valid = false; /* chosen for the previous request */
    }

    int slot = -1;
    if (s_pending_valid) {
        slot = cache_slot_of(s_pending_id);
    }
    if (slot < 0 && s_cur_id[0]) {
        /* Keep the current photo: either it still suits the request, or the
         * next one is still downloading (no flash of a fallback meanwhile). */
        slot = cache_slot_of(s_cur_id);
    }
    if (slot >= 0) {
        if (strcmp(s_cache[slot].id, s_cur_id) != 0) {
            snprintf(s_cur_id, ID_MAX, "%s", s_cache[slot].id);
            s_cur_at = esp_timer_get_time();
        }
        s_pending_valid = false;
        s_cache[slot].shown = true;
        s_cache[slot].used = ++s_clock;
        out->jpeg = s_cache[slot].jpeg;
        out->jpeg_len = s_cache[slot].len;
        out->json = s_cache[slot].caption;
        out->ctx = NULL;
        ok = true;
    }
    xSemaphoreGive(s_lock);
    if (s_task) {
        xTaskNotifyGive(s_task);
    }
    return ok;
}

static const photo_source_t s_galah = {.name = "galah", .get = galah_get, .release = NULL};

static void galah_task(void *arg)
{
    (void)arg;
    bool listed = false;
    int64_t last_list = 0;
    for (;;) {
        if (!wifi_setup_wait_connected(5000)) {
            continue;
        }
        int64_t now = esp_timer_get_time();
        if (!listed || now - last_list >= (int64_t)REFRESH_MS * 1000) {
            bool ok = refresh_list();
            last_list = ok ? now : now - (int64_t)(REFRESH_MS - RETRY_MS) * 1000;
            listed = listed || ok;
        }
        if (!listed) {
            ulTaskNotifyTake(pdTRUE, pdMS_TO_TICKS(RETRY_MS));
            continue;
        }
        char dl[ID_MAX];
        bool notify = false;
        xSemaphoreTake(s_lock, portMAX_DELAY);
        if (s_cur_id[0] && !s_pending_valid && !s_rotate &&
            esp_timer_get_time() - s_cur_at >= (int64_t)s_rotate_ms * 1000) {
            s_rotate = true; /* rotate within the bucket (every minute; the frame's slide time on the 10.1") */
        }
        xSemaphoreGive(s_lock);
        xSemaphoreTake(s_lock, portMAX_DELAY);
        plan(dl, &notify);
        xSemaphoreGive(s_lock);
        if (notify) {
            photo_sources_changed();
        }
        bool net_ok = true;
        if (dl[0]) {
            net_ok = download(dl);
            if (net_ok) {
                xSemaphoreTake(s_lock, portMAX_DELAY);
                plan(dl, &notify);
                xSemaphoreGive(s_lock);
                if (notify) {
                    photo_sources_changed();
                }
                if (dl[0]) {
                    continue; /* prefetch the next one straight away */
                }
            }
        }
        ulTaskNotifyTake(pdTRUE, pdMS_TO_TICKS(net_ok ? POLL_MS : RETRY_MS));
    }
}

void photo_galah_next(void)
{
    if (s_lock == NULL) {
        return;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    if (s_cur_id[0] && !s_pending_valid) {
        s_rotate = true;
    }
    xSemaphoreGive(s_lock);
    if (s_task) {
        xTaskNotifyGive(s_task);
    }
}

bool photo_galah_configured(void)
{
    return galah_configured(); /* the token may come later, from pairing */
}

static void token_changed(void)
{
    if (s_task != NULL) {
        xTaskNotifyGive(s_task);
    }
}

bool photo_galah_start(void)
{
    if (!photo_galah_configured()) {
        ESP_LOGI(TAG, "galah not configured (GALAH_URL in wifi_secret.h)");
        return false;
    }
    snprintf(s_base, sizeof(s_base), "%s", GALAH_URL);
    size_t l = strlen(s_base);
    while (l > 0 && s_base[l - 1] == '/') {
        s_base[--l] = 0;
    }
    s_lock = xSemaphoreCreateMutex();
    galah_on_token_change(token_changed);
    if (s_lock == NULL || xTaskCreate(galah_task, "photo_galah", 8192, NULL, 3, &s_task) != pdPASS) {
        ESP_LOGE(TAG, "galah task failed");
        return false;
    }
    photo_set_source(&s_galah); /* tried first; the microSD stays as the fallback */
#if GALAH_FRAME_MODE
    ESP_LOGI(TAG, "galah photos enabled (%dx%d photo frame, every photo in turn)", PHOTO_W, PHOTO_H);
#else
    ESP_LOGI(TAG, "galah photos enabled (landscape %dx%d, matched to weather and time of day)", PHOTO_W, PHOTO_H);
#endif
    return true;
}
