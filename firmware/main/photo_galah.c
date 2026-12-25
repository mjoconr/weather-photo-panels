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

#include <dirent.h>
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <sys/stat.h>
#include <unistd.h>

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
#include "photo_sd.h"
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

/* photos.json is asked for with limit=MAX_LIST; galah allows up to 1000
 * (server maxLimit). The list, the skip list and the bucket live in PSRAM. */
#define MAX_LIST 1000
#define ID_MAX 65
#define CACHE_N 4
#define JPEG_MAX (2 * 1024 * 1024)
#define LIST_MAX (2 * 1024 * 1024) /* photos.json body; ~300-600 bytes per photo */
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
static const char *s_rotate_why = "timer"; /* why s_rotate was set: timer, tap or list-drop */
static char s_cur_id[ID_MAX];    /* photo handed to the UI last ("" = none) */
static int64_t s_cur_at;         /* when the shown photo last changed */
static bool s_pending_valid;     /* the task chose a photo the UI has not taken yet */
static char s_pending_id[ID_MAX];

/* Downloads that failed (not a JPEG, too large): skipped for a while. */
static struct {
    char id[ID_MAX];
    int64_t at;
} s_failed[8];

static int find_entry(const char *id);
static void sd_resave_ram(void);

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


/* ---- persistent microSD cache -------------------------------------------
 * <sd root>/galah-cache/<id>.jpg holds every galah photo downloaded so far,
 * and index.json the last photos.json from galah. Photos are read back from
 * the card instead of downloaded again, and the panel can show cached photos
 * at boot before Wi-Fi is up, or while it is offline. After each fresh
 * photos.json (HTTP 200), cached photos that galah no longer lists (hidden or
 * removed) are deleted from the card. Every card access happens on the galah
 * task; the UI only reads the counters kept here. */

#define SD_CACHE_DIR "galah-cache"
#define SD_PATH_MAX 128

static SemaphoreHandle_t s_sd_lock; /* serialises card access */
static SemaphoreHandle_t s_sd_gate; /* taken while the galah task uses the card */
static volatile bool s_sd_paused;   /* photo_sd_format() holds the card */
static bool s_sd_resave;           /* after a format: save the RAM photos again */
static bool s_sd_dir_ok;           /* cache directory exists */
static int s_sd_count;             /* cached *.jpg files */
static int s_skip_n;               /* offline: photos neither in RAM nor on the card */
static char (*s_skip)[ID_MAX];

/* Every card access on the galah task starts with sd_enter() and ends with
 * sd_leave(). While photo_sd_format() runs it holds s_sd_gate, so the galah
 * task waits there and never touches /sdcard during the format. */
static void sd_enter(void)
{
    if (s_sd_gate != NULL) {
        xSemaphoreTake(s_sd_gate, portMAX_DELAY);
    }
}

static void sd_leave(void)
{
    if (s_sd_gate != NULL) {
        xSemaphoreGive(s_sd_gate);
    }
}


/* The cache directory, creating it if needed. False when there is no card. */
static bool sd_cache_dir(char *dir, size_t n)
{
    if (!photo_sd_mounted()) {
        s_sd_dir_ok = false;
        return false;
    }
    snprintf(dir, n, "%s/%s", photo_sd_root(), SD_CACHE_DIR);
    if (!s_sd_dir_ok) {
        struct stat st;
        if (stat(dir, &st) != 0 && mkdir(dir, 0755) != 0 && errno != EEXIST) {
            ESP_LOGW(TAG, "cannot create %s (%s)", dir, strerror(errno));
            return false;
        }
        s_sd_dir_ok = true;
    }
    return true;
}

/* Path of <id><ext> in the cache. The ID is checked again here so no path is
 * ever built from an unexpected ID. */
static bool sd_cache_path(const char *id, const char *ext, char *path, size_t n)
{
    char dir[SD_PATH_MAX];
    if (!id_ok(id) || !sd_cache_dir(dir, sizeof(dir))) {
        return false;
    }
    snprintf(path, n, "%s/%s%s", dir, id, ext);
    return true;
}

/* Read a whole file into PSRAM. NULL if missing, empty or larger than max. */
static uint8_t *sd_read_file(const char *path, size_t max, size_t *len)
{
    FILE *f = fopen(path, "rb");
    if (f == NULL) {
        return NULL;
    }
    fseek(f, 0, SEEK_END);
    long n = ftell(f);
    fseek(f, 0, SEEK_SET);
    uint8_t *buf = NULL;
    if (n > 0 && (size_t)n <= max) {
        buf = ps_alloc((size_t)n + 1);
        if (buf != NULL && fread(buf, 1, (size_t)n, f) != (size_t)n) {
            free(buf);
            buf = NULL;
        }
    }
    fclose(f);
    if (buf != NULL) {
        buf[n] = 0;
        *len = (size_t)n;
    }
    return buf;
}

/* Write atomically: <name>.tmp, then replace <name>. */
static bool sd_write_atomic(const char *dir, const char *name, const uint8_t *data, size_t len)
{
    char tmp[SD_PATH_MAX + ID_MAX + 8], dst[SD_PATH_MAX + ID_MAX + 8];
    snprintf(tmp, sizeof(tmp), "%s/%s.tmp", dir, name);
    snprintf(dst, sizeof(dst), "%s/%s", dir, name);
    FILE *f = fopen(tmp, "wb");
    if (f == NULL) {
        return false;
    }
    bool ok = fwrite(data, 1, len, f) == len;
    ok = fflush(f) == 0 && ok;
    ok = fclose(f) == 0 && ok;
    if (ok) {
        unlink(dst);
        ok = rename(tmp, dst) == 0;
    }
    if (!ok) {
        unlink(tmp);
    }
    return ok;
}

/* A bare photo ID as galah makes them: exactly 16 hex characters. Older
 * firmware saved photos under this name, without ".jpg". */
static bool hex16_name(const char *name)
{
    if (strlen(name) != 16) {
        return false;
    }
    for (int i = 0; i < 16; ++i) {
        char c = name[i];
        if (!((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F'))) {
            return false;
        }
    }
    return true;
}

/* Migrate photos saved without ".jpg" by older firmware: rename <id> to
 * <id>.jpg, or delete <id> when <id>.jpg already exists. Caller holds
 * s_sd_lock and is inside sd_enter(). */
static void sd_cache_migrate(const char *dir)
{
    DIR *d = opendir(dir);
    if (d == NULL) {
        return;
    }
    char (*bare)[20] = NULL;
    int n = 0, cap = 0;
    struct dirent *e;
    while ((e = readdir(d)) != NULL) {
        if (!hex16_name(e->d_name)) {
            continue;
        }
        if (n == cap) {
            int ncap = cap ? cap * 2 : 32;
            char (*nb)[20] = ps_alloc((size_t)ncap * 20);
            if (nb == NULL) {
                break;
            }
            if (bare != NULL) {
                memcpy(nb, bare, (size_t)n * 20);
                free(bare);
            }
            bare = nb;
            cap = ncap;
        }
        snprintf(bare[n++], 20, "%s", e->d_name);
    }
    closedir(d);
    int moved = 0, dropped = 0;
    for (int i = 0; i < n; ++i) {
        char src[SD_PATH_MAX + 32], dst[SD_PATH_MAX + 32];
        struct stat st;
        snprintf(src, sizeof(src), "%s/%s", dir, bare[i]);
        snprintf(dst, sizeof(dst), "%s/%s.jpg", dir, bare[i]);
        if (stat(dst, &st) == 0) {
            dropped += unlink(src) == 0;
        } else {
            moved += rename(src, dst) == 0;
        }
    }
    free(bare);
    if (n > 0) {
        ESP_LOGI(TAG, "sd cache: migrated %d photos saved without .jpg, removed %d duplicates", moved, dropped);
    }
}

/* Count the cached photos (startup). */
static void sd_cache_scan(void)
{
    char dir[SD_PATH_MAX];
    sd_enter();
    xSemaphoreTake(s_sd_lock, portMAX_DELAY);
    int count = 0;
    if (sd_cache_dir(dir, sizeof(dir))) {
        sd_cache_migrate(dir);
        DIR *d = opendir(dir);
        struct dirent *e;
        while (d != NULL && (e = readdir(d)) != NULL) {
            size_t l = strlen(e->d_name);
            if (e->d_name[0] != '.' && l > 4 && strcasecmp(e->d_name + l - 4, ".jpg") == 0) {
                count++;
            }
        }
        if (d != NULL) {
            closedir(d);
        }
        ESP_LOGI(TAG, "sd cache: %d photos in %s", count, dir);
    } else {
        ESP_LOGI(TAG, "sd cache: no microSD");
    }
    s_sd_count = count;
    xSemaphoreGive(s_sd_lock);
    sd_leave();
}

/* Load <id>.jpg from the card. NULL on a miss; a corrupt file is deleted. */
static uint8_t *sd_cache_load(const char *id, size_t *len)
{
    char path[SD_PATH_MAX + ID_MAX + 8];
    sd_enter();
    xSemaphoreTake(s_sd_lock, portMAX_DELAY);
    uint8_t *buf = NULL;
    if (sd_cache_path(id, ".jpg", path, sizeof(path))) {
        buf = sd_read_file(path, JPEG_MAX, len);
        if (buf != NULL && (*len < 4 || buf[0] != 0xff || buf[1] != 0xd8)) {
            ESP_LOGW(TAG, "sd cache: %s is not a JPEG, deleting it", id);
            free(buf);
            buf = NULL;
            if (unlink(path) == 0 && s_sd_count > 0) {
                s_sd_count--;
            }
        } else if (buf == NULL) {
            struct stat st;
            if (stat(path, &st) == 0) { /* present but empty or unreadable */
                ESP_LOGW(TAG, "sd cache: cannot use %s, deleting it", id);
                if (unlink(path) == 0 && s_sd_count > 0) {
                    s_sd_count--;
                }
            }
        }
    }
    xSemaphoreGive(s_sd_lock);
    sd_leave();
    return buf;
}

static void sd_cache_save(const char *id, const uint8_t *jpeg, size_t len)
{
    char dir[SD_PATH_MAX], path[SD_PATH_MAX + ID_MAX + 8];
    struct stat st;
    sd_enter();
    xSemaphoreTake(s_sd_lock, portMAX_DELAY);
    if (sd_cache_dir(dir, sizeof(dir)) && sd_cache_path(id, ".jpg", path, sizeof(path))) {
        char name[ID_MAX + 8];
        snprintf(name, sizeof(name), "%s.jpg", id);
        if (stat(path, &st) == 0) {
            /* Already on the card: never rewrite it (saves flash wear). */
        } else if (sd_write_atomic(dir, name, jpeg, len)) {
            s_sd_count++;
            ESP_LOGI(TAG, "sd cache saved: %s (%u bytes)", name, (unsigned)len);
        } else {
            ESP_LOGW(TAG, "sd cache: cannot save %s (card full, removed or read-only?)", id);
        }
    }
    xSemaphoreGive(s_sd_lock);
    sd_leave();
}

/* True when <id>.jpg is on the card. */
static bool sd_cache_has(const char *id)
{
    char path[SD_PATH_MAX + ID_MAX + 8];
    struct stat st;
    bool has = false;
    sd_enter();
    xSemaphoreTake(s_sd_lock, portMAX_DELAY);
    if (sd_cache_path(id, ".jpg", path, sizeof(path))) {
        has = stat(path, &st) == 0;
    }
    xSemaphoreGive(s_sd_lock);
    sd_leave();
    return has;
}

static void sd_index_save(const uint8_t *body, size_t len)
{
    char dir[SD_PATH_MAX];
    sd_enter();
    xSemaphoreTake(s_sd_lock, portMAX_DELAY);
    if (sd_cache_dir(dir, sizeof(dir)) && !sd_write_atomic(dir, "index.json", body, len)) {
        ESP_LOGW(TAG, "sd cache: cannot save index.json");
    }
    xSemaphoreGive(s_sd_lock);
    sd_leave();
}

static bool id_in_list(const entry_t *list, int n, const char *id)
{
    for (int i = 0; i < n; ++i) {
        if (strcmp(list[i].id, id) == 0) {
            return true;
        }
    }
    return false;
}

/* Delete cached photos whose ID is not in list (and stale *.tmp files).
 * Photos still saved without ".jpg" are migrated when listed, deleted when
 * not. */
static void sd_cache_prune(const entry_t *list, int n)
{
    char dir[SD_PATH_MAX];
    sd_enter();
    xSemaphoreTake(s_sd_lock, portMAX_DELAY);
    if (sd_cache_dir(dir, sizeof(dir))) {
        sd_cache_migrate(dir); /* the card may have been inserted after startup */
        DIR *d = opendir(dir);
        int pruned = 0, kept = 0;
        struct dirent *e;
        while (d != NULL && (e = readdir(d)) != NULL) {
            const char *name = e->d_name;
            size_t l = strlen(name);
            bool tmp = l > 4 && strcasecmp(name + l - 4, ".tmp") == 0;
            bool jpg = l > 4 && strcasecmp(name + l - 4, ".jpg") == 0;
            bool bare = !tmp && !jpg && hex16_name(name);
            if (name[0] == '.' || (!tmp && !jpg && !bare)) {
                continue;
            }
            bool drop = tmp;
            char path[SD_PATH_MAX + 300];
            snprintf(path, sizeof(path), "%s/%s", dir, name);
            if (jpg || bare) {
                char id[ID_MAX + 8] = "";
                size_t il = bare ? l : l - 4;
                if (il < sizeof(id)) {
                    memcpy(id, name, il);
                    id[il] = 0;
                }
                bool listed = id_in_list(list, n, id);
                drop = !listed;
                if (bare && listed) {
                    char dst[SD_PATH_MAX + 300];
                    struct stat st;
                    snprintf(dst, sizeof(dst), "%s/%s.jpg", dir, id);
                    if (stat(dst, &st) == 0 || rename(path, dst) != 0) {
                        drop = true; /* duplicate, or cannot rename */
                    } else {
                        kept++; /* now <id>.jpg */
                        continue;
                    }
                }
            }
            if (drop) {
                if (unlink(path) == 0 && jpg) {
                    pruned++;
                }
            } else {
                kept++;
            }
        }
        if (d != NULL) {
            closedir(d);
        }
        s_sd_count = kept;
        ESP_LOGI(TAG, "sd cache pruned %d removed, %d kept", pruned, kept);
    }
    xSemaphoreGive(s_sd_lock);
    sd_leave();
}

/* Drop RAM slots whose photo galah no longer lists. The slot handed to the
 * UI last (s_cur_id) is kept until the UI has moved on, so the buffer it may
 * still be decoding is never freed under it. Caller holds s_lock. */
/* Photos already in the RAM cache keep the caption sidecar copied when they were
 * loaded. After a fresh photos.json, copy each still-listed photo's current
 * caption from the new list, so a label, description or sender edited in galah
 * shows the next time the photo is drawn, without a reboot or cache eviction.
 * Caller holds s_lock. */
static void refresh_cached_captions(void)
{
    for (int i = 0; i < CACHE_N; ++i) {
        if (s_cache[i].jpeg == NULL) {
            continue;
        }
        int idx = find_entry(s_cache[i].id);
        if (idx >= 0 && strcmp(s_cache[i].caption, s_list[idx].json) != 0) {
            snprintf(s_cache[i].caption, sizeof(s_cache[i].caption), "%s", s_list[idx].json);
        }
    }
}

static bool drop_unlisted_slots(void)
{
    bool cur_gone = false;
    for (int i = 0; i < CACHE_N; ++i) {
        if (s_cache[i].jpeg == NULL || find_entry(s_cache[i].id) >= 0) {
            continue;
        }
        if (s_cur_id[0] && strcmp(s_cache[i].id, s_cur_id) == 0) {
            cur_gone = true;
            continue;
        }
        free(s_cache[i].jpeg);
        memset(&s_cache[i], 0, sizeof(s_cache[i]));
    }
    if (s_pending_valid && find_entry(s_pending_id) < 0) {
        s_pending_valid = false;
    }
    if (cur_gone || (s_list_n == 0 && s_cur_id[0])) {
        s_rotate = true; /* move on at once */
        s_rotate_why = "list-drop";
    }
    return cur_gone;
}

void photo_galah_cache_stats(bool *sd_ready, int *sd_count)
{
    bool ready = photo_sd_mounted() && !s_sd_paused;
    if (sd_ready != NULL) {
        *sd_ready = ready;
    }
    if (sd_count != NULL) {
        int n = 0;
        if (ready && s_sd_lock != NULL && xSemaphoreTake(s_sd_lock, pdMS_TO_TICKS(50)) == pdTRUE) {
            n = s_sd_count;
            xSemaphoreGive(s_sd_lock);
        }
        *sd_count = n;
    }
}

/* Parse a photos.json body (from galah, or the saved index.json on the card)
 * and make it the list. from_sd: loaded from the card at startup. */
static bool apply_list(uint8_t *body, bool from_sd)
{
    cJSON *root = cJSON_Parse((char *)body);
    if (root == NULL) {
        free(body);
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
    bool empty = cJSON_IsArray(photos) && cJSON_GetArraySize(photos) == 0;
    cJSON_Delete(root);
    if (count == 0 && !empty) {
        free(list);
        free(body);
        ESP_LOGW(TAG, "photos.json: no photos for this frame");
        return false;
    }
    if (count == 0) {
        free(list);
        list = NULL; /* galah lists no photos (all hidden): show the fallback sources */
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    entry_t *old = s_list;
    s_list = list;
    s_list_n = count;
    bool cur_gone = drop_unlisted_slots();
    refresh_cached_captions();
    bool cur_gone_empty = s_list_n == 0 && s_cur_id[0];
    xSemaphoreGive(s_lock);
    free(old);
    if (from_sd) {
        ESP_LOGI(TAG, "sd cache: index.json has %d photos, %d tagged with condition/daypart (offline until galah answers)",
                 count, tagged);
    } else {
        ESP_LOGI(TAG, "photos.json: %d photos, %d tagged with condition/daypart", count, tagged);
        sd_index_save(body, strlen((char *)body));
        sd_cache_prune(list, count);
    }
    free(body);
    if (cur_gone || cur_gone_empty) {
        photo_sources_changed();
    }
    return true;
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
    return apply_list(body, false);
}

/* Startup: use the photos.json saved on the card, so cached photos show
 * before Wi-Fi is up or while galah cannot be reached. */
static bool load_saved_index(void)
{
    char path[SD_PATH_MAX + ID_MAX + 8];
    size_t len = 0;
    uint8_t *body = NULL;
    sd_enter();
    xSemaphoreTake(s_sd_lock, portMAX_DELAY);
    if (sd_cache_path("index", ".json", path, sizeof(path))) {
        body = sd_read_file(path, LIST_MAX, &len);
    }
    xSemaphoreGive(s_sd_lock);
    sd_leave();
    if (body == NULL) {
        return false;
    }
    return apply_list(body, true);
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

/* Photos the offline panel could not get (not in RAM, not on the card):
 * skipped until galah answers again, so the others still rotate. Task only. */
#define SKIP_MAX MAX_LIST

static bool offline_skipped(const char *id)
{
    for (int i = 0; i < s_skip_n; ++i) {
        if (strcmp(s_skip[i], id) == 0) {
            return true;
        }
    }
    return false;
}

static void skip_offline(const char *id)
{
    if (s_skip == NULL) {
        s_skip = ps_alloc(SKIP_MAX * ID_MAX);
    }
    if (s_skip != NULL && s_skip_n < SKIP_MAX && !offline_skipped(id)) {
        snprintf(s_skip[s_skip_n++], ID_MAX, "%s", id);
    }
}

/* The galah task runs alone on the card apart from this lock, which also
 * keeps the UI's status read consistent. */


static bool unavailable(const char *id)
{
    return recently_failed(id) || offline_skipped(id);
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

/* RAM prefetch, bounded: only the photo that follows position pos in the
 * bucket (skipping unavailable ones). If it is already in RAM, nothing is
 * fetched. Looking further for any photo missing from RAM would, with more
 * than CACHE_N photos, evict and refetch in an endless circle. Caller holds
 * s_lock. */
static void prefetch_next(const int *bucket, int k, int pos, char *download_id)
{
    for (int j = 1; j < k; ++j) {
        const char *nid = s_list[bucket[(pos + j) % k]].id;
        if (unavailable(nid)) {
            continue;
        }
        if (cache_slot_of(nid) < 0) {
            snprintf(download_id, ID_MAX, "%s", nid);
        }
        return;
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
    const char *why = s_rotate ? s_rotate_why : "list-drop";
    int start = 0; /* bucket position to search from */
    if (tpos < 0) {
        /* Nothing shown yet, or the shown photo is not in this bucket any
         * more (weather or daypart changed, list refreshed): pick at random. */
        change = true;
        if (!(s_rotate && strcmp(s_rotate_why, "list-drop") == 0)) {
            why = s_cur_id[0] ? "list-drop" : "start";
        }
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
            if (unavailable(id)) {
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
            ESP_LOGI(TAG, "photo change (%s): %s -> %s", why, s_cur_id[0] ? s_cur_id : "none", id);
            log_choice(id, level);
            /* Prefetch only the next photo of the bucket for the next rotation. */
            prefetch_next(bucket, k, pick, download_id);
        } else if (prefetch >= 0) {
            snprintf(download_id, ID_MAX, "%s", s_list[bucket[prefetch]].id);
        } else {
            s_rotate = false;
        }
    } else {
        /* Keep showing the target; prefetch the next photo for rotation. */
        if (tpos >= 0 && cache_slot_of(s_list[bucket[tpos]].id) < 0 && !unavailable(s_list[bucket[tpos]].id)) {
            snprintf(download_id, ID_MAX, "%s", s_list[bucket[tpos]].id);
        } else {
            prefetch_next(bucket, k, tpos, download_id);
        }
    }
    free(bucket);
}

/* Download one photo into a free slot, else a slot that is not on screen and
 * was shown least recently. */
static bool download(const char *id)
{
    uint8_t *jpeg = NULL;
    size_t sd_len = 0;
    bool from_sd = false;
    int n;
    jpeg = sd_cache_load(id, &sd_len);
    if (jpeg != NULL) {
        from_sd = true;
        n = (int)sd_len;
        ESP_LOGI(TAG, "sd cache hit: %s (%d bytes)", id, n);
    } else {
        if (!wifi_setup_connected()) {
            skip_offline(id);
            return true; /* offline and not cached: skip it for now */
        }
        char url[280];
        snprintf(url, sizeof(url), "%s/api/v1/photos/%s.jpg?size=%dx%d", s_base, id, PHOTO_W, PHOTO_H);
        n = http_get(url, &jpeg, JPEG_MAX);
    }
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
    ESP_LOGI(TAG, "cached photo %d (%d bytes, %dx%d%s)", slot, n, PHOTO_W, PHOTO_H, from_sd ? ", from SD" : "");
    if (!from_sd) {
        sd_cache_save(id, jpeg, (size_t)n);
    }
    return true;
}

/* Background SD caching: fetch one listed photo that is not yet on the card
 * and store it there, without touching the RAM cache (so the photos on screen
 * and prefetched are never evicted for it). Task only. */
static void sd_fill_one(void)
{
    if (!photo_sd_mounted() || s_sd_paused || !wifi_setup_connected()) {
        return;
    }
    char id[ID_MAX] = "";
    xSemaphoreTake(s_lock, portMAX_DELAY);
    int n = s_list_n;
    xSemaphoreGive(s_lock);
    for (int i = 0; i < n; ++i) {
        char cand[ID_MAX];
        xSemaphoreTake(s_lock, portMAX_DELAY);
        if (i >= s_list_n) {
            xSemaphoreGive(s_lock);
            break;
        }
        snprintf(cand, sizeof(cand), "%s", s_list[i].id);
        bool skip = unavailable(cand) || cache_slot_of(cand) >= 0;
        xSemaphoreGive(s_lock);
        if (skip || sd_cache_has(cand)) {
            continue;
        }
        snprintf(id, sizeof(id), "%s", cand);
        break;
    }
    if (id[0] == 0) {
        return;
    }
    char url[280];
    uint8_t *jpeg = NULL;
    snprintf(url, sizeof(url), "%s/api/v1/photos/%s.jpg?size=%dx%d", s_base, id, PHOTO_W, PHOTO_H);
    int len = http_get(url, &jpeg, JPEG_MAX);
    if (len <= 0) {
        return;
    }
    if (len < 4 || jpeg[0] != 0xff || jpeg[1] != 0xd8) {
        free(jpeg);
        xSemaphoreTake(s_lock, portMAX_DELAY);
        mark_failed(id);
        xSemaphoreGive(s_lock);
        return;
    }
    /* Still listed? A refresh meanwhile may have dropped it. */
    xSemaphoreTake(s_lock, portMAX_DELAY);
    bool listed = find_entry(id) >= 0;
    xSemaphoreGive(s_lock);
    if (listed) {
        sd_cache_save(id, jpeg, (size_t)len);
    }
    free(jpeg);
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
    if (s_list_n == 0) {
        /* galah lists no photos: the microSD or embedded samples. */
        xSemaphoreGive(s_lock);
        if (s_task) {
            xTaskNotifyGive(s_task);
        }
        return false;
    }
    if (slot < 0 && s_cur_id[0]) {
        /* Keep the current photo: either it still suits the request, or the
         * next one is still downloading (no flash of a fallback meanwhile).
         * Also when a refresh hid or removed it: it stays on screen until
         * its replacement is ready. */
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
    bool listed = false;  /* have a list (from galah or the card) */
    bool online = false;  /* have a list from galah since boot */
    bool was_connected = false;
    int64_t last_list = 0;
    sd_cache_scan();
    if (load_saved_index()) {
        listed = true;
        photo_sources_changed();
    }
    for (;;) {
        sd_resave_ram();
        bool connected = wifi_setup_connected() || wifi_setup_wait_connected(listed ? 0 : 5000);
        if (connected && !was_connected) {
            s_skip_n = 0;
        }
        was_connected = connected;
        int64_t now = esp_timer_get_time();
        if (connected && (!online || now - last_list >= (int64_t)REFRESH_MS * 1000)) {
            bool ok = refresh_list();
            last_list = ok ? now : now - (int64_t)(REFRESH_MS - RETRY_MS) * 1000;
            if (ok) {
                online = true;
                listed = true;
                s_skip_n = 0;
            }
        }
        if (!listed) {
            ulTaskNotifyTake(pdTRUE, pdMS_TO_TICKS(connected ? RETRY_MS : POLL_MS));
            continue;
        }
        char dl[ID_MAX];
        bool notify = false;
        xSemaphoreTake(s_lock, portMAX_DELAY);
        if (s_cur_id[0] && !s_pending_valid && !s_rotate &&
            esp_timer_get_time() - s_cur_at >= (int64_t)s_rotate_ms * 1000) {
            s_rotate = true; /* rotate within the bucket (every minute; the frame's slide time on the 10.1") */
            s_rotate_why = "timer";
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
        if (net_ok && dl[0] == 0) {
            /* Nothing needed for the screen: cache at most one more photo on
             * the card per poll cycle. Stops once every listed photo is there. */
            sd_fill_one();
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
        s_rotate_why = "tap";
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
    s_sd_lock = xSemaphoreCreateMutex();
    s_sd_gate = xSemaphoreCreateMutex();
    galah_on_token_change(token_changed);
    if (s_lock == NULL || s_sd_lock == NULL || s_sd_gate == NULL || xTaskCreate(galah_task, "photo_galah", 8192, NULL, 3, &s_task) != pdPASS) {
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

void photo_galah_sd_pause(void)
{
    if (s_sd_gate != NULL) {
        xSemaphoreTake(s_sd_gate, portMAX_DELAY); /* waits for a card access in progress */
    }
    s_sd_paused = true;
}

void photo_galah_sd_resume(bool formatted)
{
    if (formatted) {
        if (s_sd_lock != NULL) {
            xSemaphoreTake(s_sd_lock, portMAX_DELAY);
        }
        s_sd_dir_ok = false;
        s_sd_count = 0;
        s_sd_resave = true;
        if (s_sd_lock != NULL) {
            xSemaphoreGive(s_sd_lock);
        }
    }
    s_sd_paused = false;
    if (s_sd_gate != NULL) {
        xSemaphoreGive(s_sd_gate);
    }
    if (s_task != NULL) {
        xTaskNotifyGive(s_task);
    }
}

/* After a format: put the photos kept in RAM back on the empty card. */
static void sd_resave_ram(void)
{
    if (!s_sd_resave) {
        return;
    }
    s_sd_resave = false;
    if (!photo_sd_mounted()) {
        return;
    }
    for (int i = 0; i < CACHE_N; ++i) {
        xSemaphoreTake(s_lock, portMAX_DELAY);
        uint8_t *copy = NULL;
        size_t len = 0;
        char id[ID_MAX] = "";
        if (s_cache[i].jpeg != NULL) {
            len = s_cache[i].len;
            copy = ps_alloc(len);
            if (copy != NULL) {
                memcpy(copy, s_cache[i].jpeg, len);
                snprintf(id, sizeof(id), "%s", s_cache[i].id);
            }
        }
        xSemaphoreGive(s_lock);
        if (copy != NULL) {
            sd_cache_save(id, copy, len);
            free(copy);
        }
    }
    sd_cache_scan();
}
