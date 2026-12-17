/* galah token and phone-scan pairing; see galah_pair.h. */
#include "galah_pair.h"

#include <stdio.h>
#include <string.h>

#include "cJSON.h"
#include "esp_crt_bundle.h"
#include "esp_http_client.h"
#include "esp_log.h"
#include "esp_mac.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "nvs.h"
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
#ifndef WEATHER_BOARD_ID
#error "WEATHER_BOARD_ID is set by main/CMakeLists.txt"
#endif

static const char *TAG = "galah_pair";

#define NVS_NS "galah"
#define NVS_TOKEN "token"
#define TOKEN_MAX 129
#define POLL_MS 4000
#define RETRY_UNREACHABLE_MS 30000
#define RETRY_REJECTED_MS 10000
#define RETRY_EXPIRED_MS 3000
#define PAIRED_SHOW_MS 3000
#define MAX_CBS 4

static SemaphoreHandle_t s_lock;
static TaskHandle_t s_task;
static char s_base[160];
static char s_token[TOKEN_MAX];  /* paired token from NVS ("" = none) */
static bool s_loaded;            /* s_token read from NVS */
static bool s_token_refused;     /* galah answered 401 to it */
static bool s_frame_refused;     /* galah answered 401 to GALAH_FRAME_TOKEN */
static galah_pair_status_t s_st; /* without .token; filled on copy */
static uint32_t s_seq = 1;
static volatile bool s_want;      /* pairing screen wanted */
static volatile bool s_new_code;  /* drop the current code */
static volatile bool s_close_portal;
static void (*s_cbs[MAX_CBS])(void);
static int s_ncbs;

static void lock(void)
{
    if (s_lock != NULL) {
        xSemaphoreTake(s_lock, portMAX_DELAY);
    }
}

static void unlock(void)
{
    if (s_lock != NULL) {
        xSemaphoreGive(s_lock);
    }
}

bool galah_configured(void)
{
    return GALAH_URL[0] != '\0';
}

const char *galah_base_url(void)
{
    if (s_base[0] == '\0' && galah_configured()) {
        snprintf(s_base, sizeof(s_base), "%s", GALAH_URL);
        size_t l = strlen(s_base);
        while (l > 0 && s_base[l - 1] == '/') {
            s_base[--l] = '\0';
        }
    }
    return s_base;
}

static bool token_ok(const char *t);

/* NVS is initialised by wifi_setup's task; read the token once it is. */
static void try_load_locked(void)
{
    nvs_handle_t h;
    esp_err_t err = nvs_open(NVS_NS, NVS_READONLY, &h);
    if (err == ESP_ERR_NVS_NOT_INITIALIZED) {
        return;
    }
    s_loaded = true;
    memset(s_token, 0, sizeof(s_token));
    if (err == ESP_OK) {
        size_t len = sizeof(s_token);
        if (nvs_get_str(h, NVS_TOKEN, s_token, &len) != ESP_OK || !token_ok(s_token)) {
            memset(s_token, 0, sizeof(s_token));
        }
        nvs_close(h);
    }
}

static galah_token_kind_t kind_locked(void)
{
    if (!s_loaded) {
        try_load_locked();
        if (!s_loaded) {
            return GALAH_TOKEN_NONE;
        }
    }
    if (s_token[0] != '\0') {
        return s_token_refused ? GALAH_TOKEN_NONE : GALAH_TOKEN_PANEL;
    }
    if (GALAH_FRAME_TOKEN[0] != '\0' && !s_frame_refused) {
        return GALAH_TOKEN_FRAME;
    }
    return GALAH_TOKEN_NONE;
}

galah_token_kind_t galah_token_kind(void)
{
    lock();
    galah_token_kind_t k = kind_locked();
    unlock();
    return k;
}

bool galah_auth_header(char *out, size_t n)
{
    lock();
    galah_token_kind_t k = kind_locked();
    if (k == GALAH_TOKEN_PANEL) {
        snprintf(out, n, "Bearer %s", s_token);
    } else if (k == GALAH_TOKEN_FRAME) {
        snprintf(out, n, "Bearer %s", GALAH_FRAME_TOKEN);
    } else if (n > 0) {
        out[0] = '\0';
    }
    unlock();
    return k != GALAH_TOKEN_NONE;
}

static void set_status(galah_pair_phase_t phase, const char *code, const char *url, const char *msg)
{
    lock();
    s_st.phase = phase;
    if (code != NULL) {
        snprintf(s_st.user_code, sizeof(s_st.user_code), "%s", code);
    }
    if (url != NULL) {
        snprintf(s_st.approve_url, sizeof(s_st.approve_url), "%s", url);
    }
    snprintf(s_st.message, sizeof(s_st.message), "%s", msg ? msg : "");
    s_seq++;
    unlock();
}

uint32_t galah_pair_status(galah_pair_status_t *out)
{
    lock();
    *out = s_st;
    out->token = kind_locked();
    uint32_t seq = s_seq;
    unlock();
    return seq;
}

static void wake(void)
{
    if (s_task != NULL) {
        xTaskNotifyGive(s_task);
    }
}

void galah_pair_request(bool from_portal)
{
    if (!galah_configured()) {
        return;
    }
    s_close_portal = from_portal;
    s_new_code = true;
    s_want = true;
    if (s_st.phase == GALAH_PAIR_OFF) {
        set_status(GALAH_PAIR_STARTING, "", "", "Getting a code from galah...");
    }
    wake();
}

void galah_pair_cancel(void)
{
    s_want = false;
    wake();
}

void galah_pair_new_code(void)
{
    s_new_code = true;
    wake();
}

void galah_token_refused(void)
{
    lock();
    galah_token_kind_t k = kind_locked();
    if (k == GALAH_TOKEN_PANEL) {
        s_token_refused = true;
    } else if (k == GALAH_TOKEN_FRAME) {
        s_frame_refused = true;
    }
    s_seq++;
    unlock();
    if (k == GALAH_TOKEN_NONE) {
        return; /* already handled */
    }
    ESP_LOGW(TAG, "galah refused the %s token (revoked or replaced?): pairing again",
             k == GALAH_TOKEN_PANEL ? "panel" : "frame");
    galah_pair_request(false);
}

static bool token_ok(const char *t)
{
    size_t n = strlen(t);
    if (n < 16 || n >= TOKEN_MAX) {
        return false;
    }
    for (; *t; ++t) {
        char ch = *t;
        if (!((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '-' || ch == '_' || ch == '.')) {
            return false;
        }
    }
    return true;
}

bool galah_token_save(const char *token)
{
    if (!token_ok(token)) {
        return false;
    }
    nvs_handle_t h;
    bool ok = false;
    if (nvs_open(NVS_NS, NVS_READWRITE, &h) == ESP_OK) {
        ok = nvs_set_str(h, NVS_TOKEN, token) == ESP_OK && nvs_commit(h) == ESP_OK;
        nvs_close(h);
    }
    if (!ok) {
        ESP_LOGE(TAG, "could not save the panel token");
        return false;
    }
    lock();
    snprintf(s_token, sizeof(s_token), "%s", token);
    s_loaded = true;
    s_token_refused = false;
    s_seq++;
    unlock();
    return true;
}

void galah_token_clear(void)
{
    nvs_handle_t h;
    if (nvs_open(NVS_NS, NVS_READWRITE, &h) == ESP_OK) {
        nvs_erase_key(h, NVS_TOKEN);
        nvs_commit(h);
        nvs_close(h);
    }
    lock();
    memset(s_token, 0, sizeof(s_token));
    s_token_refused = false;
    s_seq++;
    unlock();
    ESP_LOGI(TAG, "panel token removed");
}

void galah_on_token_change(void (*cb)(void))
{
    if (cb != NULL && s_ncbs < MAX_CBS) {
        s_cbs[s_ncbs++] = cb;
    }
}

/* ---- HTTP ---- */

/* POST a JSON body to galah. Returns the HTTP status (0 = no answer); resp
 * gets the body. */
static int post_json(const char *path, const char *body, char *resp, size_t resp_n)
{
    char url[224];
    snprintf(url, sizeof(url), "%s%s", galah_base_url(), path);
    esp_http_client_config_t cfg = {
        .url = url,
        .method = HTTP_METHOD_POST,
        .timeout_ms = 15000,
        .crt_bundle_attach = esp_crt_bundle_attach,
    };
    resp[0] = '\0';
    esp_http_client_handle_t c = esp_http_client_init(&cfg);
    if (c == NULL) {
        return 0;
    }
    esp_http_client_set_header(c, "Content-Type", "application/json");
    int status = 0;
    int len = (int)strlen(body);
    if (esp_http_client_open(c, len) == ESP_OK) {
        if (esp_http_client_write(c, body, len) == len) {
            esp_http_client_fetch_headers(c);
            status = esp_http_client_get_status_code(c);
            int got = 0;
            int n;
            while (got < (int)resp_n - 1 && (n = esp_http_client_read(c, resp + got, (int)resp_n - 1 - got)) > 0) {
                got += n;
            }
            resp[got] = '\0';
        }
        esp_http_client_close(c);
    }
    esp_http_client_cleanup(c);
    return status;
}

static const char *json_str(const cJSON *root, const char *key)
{
    const cJSON *v = cJSON_GetObjectItemCaseSensitive(root, key);
    return cJSON_IsString(v) && v->valuestring != NULL ? v->valuestring : "";
}

typedef struct {
    char id[40];
    char secret[TOKEN_MAX];
    char code[16];
    char url[200];
    int expires_s;
} session_t;

static bool url_ok(const char *u)
{
    return strncmp(u, "http://", 7) == 0 || strncmp(u, "https://", 8) == 0;
}

static bool request_code(session_t *s)
{
    uint8_t mac[6] = {0};
    esp_read_mac(mac, ESP_MAC_BASE); /* the same panel id ota.c reports */
    char body[96];
    snprintf(body, sizeof(body), "{\"device\":\"%02x%02x%02x%02x%02x%02x\",\"board\":\"%s\"}", mac[0], mac[1], mac[2],
             mac[3], mac[4], mac[5], WEATHER_BOARD_ID);
    char resp[768];
    int status = post_json("/api/v1/pair/request", body, resp, sizeof(resp));
    bool ok = false;
    if (status == 200) {
        cJSON *root = cJSON_Parse(resp);
        if (root != NULL) {
            snprintf(s->id, sizeof(s->id), "%s", json_str(root, "request_id"));
            snprintf(s->secret, sizeof(s->secret), "%s", json_str(root, "poll_secret"));
            snprintf(s->code, sizeof(s->code), "%s", json_str(root, "user_code"));
            snprintf(s->url, sizeof(s->url), "%s", json_str(root, "approve_url"));
            const cJSON *exp = cJSON_GetObjectItemCaseSensitive(root, "expires_in");
            s->expires_s = cJSON_IsNumber(exp) && exp->valueint > 0 ? exp->valueint : 600;
            ok = s->id[0] && token_ok(s->secret) && s->code[0] && url_ok(s->url);
            cJSON_Delete(root);
        }
    } else {
        ESP_LOGW(TAG, "pairing request: HTTP %d", status);
    }
    memset(resp, 0, sizeof(resp));
    return ok;
}

typedef enum { POLL_ERROR, POLL_PENDING, POLL_APPROVED, POLL_REJECTED, POLL_EXPIRED } poll_t;

static poll_t poll_once(const session_t *s, char *frame, size_t frame_n)
{
    char body[256];
    snprintf(body, sizeof(body), "{\"request_id\":\"%s\",\"poll_secret\":\"%s\"}", s->id, s->secret);
    char resp[512];
    int status = post_json("/api/v1/pair/poll", body, resp, sizeof(resp));
    memset(body, 0, sizeof(body));
    poll_t r = POLL_ERROR;
    if (status == 404) {
        r = POLL_EXPIRED; /* galah no longer knows the request */
    } else if (status == 200) {
        cJSON *root = cJSON_Parse(resp);
        const char *st = root ? json_str(root, "status") : "";
        if (strcmp(st, "pending") == 0) {
            r = POLL_PENDING;
        } else if (strcmp(st, "approved") == 0) {
            snprintf(frame, frame_n, "%s", json_str(root, "frame_name"));
            cJSON *tok = cJSON_GetObjectItemCaseSensitive(root, "token");
            if (cJSON_IsString(tok) && tok->valuestring != NULL && galah_token_save(tok->valuestring)) {
                r = POLL_APPROVED;
            }
            if (cJSON_IsString(tok) && tok->valuestring != NULL) {
                memset(tok->valuestring, 0, strlen(tok->valuestring));
            }
        } else if (strcmp(st, "rejected") == 0) {
            r = POLL_REJECTED;
        } else if (strcmp(st, "expired") == 0) {
            r = POLL_EXPIRED;
        }
        cJSON_Delete(root);
    }
    memset(resp, 0, sizeof(resp));
    return r;
}

/* Sleep up to ms; true when woken early (cancel, new code or a request). */
static bool nap(uint32_t ms)
{
    return ulTaskNotifyTake(pdTRUE, pdMS_TO_TICKS(ms)) > 0;
}

static void finish_off(void)
{
    set_status(GALAH_PAIR_OFF, "", "", "");
}

static bool loaded(void)
{
    lock();
    if (!s_loaded) {
        try_load_locked();
    }
    bool l = s_loaded;
    unlock();
    return l;
}

static void pair_task(void *arg)
{
    (void)arg;
    static session_t s;
    while (!loaded()) {
        vTaskDelay(pdMS_TO_TICKS(500));
    }
    galah_token_kind_t k = galah_token_kind();
    ESP_LOGI(TAG, "galah token: %s", k == GALAH_TOKEN_PANEL ? "this panel's own (paired)"
                                     : k == GALAH_TOKEN_FRAME ? "the shared frame token"
                                                              : "none yet, pairing");
    if (k == GALAH_TOKEN_NONE) {
        galah_pair_request(false);
    }
    for (;;) {
        if (!s_want) {
            if (s_st.phase != GALAH_PAIR_OFF) {
                finish_off();
            }
            nap(portMAX_DELAY);
            continue;
        }
        if (s_close_portal) {
            s_close_portal = false;
            vTaskDelay(pdMS_TO_TICKS(1500)); /* let the hotspot page get its answer */
            wifi_setup_close();
        }
        if (!wifi_setup_connected()) {
            set_status(GALAH_PAIR_STARTING, "", "", "Waiting for Wi-Fi...");
            nap(3000);
            continue;
        }
        s_new_code = false;
        set_status(GALAH_PAIR_STARTING, "", "", "Getting a code from galah...");
        memset(&s, 0, sizeof(s));
        if (!request_code(&s)) {
            set_status(GALAH_PAIR_RETRY, "", "", "Can't reach galah. Trying again in 30 s.");
            nap(RETRY_UNREACHABLE_MS);
            continue;
        }
        ESP_LOGI(TAG, "pairing code %s: waiting for approval in galah", s.code);
        set_status(GALAH_PAIR_WAITING, s.code, s.url, "Waiting for approval...");
        int64_t deadline = esp_timer_get_time() + (int64_t)(s.expires_s + 10) * 1000000;
        for (;;) {
            if (nap(POLL_MS) && (!s_want || s_new_code)) {
                break;
            }
            if (!s_want || s_new_code) {
                break;
            }
            char frame[64] = {0};
            poll_t r = esp_timer_get_time() > deadline ? POLL_EXPIRED : poll_once(&s, frame, sizeof(frame));
            if (r == POLL_APPROVED) {
                char msg[96];
                snprintf(msg, sizeof(msg), "Paired%s%.60s! Loading photos...", frame[0] ? " with " : "", frame);
                ESP_LOGI(TAG, "paired; the panel now uses its own galah token");
                set_status(GALAH_PAIR_PAIRED, "", "", msg);
                for (int i = 0; i < s_ncbs; ++i) {
                    s_cbs[i]();
                }
                vTaskDelay(pdMS_TO_TICKS(PAIRED_SHOW_MS));
                s_want = false;
                break;
            }
            if (r == POLL_REJECTED) {
                set_status(GALAH_PAIR_RETRY, "", "", "Not approved in galah. New code in 10 s...");
                nap(RETRY_REJECTED_MS);
                break;
            }
            if (r == POLL_EXPIRED) {
                set_status(GALAH_PAIR_RETRY, "", "", "Code expired, refreshing...");
                nap(RETRY_EXPIRED_MS);
                break;
            }
            set_status(GALAH_PAIR_WAITING, NULL, NULL,
                       r == POLL_PENDING ? "Waiting for approval..." : "Can't reach galah, still trying...");
        }
        memset(&s, 0, sizeof(s));
    }
}

void galah_pair_start(void)
{
    if (s_lock != NULL) {
        return;
    }
    s_lock = xSemaphoreCreateMutex();
    if (!galah_configured()) {
        ESP_LOGI(TAG, "galah not configured (GALAH_URL in wifi_secret.h)");
        return;
    }
    if (xTaskCreate(pair_task, "galah_pair", 6144, NULL, 2, &s_task) != pdPASS) {
        ESP_LOGE(TAG, "pairing task failed");
    }
}
