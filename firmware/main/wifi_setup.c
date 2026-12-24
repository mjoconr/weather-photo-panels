#include "wifi_setup.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "esp_event.h"
#include "esp_log.h"
#include "esp_mac.h"
#include "esp_netif.h"
#include "esp_random.h"
#include "esp_timer.h"
#include "esp_wifi.h"
#include "freertos/FreeRTOS.h"
#include "freertos/event_groups.h"
#include "freertos/queue.h"
#include "freertos/semphr.h"
#include "freertos/task.h"
#include "nvs.h"
#include "nvs_flash.h"
#include "sdkconfig.h"
#include "wifi_portal.h"

#if __has_include("wifi_secret.h")
#include "wifi_secret.h"
#endif

/* Compatibility: older private wifi_secret.h files used the PINEVIEW_WIFI_*
 * names. Honour them when the new names are not defined. */
#if !defined(WEATHER_PANEL_WIFI_SSID) && defined(PINEVIEW_WIFI_SSID)
#define WEATHER_PANEL_WIFI_SSID PINEVIEW_WIFI_SSID
#endif
#if !defined(WEATHER_PANEL_WIFI_PASSWORD) && defined(PINEVIEW_WIFI_PASSWORD)
#define WEATHER_PANEL_WIFI_PASSWORD PINEVIEW_WIFI_PASSWORD
#endif
#ifndef WEATHER_PANEL_WIFI_SSID
#define WEATHER_PANEL_WIFI_SSID ""
#endif
#ifndef WEATHER_PANEL_WIFI_PASSWORD
#define WEATHER_PANEL_WIFI_PASSWORD ""
#endif
#ifndef WEATHER_BOARD_ID
#define WEATHER_BOARD_ID "weather-panel"
#endif

#ifndef CONFIG_WEATHER_WIFI_SETUP_BOOT_TIMEOUT_S
#define CONFIG_WEATHER_WIFI_SETUP_BOOT_TIMEOUT_S 60
#endif
#ifndef CONFIG_WEATHER_WIFI_SETUP_IDLE_TIMEOUT_S
#define CONFIG_WEATHER_WIFI_SETUP_IDLE_TIMEOUT_S 600
#endif

static const char *TAG = "wifi_setup";

/* NVS namespace holding the saved Wi-Fi credentials (keys "ssid", "pass").
 * Earlier builds used "pineview"; credentials stored there are copied to
 * "wxpanel" once, so an already-provisioned panel keeps its Wi-Fi.
 *
 * Key "seed" holds a hash of the compile-time credentials that were last
 * copied in. Compile-time credentials (wifi_secret.h) are a seed, not an
 * override: they are written to NVS only when this build's credentials
 * differ from the ones seeded before (first boot, or a reflash with a changed
 * wifi_secret.h). A plain reboot therefore never undoes a network chosen on
 * the phone, and "Forget Wi-Fi" stays forgotten. */
#define WIFI_NVS_NAMESPACE "wxpanel"
#define WIFI_NVS_NAMESPACE_LEGACY "pineview"

#define BIT_GOT_IP BIT0
#define BIT_STA_FAIL BIT1

#define TEST_TIMEOUT_MS 25000
#define TEST_ATTEMPTS 3
#define OK_CLOSE_MS 8000
#define RETRY_MS 3000          /* normal reconnect delay */
#define RETRY_PORTAL_MS 20000  /* while the hotspot is up and empty */
#define RETRY_PHONE_MS 60000   /* while a phone is on the hotspot */
#define SCAN_MAX 24

typedef enum {
    CMD_OPEN,
    CMD_CLOSE,
    CMD_FORGET,
    CMD_TEST,
} cmd_kind_t;

typedef struct {
    cmd_kind_t kind;
    char ssid[33];
    char pass[65];
} cmd_t;

static EventGroupHandle_t s_ev;
static SemaphoreHandle_t s_lock;
static SemaphoreHandle_t s_scan_lock;
static QueueHandle_t s_cmd;
static esp_netif_t *s_sta_netif;
static __attribute__((unused)) esp_netif_t *s_ap_netif;
static wifi_setup_status_t s_st;
static uint32_t s_seq;
static bool s_started;

/* Owned by the setup task, read by the event handler. */
static volatile bool s_testing;
static volatile bool s_in_flight;
static volatile int64_t s_next_try;
static volatile uint8_t s_last_reason;
static volatile int s_clients;

static char s_ssid[33];
static char s_pass[65];
static bool s_have_creds;
static int64_t s_portal_until; /* 0 = no limit */
static int64_t s_close_at;     /* after success */
static int64_t s_flight_since;

static __attribute__((unused)) wifi_ap_record_t s_scan[SCAN_MAX];
static __attribute__((unused)) int s_scan_count;
static __attribute__((unused)) int64_t s_scan_at;

static int64_t now_ms(void)
{
    return esp_timer_get_time() / 1000;
}

static void say(wifi_setup_phase_t phase, const char *fmt, const char *ssid)
{
    char text[96];
    snprintf(text, sizeof(text), fmt, ssid ? ssid : "");
    xSemaphoreTake(s_lock, portMAX_DELAY);
    s_st.phase = phase;
    snprintf(s_st.message, sizeof(s_st.message), "%s", text);
    s_seq++;
    xSemaphoreGive(s_lock);
    ESP_LOGI(TAG, "%s", text);
}

static void sync_status(void)
{
    xSemaphoreTake(s_lock, portMAX_DELAY);
    s_st.sta_connected = (xEventGroupGetBits(s_ev) & BIT_GOT_IP) != 0;
    s_st.has_credentials = s_have_creds;
    snprintf(s_st.sta_ssid, sizeof(s_st.sta_ssid), "%s", s_have_creds ? s_ssid : "");
    s_st.ap_clients = s_clients;
    int left = 0;
    if (s_st.portal && s_portal_until != 0) {
        int64_t ms = s_portal_until - now_ms();
        left = ms > 0 ? (int)((ms + 999) / 1000) : 0;
    }
    s_st.seconds_left = left;
    s_seq++;
    xSemaphoreGive(s_lock);
}

/* ---- credentials ------------------------------------------------------ */

static bool nvs_read_creds(const char *ns, char *ssid, size_t ssid_len, char *pass, size_t pass_len)
{
    ssid[0] = '\0';
    pass[0] = '\0';
    nvs_handle_t handle;
    if (nvs_open(ns, NVS_READONLY, &handle) != ESP_OK) {
        return false;
    }
    size_t n = ssid_len;
    esp_err_t err = nvs_get_str(handle, "ssid", ssid, &n);
    n = pass_len;
    if (err == ESP_OK && nvs_get_str(handle, "pass", pass, &n) != ESP_OK) {
        pass[0] = '\0';
    }
    nvs_close(handle);
    if (err != ESP_OK) {
        ssid[0] = '\0';
    }
    return err == ESP_OK && ssid[0] != '\0';
}

static void nvs_write_creds(const char *ssid, const char *pass)
{
    nvs_handle_t handle;
    if (nvs_open(WIFI_NVS_NAMESPACE, NVS_READWRITE, &handle) == ESP_OK) {
        nvs_set_str(handle, "ssid", ssid);
        nvs_set_str(handle, "pass", pass);
        nvs_commit(handle);
        nvs_close(handle);
    }
}

static void nvs_erase_creds(void)
{
    nvs_handle_t handle;
    if (nvs_open(WIFI_NVS_NAMESPACE, NVS_READWRITE, &handle) == ESP_OK) {
        nvs_erase_key(handle, "ssid");
        nvs_erase_key(handle, "pass");
        nvs_commit(handle);
        nvs_close(handle);
    }
    /* Do not let the legacy copy bring it back. */
    if (nvs_open(WIFI_NVS_NAMESPACE_LEGACY, NVS_READWRITE, &handle) == ESP_OK) {
        nvs_erase_key(handle, "ssid");
        nvs_erase_key(handle, "pass");
        nvs_commit(handle);
        nvs_close(handle);
    }
}

static uint32_t seed_hash(const char *ssid, const char *pass)
{
    uint32_t h = 2166136261u; /* FNV-1a */
    for (const char *p = ssid; *p; p++) {
        h = (h ^ (uint8_t)*p) * 16777619u;
    }
    h = (h ^ 0xffu) * 16777619u;
    for (const char *p = pass; *p; p++) {
        h = (h ^ (uint8_t)*p) * 16777619u;
    }
    return h ? h : 1u;
}

static bool load_credentials(void)
{
    bool have = nvs_read_creds(WIFI_NVS_NAMESPACE, s_ssid, sizeof(s_ssid), s_pass, sizeof(s_pass));
    if (!have && nvs_read_creds(WIFI_NVS_NAMESPACE_LEGACY, s_ssid, sizeof(s_ssid), s_pass, sizeof(s_pass))) {
        nvs_write_creds(s_ssid, s_pass);
        ESP_LOGI(TAG, "migrated saved Wi-Fi credentials to NVS namespace %s", WIFI_NVS_NAMESPACE);
        have = true;
    }

    const char *seed_ssid = WEATHER_PANEL_WIFI_SSID;
    const char *seed_pass = WEATHER_PANEL_WIFI_PASSWORD;
    if (seed_ssid[0] != '\0') {
        uint32_t hash = seed_hash(seed_ssid, seed_pass);
        uint32_t seen = 0;
        nvs_handle_t handle;
        if (nvs_open(WIFI_NVS_NAMESPACE, NVS_READWRITE, &handle) == ESP_OK) {
            if (nvs_get_u32(handle, "seed", &seen) != ESP_OK) {
                seen = 0;
            }
            if (seen != hash) {
                nvs_set_str(handle, "ssid", seed_ssid);
                nvs_set_str(handle, "pass", seed_pass);
                nvs_set_u32(handle, "seed", hash);
                nvs_commit(handle);
                snprintf(s_ssid, sizeof(s_ssid), "%s", seed_ssid);
                snprintf(s_pass, sizeof(s_pass), "%s", seed_pass);
                have = true;
                ESP_LOGI(TAG, "seeded Wi-Fi credentials from wifi_secret.h (new build credentials)");
            }
            nvs_close(handle);
        }
    }
    return have;
}

/* ---- station ---------------------------------------------------------- */

static void apply_sta(const char *ssid, const char *pass)
{
    wifi_config_t cfg = {0};
    /* A 32-character SSID or 64-character key fills the field with no NUL. */
    memcpy(cfg.sta.ssid, ssid, strnlen(ssid, sizeof(cfg.sta.ssid)));
    memcpy(cfg.sta.password, pass, strnlen(pass, sizeof(cfg.sta.password)));
    cfg.sta.threshold.authmode = pass[0] ? WIFI_AUTH_WPA2_PSK : WIFI_AUTH_OPEN;
    cfg.sta.sae_pwe_h2e = WPA3_SAE_PWE_BOTH;
    cfg.sta.pmf_cfg.capable = true;
    cfg.sta.scan_method = WIFI_ALL_CHANNEL_SCAN;
    cfg.sta.sort_method = WIFI_CONNECT_AP_BY_SIGNAL;
    esp_wifi_set_config(WIFI_IF_STA, &cfg);
}

static void try_connect(void)
{
    s_in_flight = true;
    s_flight_since = now_ms();
    if (esp_wifi_connect() != ESP_OK) {
        s_in_flight = false;
        s_next_try = now_ms() + RETRY_MS;
    }
}

static int64_t retry_delay(void)
{
    if (!s_st.portal) {
        return RETRY_MS;
    }
    return s_clients > 0 ? RETRY_PHONE_MS : RETRY_PORTAL_MS;
}

static void on_event(void *arg, esp_event_base_t base, int32_t id, void *data)
{
    (void)arg;
    if (base == WIFI_EVENT && id == WIFI_EVENT_STA_CONNECTED) {
        esp_wifi_set_ps(WIFI_PS_NONE);
    } else if (base == WIFI_EVENT && id == WIFI_EVENT_STA_DISCONNECTED) {
        const wifi_event_sta_disconnected_t *disc = data;
        s_last_reason = disc ? disc->reason : 0;
        ESP_LOGW(TAG, "disconnected reason %u", s_last_reason);
        xEventGroupClearBits(s_ev, BIT_GOT_IP);
        xEventGroupSetBits(s_ev, BIT_STA_FAIL);
        s_in_flight = false;
        s_next_try = now_ms() + retry_delay();
    } else if (base == WIFI_EVENT && id == WIFI_EVENT_AP_STACONNECTED) {
        s_clients++;
    } else if (base == WIFI_EVENT && id == WIFI_EVENT_AP_STADISCONNECTED) {
        if (s_clients > 0) {
            s_clients--;
        }
    } else if (base == IP_EVENT && id == IP_EVENT_STA_GOT_IP) {
        s_in_flight = false;
        xEventGroupSetBits(s_ev, BIT_GOT_IP);
    }
}

bool wifi_setup_connected(void)
{
    return s_ev != NULL && (xEventGroupGetBits(s_ev) & BIT_GOT_IP) != 0;
}

bool wifi_setup_wait_connected(uint32_t timeout_ms)
{
    if (s_ev == NULL) {
        vTaskDelay(pdMS_TO_TICKS(timeout_ms));
        return false;
    }
    EventBits_t bits = xEventGroupWaitBits(s_ev, BIT_GOT_IP, pdFALSE, pdTRUE, pdMS_TO_TICKS(timeout_ms));
    return (bits & BIT_GOT_IP) != 0;
}

uint32_t wifi_setup_status(wifi_setup_status_t *out)
{
    if (s_lock == NULL) {
        memset(out, 0, sizeof(*out));
        return 0;
    }
    xSemaphoreTake(s_lock, portMAX_DELAY);
    *out = s_st;
    uint32_t seq = s_seq;
    xSemaphoreGive(s_lock);
    return seq;
}

static __attribute__((unused)) void send_cmd(cmd_kind_t kind)
{
    if (s_cmd == NULL) {
        return;
    }
    cmd_t cmd = {.kind = kind};
    xQueueSend(s_cmd, &cmd, 0);
}

#if CONFIG_WEATHER_WIFI_SETUP

bool wifi_setup_supported(void)
{
    return true;
}

void wifi_setup_open(void)
{
    send_cmd(CMD_OPEN);
}

void wifi_setup_close(void)
{
    send_cmd(CMD_CLOSE);
}

void wifi_setup_forget(void)
{
    send_cmd(CMD_FORGET);
}

bool wifi_setup_submit(const char *ssid, const char *pass)
{
    if (s_cmd == NULL || s_testing || ssid == NULL || ssid[0] == '\0' || strlen(ssid) > 32 ||
        pass == NULL || strlen(pass) > 64 || (pass[0] != '\0' && strlen(pass) < 8)) {
        return false;
    }
    cmd_t cmd = {.kind = CMD_TEST};
    snprintf(cmd.ssid, sizeof(cmd.ssid), "%s", ssid);
    snprintf(cmd.pass, sizeof(cmd.pass), "%s", pass);
    bool ok = xQueueSend(s_cmd, &cmd, 0) == pdTRUE;
    memset(&cmd, 0, sizeof(cmd));
    if (ok) {
        xSemaphoreTake(s_lock, portMAX_DELAY);
        s_st.phase = WIFI_SETUP_PHASE_TESTING;
        snprintf(s_st.message, sizeof(s_st.message), "Trying %.60s", ssid);
        s_seq++;
        xSemaphoreGive(s_lock);
    }
    return ok;
}

/* ---- scanning (called from the portal's HTTP task) -------------------- */

static int rssi_cmp(const void *a, const void *b)
{
    return ((const wifi_ap_record_t *)b)->rssi - ((const wifi_ap_record_t *)a)->rssi;
}

static void scan_now(void)
{
    wifi_scan_config_t cfg = {
        .show_hidden = false,
        .scan_type = WIFI_SCAN_TYPE_ACTIVE,
        .scan_time.active.min = 60,
        .scan_time.active.max = 120,
    };
    if (s_testing || s_in_flight || esp_wifi_scan_start(&cfg, true) != ESP_OK) {
        return;
    }
    uint16_t n = 0;
    esp_wifi_scan_get_ap_num(&n);
    wifi_ap_record_t *all = calloc(n ? n : 1, sizeof(wifi_ap_record_t));
    if (all == NULL) {
        esp_wifi_clear_ap_list();
        return;
    }
    if (esp_wifi_scan_get_ap_records(&n, all) != ESP_OK) {
        free(all);
        return;
    }
    qsort(all, n, sizeof(all[0]), rssi_cmp);
    int count = 0;
    for (int i = 0; i < n && count < SCAN_MAX; i++) {
        if (all[i].ssid[0] == '\0') {
            continue;
        }
        bool dup = false;
        for (int j = 0; j < count; j++) {
            if (strcmp((const char *)s_scan[j].ssid, (const char *)all[i].ssid) == 0) {
                dup = true;
                break;
            }
        }
        if (!dup) {
            s_scan[count++] = all[i];
        }
    }
    free(all);
    s_scan_count = count;
    s_scan_at = now_ms();
}

int wifi_setup_scan(wifi_ap_record_t *out, int max, bool *busy)
{
    xSemaphoreTake(s_scan_lock, portMAX_DELAY);
    int64_t before = s_scan_at;
    if (now_ms() - s_scan_at > 8000 || s_scan_count == 0) {
        scan_now();
    }
    if (busy != NULL) {
        *busy = s_scan_at == before && now_ms() - s_scan_at > 8000;
    }
    int n = s_scan_count < max ? s_scan_count : max;
    memcpy(out, s_scan, (size_t)n * sizeof(out[0]));
    xSemaphoreGive(s_scan_lock);
    return n;
}

/* ---- the setup hotspot ------------------------------------------------ */

static void make_ap_password(char *dst, size_t len)
{
    /* No 0/O/1/l/i: it is read off a small screen. 31^8 is about 8.5e11. */
    static const char alphabet[] = "abcdefghjkmnpqrstuvwxyz23456789";
    size_t n = len - 1 < 8 ? len - 1 : 8;
    for (size_t i = 0; i < n; i++) {
        dst[i] = alphabet[esp_random() % (sizeof(alphabet) - 1)];
    }
    dst[n] = '\0';
}

static void portal_open(wifi_setup_why_t why)
{
    if (why == WIFI_SETUP_WHY_REQUESTED) {
        s_portal_until = now_ms() + (int64_t)CONFIG_WEATHER_WIFI_SETUP_IDLE_TIMEOUT_S * 1000;
    } else if (why == WIFI_SETUP_WHY_NO_CREDENTIALS || !s_st.portal) {
        s_portal_until = 0; /* nothing saved: stay up until it works */
    }
    if (s_st.portal) {
        xSemaphoreTake(s_lock, portMAX_DELAY);
        if (why == WIFI_SETUP_WHY_REQUESTED || why == WIFI_SETUP_WHY_NO_CREDENTIALS) {
            s_st.why = why;
        }
        s_seq++;
        xSemaphoreGive(s_lock);
        return;
    }

    uint8_t mac[6] = {0};
    esp_wifi_get_mac(WIFI_IF_STA, mac);
    char ap_ssid[33];
    char ap_pass[16];
    snprintf(ap_ssid, sizeof(ap_ssid), "WeatherPanel-%02X%02X", mac[4], mac[5]);
    make_ap_password(ap_pass, sizeof(ap_pass));

    if (esp_wifi_set_mode(WIFI_MODE_APSTA) != ESP_OK) {
        ESP_LOGE(TAG, "APSTA mode failed; setup hotspot unavailable");
        return;
    }
    wifi_config_t ap = {0};
    ap.ap.ssid_len = (uint8_t)strlen(ap_ssid); /* 17 characters */
    memcpy(ap.ap.ssid, ap_ssid, ap.ap.ssid_len);
    snprintf((char *)ap.ap.password, sizeof(ap.ap.password), "%s", ap_pass);
    ap.ap.authmode = WIFI_AUTH_WPA2_PSK;
    ap.ap.max_connection = 3;
    ap.ap.channel = 1; /* moves to the router's channel whenever the station is connected */
    ap.ap.pmf_cfg.required = false;
    if (esp_wifi_set_config(WIFI_IF_AP, &ap) != ESP_OK) {
        ESP_LOGE(TAG, "AP config failed");
        esp_wifi_set_mode(WIFI_MODE_STA);
        return;
    }

    /* DHCP option 114 (RFC 8910) tells newer phones where the portal is. */
    static const char uri[] = "http://192.168.4.1/";
    esp_netif_dhcps_stop(s_ap_netif);
    esp_netif_dhcps_option(s_ap_netif, ESP_NETIF_OP_SET, ESP_NETIF_CAPTIVEPORTAL_URI, (void *)uri, strlen(uri));
    esp_netif_dhcps_start(s_ap_netif);

    esp_netif_ip_info_t ip = {0};
    esp_netif_get_ip_info(s_ap_netif, &ip);
    char ip_text[16];
    snprintf(ip_text, sizeof(ip_text), IPSTR, IP2STR(&ip.ip));

    xSemaphoreTake(s_lock, portMAX_DELAY);
    s_st.portal = true;
    s_st.why = why;
    s_st.phase = WIFI_SETUP_PHASE_WAITING;
    snprintf(s_st.ap_ssid, sizeof(s_st.ap_ssid), "%s", ap_ssid);
    snprintf(s_st.ap_pass, sizeof(s_st.ap_pass), "%s", ap_pass);
    snprintf(s_st.ap_ip, sizeof(s_st.ap_ip), "%s", ip_text);
    snprintf(s_st.message, sizeof(s_st.message), "Waiting for your phone");
    s_seq++;
    xSemaphoreGive(s_lock);
    s_close_at = 0;

    if (wifi_portal_start(ip.ip.addr) != ESP_OK) {
        ESP_LOGE(TAG, "portal start failed");
    }
    ESP_LOGI(TAG, "setup hotspot %s up (reason %d)", ap_ssid, (int)why);

    xSemaphoreTake(s_scan_lock, portMAX_DELAY);
    scan_now();
    xSemaphoreGive(s_scan_lock);
}

static void portal_close(void)
{
    if (!s_st.portal) {
        return;
    }
    wifi_portal_stop();
    esp_wifi_set_mode(WIFI_MODE_STA);
    s_clients = 0;
    s_portal_until = 0;
    s_close_at = 0;
    xSemaphoreTake(s_lock, portMAX_DELAY);
    s_st.portal = false;
    s_st.why = WIFI_SETUP_WHY_NONE;
    s_st.ap_pass[0] = '\0';
    s_st.message[0] = '\0';
    s_seq++;
    xSemaphoreGive(s_lock);
    ESP_LOGI(TAG, "setup hotspot closed");
}

static const char *reason_text(uint8_t reason)
{
    switch (reason) {
    case WIFI_REASON_AUTH_FAIL:
    case WIFI_REASON_4WAY_HANDSHAKE_TIMEOUT:
    case WIFI_REASON_HANDSHAKE_TIMEOUT:
    case WIFI_REASON_MIC_FAILURE:
        return "Wrong password for %.40s?";
    case WIFI_REASON_NO_AP_FOUND:
        return "Can't see %.40s from here";
    default:
        if (reason >= 210 && reason <= 212) {
            return "%.40s: security not supported";
        }
        return "Couldn't join %.40s";
    }
}

static void run_test(const cmd_t *cmd)
{
    s_testing = true;
    say(WIFI_SETUP_PHASE_TESTING, "Trying %.60s", cmd->ssid);

    esp_wifi_disconnect();
    vTaskDelay(pdMS_TO_TICKS(300));
    apply_sta(cmd->ssid, cmd->pass);

    bool ok = false;
    uint8_t reason = 0;
    int64_t deadline = now_ms() + TEST_TIMEOUT_MS;
    for (int attempt = 0; attempt < TEST_ATTEMPTS && now_ms() < deadline; attempt++) {
        xEventGroupClearBits(s_ev, BIT_GOT_IP | BIT_STA_FAIL);
        s_last_reason = 0;
        if (esp_wifi_connect() != ESP_OK) {
            vTaskDelay(pdMS_TO_TICKS(1000));
            continue;
        }
        int64_t left = deadline - now_ms();
        EventBits_t bits = xEventGroupWaitBits(s_ev, BIT_GOT_IP | BIT_STA_FAIL, pdFALSE, pdFALSE,
                                               pdMS_TO_TICKS(left > 0 ? left : 1));
        if (bits & BIT_GOT_IP) {
            ok = true;
            break;
        }
        reason = s_last_reason;
        if (reason == WIFI_REASON_ASSOC_LEAVE) {
            attempt--; /* our own disconnect arriving late */
        }
        vTaskDelay(pdMS_TO_TICKS(1000));
    }

    if (ok) {
        nvs_write_creds(cmd->ssid, cmd->pass);
        snprintf(s_ssid, sizeof(s_ssid), "%s", cmd->ssid);
        snprintf(s_pass, sizeof(s_pass), "%s", cmd->pass);
        s_have_creds = true;
        s_close_at = now_ms() + OK_CLOSE_MS;
        say(WIFI_SETUP_PHASE_OK, "Connected to %.60s", cmd->ssid);
    } else {
        say(WIFI_SETUP_PHASE_FAILED, reason_text(reason), cmd->ssid);
        esp_wifi_disconnect();
        if (s_have_creds) {
            apply_sta(s_ssid, s_pass);
            s_next_try = now_ms() + 2000;
        }
    }
    s_in_flight = false;
    s_testing = false;
    sync_status();
}

#else /* !CONFIG_WEATHER_WIFI_SETUP */

bool wifi_setup_supported(void)
{
    return false;
}
void wifi_setup_open(void) {}
void wifi_setup_close(void) {}
void wifi_setup_forget(void) {}
bool wifi_setup_submit(const char *ssid, const char *pass)
{
    (void)ssid;
    (void)pass;
    return false;
}
int wifi_setup_scan(wifi_ap_record_t *out, int max, bool *busy)
{
    (void)out;
    (void)max;
    if (busy) {
        *busy = true;
    }
    return 0;
}
static void portal_open(wifi_setup_why_t why)
{
    (void)why;
    if (!s_have_creds) {
        say(WIFI_SETUP_PHASE_WAITING, "Wi-Fi not set%s", "");
    }
}
static void portal_close(void) {}
static void run_test(const cmd_t *cmd)
{
    (void)cmd;
}

#endif

/* ---- the setup task --------------------------------------------------- */

static void setup_task(void *arg)
{
    (void)arg;
    const int64_t boot_deadline = now_ms() + (int64_t)CONFIG_WEATHER_WIFI_SETUP_BOOT_TIMEOUT_S * 1000;
    bool boot_checked = false;

    if (s_have_creds) {
        apply_sta(s_ssid, s_pass);
        try_connect();
    } else {
        ESP_LOGW(TAG, "no Wi-Fi credentials");
        portal_open(WIFI_SETUP_WHY_NO_CREDENTIALS);
    }
    sync_status();

    while (true) {
        cmd_t cmd;
        if (xQueueReceive(s_cmd, &cmd, pdMS_TO_TICKS(500)) == pdTRUE) {
            switch (cmd.kind) {
            case CMD_OPEN:
                portal_open(s_have_creds ? WIFI_SETUP_WHY_REQUESTED : WIFI_SETUP_WHY_NO_CREDENTIALS);
                break;
            case CMD_CLOSE:
                if (s_have_creds) {
                    portal_close();
                }
                break;
            case CMD_FORGET:
                ESP_LOGW(TAG, "forgetting saved Wi-Fi");
                nvs_erase_creds();
                s_have_creds = false;
                memset(s_ssid, 0, sizeof(s_ssid));
                memset(s_pass, 0, sizeof(s_pass));
                esp_wifi_disconnect();
                {
                    wifi_config_t blank = {0};
                    esp_wifi_set_config(WIFI_IF_STA, &blank);
                }
                portal_open(WIFI_SETUP_WHY_NO_CREDENTIALS);
                break;
            case CMD_TEST:
                run_test(&cmd);
                break;
            }
            memset(&cmd, 0, sizeof(cmd));
        }

        int64_t now = now_ms();
        bool connected = wifi_setup_connected();

        if (!boot_checked && now >= boot_deadline) {
            boot_checked = true;
            if (!connected && s_have_creds && !s_st.portal) {
                ESP_LOGW(TAG, "no connection %d s after boot; opening setup", CONFIG_WEATHER_WIFI_SETUP_BOOT_TIMEOUT_S);
                portal_open(WIFI_SETUP_WHY_JOIN_FAILED);
            }
        }

        if (s_st.portal) {
            if (s_close_at != 0 && now >= s_close_at) {
                portal_close();
            } else if (s_st.why == WIFI_SETUP_WHY_JOIN_FAILED && connected && s_close_at == 0 &&
                       s_st.phase != WIFI_SETUP_PHASE_TESTING && s_st.phase != WIFI_SETUP_PHASE_OK) {
                ESP_LOGI(TAG, "saved network is back; closing setup");
                portal_close();
            } else if (s_portal_until != 0 && now >= s_portal_until && s_have_creds &&
                       s_st.phase != WIFI_SETUP_PHASE_TESTING) {
                ESP_LOGI(TAG, "setup timed out");
                portal_close();
            }
        }

        if (s_have_creds && !connected && !s_testing) {
            if (s_in_flight && now - s_flight_since > 30000) {
                s_in_flight = false; /* no event came back; try again */
            }
            if (!s_in_flight && now >= s_next_try) {
                try_connect();
            }
        }
        sync_status();
    }
}

/* DHCP option 12 name the router shows in its lease/clients list. Include the
 * board size and the last three bytes of the base MAC (the same suffix as the
 * galah panel id), so two panels never claim the same name. */
static void set_station_hostname(void)
{
    const char *prefix = "weather-panel";
    if (strcmp(WEATHER_BOARD_ID, "jc1060p470") == 0) {
        prefix = "weather-7in";
    } else if (strcmp(WEATHER_BOARD_ID, "jc8012p4a1") == 0) {
        prefix = "weather-10in";
    } else if (strcmp(WEATHER_BOARD_ID, "jc4827w543") == 0) {
        prefix = "weather-4in";
    }
    uint8_t mac[6] = {0};
    esp_read_mac(mac, ESP_MAC_BASE);
    char name[33];
    snprintf(name, sizeof(name), "%s-%02x%02x%02x", prefix, mac[3], mac[4], mac[5]);
    esp_err_t err = esp_netif_set_hostname(s_sta_netif, name);
    if (err == ESP_OK) {
        ESP_LOGI(TAG, "DHCP hostname %s", name);
    } else {
        ESP_LOGW(TAG, "DHCP hostname %s failed: %s", name, esp_err_to_name(err));
    }
}

void wifi_setup_start(void)
{
    if (s_started) {
        return;
    }
    s_started = true;

    esp_err_t err = nvs_flash_init();
    if (err == ESP_ERR_NVS_NO_FREE_PAGES || err == ESP_ERR_NVS_NEW_VERSION_FOUND) {
        ESP_ERROR_CHECK(nvs_flash_erase());
        ESP_ERROR_CHECK(nvs_flash_init());
    }

    s_lock = xSemaphoreCreateMutex();
    s_scan_lock = xSemaphoreCreateMutex();
    s_ev = xEventGroupCreate();
    s_cmd = xQueueCreate(4, sizeof(cmd_t));
    snprintf(s_st.ap_ip, sizeof(s_st.ap_ip), "192.168.4.1");

    s_have_creds = load_credentials();

    ESP_ERROR_CHECK(esp_netif_init());
    ESP_ERROR_CHECK(esp_event_loop_create_default());
    s_sta_netif = esp_netif_create_default_wifi_sta();
    set_station_hostname();
#if CONFIG_WEATHER_WIFI_SETUP
    s_ap_netif = esp_netif_create_default_wifi_ap();
#endif
    (void)s_sta_netif;

    wifi_init_config_t init = WIFI_INIT_CONFIG_DEFAULT();
    ESP_ERROR_CHECK(esp_wifi_init(&init));
    ESP_ERROR_CHECK(esp_event_handler_instance_register(WIFI_EVENT, ESP_EVENT_ANY_ID, on_event, NULL, NULL));
    ESP_ERROR_CHECK(esp_event_handler_instance_register(IP_EVENT, IP_EVENT_STA_GOT_IP, on_event, NULL, NULL));
    ESP_ERROR_CHECK(esp_wifi_set_storage(WIFI_STORAGE_RAM));
    ESP_ERROR_CHECK(esp_wifi_set_mode(WIFI_MODE_STA));
    ESP_ERROR_CHECK(esp_wifi_start());
    esp_wifi_set_ps(WIFI_PS_NONE);

    if (s_have_creds) {
        ESP_LOGI(TAG, "joining %s", s_ssid);
    }
    const BaseType_t created = xTaskCreate(setup_task, "wifi_setup", 6144, NULL, 5, NULL);
    if (created != pdPASS) {
        ESP_LOGE(TAG, "wifi_setup task create failed");
    }
}
