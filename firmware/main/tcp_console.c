/* tcp_console.c: LAN-only TCP log and dev console on port 2323 for the P4
 * panels.
 *
 * Channel gate (runtime, fails closed): the listener and any connected client
 * exist only while galah's last successful manifest this panel fetched names
 * the test channel (ota_channel_is_test). A panel on stable, or one that has
 * not yet had a manifest, gets no listener on port 2323. Switching the panel
 * to stable closes the listener at the next successful manifest.
 *
 * Dev-mode gate: the console is compiled in only when WEATHER_DEV_CONSOLE is
 * 1 (the default). Build a stable/family image without it by setting
 * WEATHER_DEV_CONSOLE=0 in the environment, or by changing the default below.
 * On top of that, accept() only allows peers on private or link-local LANs
 * (10/8, 172.16/12, 192.168/16, 169.254/16) or on the panel's own Wi-Fi subnet
 * (covers routed/non-RFC1918 LANs); any other peer is closed at once.
 *
 * Every log line still goes to the USB serial console exactly as before; a
 * copy of the formatted bytes also goes into a 12 KiB ring buffer. The copy
 * never waits on the network: it only takes a critical section for the
 * memcpy, and when the ring is full the oldest bytes are overwritten.
 *
 * One client at a time. A new connection replaces an old one, so a laptop
 * session that dropped without closing never locks out a reconnect. On
 * connect the client gets a one-line banner, then the recent log tail, then
 * live logs (toggle with "log off" / "log on"). Lines typed by the client are
 * commands; see "help". Nothing here prints Wi-Fi credentials or tokens.
 * The 7"-only tuning commands (gain, bl, floor, curve) change RAM only: a
 * reboot returns to the compiled defaults. */
#include "tcp_console.h"

#ifndef WEATHER_DEV_CONSOLE
#define WEATHER_DEV_CONSOLE 1
#endif

#if WEATHER_DEV_CONSOLE

/* The 4.3" P5 and 7" CN3 plugs carry the Galah Universal Sensor PCB
 * (SHT40 / BMP388(TOKMAS) / VEML7700) or the earlier BME280 / VEML6030. */
#if defined(WEATHER_BOARD_JC1060P470) || defined(WEATHER_BOARD_JC4827W543)
#define WEATHER_CONSOLE_SENSORS 1
#endif

#include <ctype.h>
#include <errno.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>

#include "esp_heap_caps.h"
#include "esp_log.h"
#include "esp_log_write.h"
#include "esp_netif.h"
#include "esp_system.h"
#include "esp_timer.h"
#include "esp_wifi.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "lwip/sockets.h"
#include "ota.h"
#ifdef WEATHER_CONSOLE_SENSORS
#include "p4_sensors.h"
#ifdef WEATHER_BOARD_JC1060P470
#include "p4_radar.h"
#endif
#endif
#include "wifi_setup.h"

#define TCP_CONSOLE_PORT 2323
#define RING_SIZE (24 * 1024)
#define TAIL_ON_CONNECT RING_SIZE /* replay the whole ring so boot logs survive */
#define OUT_SIZE 1536              /* pending command replies */
#define LINE_SIZE 160

static const char *TAG = "tcpcon";

#ifdef WEATHER_BOARD_JC1060P470
extern int ui_7in_backlight_pct(void);
extern bool ui_7in_auto_dim_active(void);
extern int ui_7in_backlight_override(void);
extern void ui_7in_set_backlight_override(int pct);
extern int ui_7in_get_floor(void);
extern void ui_7in_set_floor(int pct);
extern void ui_7in_get_curve(float lux[5], int pct[5]);
extern bool ui_7in_set_curve(const float lux[5], const int pct[5]);
extern void ui_7in_reset_curve(void);
extern bool p4_board_touch_ready(void);
#endif

/* ---- log ring ---- */

static portMUX_TYPE s_mux = portMUX_INITIALIZER_UNLOCKED;
static char s_ring[RING_SIZE];
static uint32_t s_head; /* total bytes ever written; index = s_head % RING_SIZE */
static vprintf_like_t s_prev_vprintf;

static void ring_put(const char *p, size_t n)
{
    if (n > RING_SIZE) { /* keep only the newest RING_SIZE bytes */
        p += n - RING_SIZE;
        s_head += (uint32_t)(n - RING_SIZE);
        n = RING_SIZE;
    }
    size_t idx = s_head % RING_SIZE;
    size_t first = RING_SIZE - idx;
    if (first > n) {
        first = n;
    }
    memcpy(s_ring + idx, p, first);
    if (n > first) {
        memcpy(s_ring, p + first, n - first);
    }
    s_head += (uint32_t)n;
}

static int console_vprintf(const char *fmt, va_list ap)
{
    char buf[256];
    va_list copy;
    va_copy(copy, ap);
    int n = vsnprintf(buf, sizeof(buf), fmt, copy);
    va_end(copy);
    if (n > 0) {
        size_t len = (size_t)n < sizeof(buf) ? (size_t)n : sizeof(buf) - 1;
        portENTER_CRITICAL_SAFE(&s_mux);
        ring_put(buf, len);
        portEXIT_CRITICAL_SAFE(&s_mux);
    }
    return s_prev_vprintf ? s_prev_vprintf(fmt, ap) : vprintf(fmt, ap);
}

/* Copies up to max bytes of the ring from absolute position *pos into dst and
 * advances *pos. If the reader fell behind and its bytes were overwritten, it
 * skips to the oldest byte still held. Returns the byte count. */
static size_t ring_read(uint32_t *pos, char *dst, size_t max)
{
    portENTER_CRITICAL_SAFE(&s_mux);
    uint32_t avail = s_head - *pos;
    if (avail > RING_SIZE) {
        *pos = s_head - RING_SIZE;
        avail = RING_SIZE;
    }
    size_t n = avail < max ? avail : max;
    size_t idx = *pos % RING_SIZE;
    size_t first = RING_SIZE - idx;
    if (first > n) {
        first = n;
    }
    memcpy(dst, s_ring + idx, first);
    if (n > first) {
        memcpy(dst + first, s_ring, n - first);
    }
    *pos += (uint32_t)n;
    portEXIT_CRITICAL_SAFE(&s_mux);
    return n;
}

static uint32_t ring_head(void)
{
    portENTER_CRITICAL_SAFE(&s_mux);
    uint32_t h = s_head;
    portEXIT_CRITICAL_SAFE(&s_mux);
    return h;
}

/* ---- client state ---- */

static int s_client = -1;
static char s_out[OUT_SIZE];
static size_t s_out_len;
static uint32_t s_pos; /* next ring byte to send to the client */
static bool s_log_on = true;
static char s_line[LINE_SIZE];
static size_t s_line_len;
static bool s_line_too_long;
static bool s_close_after_flush;
static bool s_reboot_after_flush;

static void queue_text(const char *s)
{
    size_t n = strlen(s);
    if (n > OUT_SIZE - s_out_len) {
        n = OUT_SIZE - s_out_len;
    }
    memcpy(s_out + s_out_len, s, n);
    s_out_len += n;
}

static void queue_fmt(const char *fmt, ...)
{
    char buf[256];
    va_list ap;
    va_start(ap, fmt);
    vsnprintf(buf, sizeof(buf), fmt, ap);
    va_end(ap);
    queue_text(buf);
}

static void close_client(void)
{
    if (s_client >= 0) {
        close(s_client);
    }
    s_client = -1;
    s_out_len = 0;
    s_line_len = 0;
    s_line_too_long = false;
    s_close_after_flush = false;
    s_reboot_after_flush = false;
}

static void set_nonblock(int fd)
{
    int fl = fcntl(fd, F_GETFL, 0);
    if (fl >= 0) {
        fcntl(fd, F_SETFL, fl | O_NONBLOCK);
    }
}

static bool peer_is_lan(const struct sockaddr_in *peer)
{
    uint32_t a = ntohl(peer->sin_addr.s_addr);
    if ((a >> 24) == 10 || (a >> 20) == 0xAC1 || (a >> 16) == 0xC0A8 || (a >> 16) == 0xA9FE) {
        return true;
    }
    /* Some LANs use routed/non-RFC1918 (public) addresses, so also allow
     * any peer on the panel's own Wi-Fi subnet. */
    esp_netif_t *sta = esp_netif_get_handle_from_ifkey("WIFI_STA_DEF");
    esp_netif_ip_info_t info;
    if (sta && esp_netif_get_ip_info(sta, &info) == ESP_OK && info.netmask.addr != 0) {
        uint32_t mask = ntohl(info.netmask.addr);
        return (a & mask) == (ntohl(info.ip.addr) & mask);
    }
    return false;
}

/* ---- commands ---- */

#ifdef WEATHER_CONSOLE_SENSORS
static void cmd_sensors(void)
{
    float t, h, p, lux;
    uint16_t raw;
    char gain[8];
    int it_ms;
    bool any = false;
    if (p4_sensors_has_bme280()) {
        any = true;
        if (p4_sensors_get_bme280(&t, &h, &p)) {
            queue_fmt("bme280: %.2f C, %.1f %%RH, %.2f hPa\r\n", t, h, p);
        } else {
            queue_text("bme280: absent/stale\r\n");
        }
    }
    if (p4_sensors_has_sht40()) {
        any = true;
        if (p4_sensors_get_sht40(&t, &h)) {
            queue_fmt("sht40: %.2f C, %.1f %%RH\r\n", t, h);
        } else {
            queue_text("sht40: absent/stale\r\n");
        }
    }
    if (p4_sensors_has_bmp388()) {
        any = true;
        if (p4_sensors_get_bmp388(&t, &p)) {
            queue_fmt("bmp388: %.2f C, %.2f hPa\r\n", t, p);
        } else {
            queue_text("bmp388: absent/stale\r\n");
        }
    }
    if (p4_sensors_has_light()) {
        any = true;
        const char *ln = p4_sensors_light_name();
        if (p4_sensors_get_veml6030_raw(&raw, &lux)) {
            p4_sensors_get_veml6030_config(gain, sizeof(gain), &it_ms);
            queue_fmt("%s: raw %u, %.2f lux, gain %s, IT %d ms\r\n", ln, raw, lux, gain, it_ms);
        } else if (p4_sensors_get_veml6030_config(gain, sizeof(gain), &it_ms)) {
            queue_fmt("%s: absent/stale, gain %s, IT %d ms\r\n", ln, gain, it_ms);
        } else {
            queue_fmt("%s: absent/stale\r\n", ln);
        }
    }
#ifdef WEATHER_BOARD_JC1060P470
    p4_radar_reading_t rr;
    if (p4_radar_get(&rr)) {
        any = true;
        queue_fmt("radar: state %u, moving %u cm (%u%%), static %u cm (%u%%), detect %u cm\r\n",
                  rr.state, rr.moving_cm, rr.moving_energy, rr.static_cm, rr.static_energy, rr.detect_cm);
    } else {
        any = true;
        queue_text("radar: no frames (LD2410B on UART1 GPIO26/27)\r\n");
    }
#endif
    if (!any) {
        queue_text("no sensors fitted\r\n");
    }
#ifdef WEATHER_BOARD_JC1060P470
    int bl = ui_7in_backlight_pct();
    int ovr = ui_7in_backlight_override();
    char extra[40] = "";
    if (ovr >= 0) {
        snprintf(extra, sizeof(extra), ", manual override %d %%", ovr);
    }
    if (bl < 0) {
        queue_fmt("backlight: not set yet, auto-dim %s%s\r\n", ui_7in_auto_dim_active() ? "on" : "off", extra);
    } else {
        queue_fmt("backlight: %d %%, auto-dim %s%s\r\n", bl, ui_7in_auto_dim_active() ? "on" : "off", extra);
    }
#endif
}
#endif /* WEATHER_CONSOLE_SENSORS */

static void cmd_status(void)
{
    char ip[16] = "none";
    int rssi = 0;
    bool have_rssi = false;
    esp_netif_t *sta = esp_netif_get_handle_from_ifkey("WIFI_STA_DEF");
    esp_netif_ip_info_t info;
    if (sta && wifi_setup_connected() && esp_netif_get_ip_info(sta, &info) == ESP_OK) {
        snprintf(ip, sizeof(ip), IPSTR, IP2STR(&info.ip));
    }
    wifi_ap_record_t ap;
    if (wifi_setup_connected() && esp_wifi_sta_get_ap_info(&ap) == ESP_OK) {
        rssi = ap.rssi;
        have_rssi = true;
    }
    const char *rst = "other";
    switch (esp_reset_reason()) {
    case ESP_RST_POWERON: rst = "power-on"; break;
    case ESP_RST_SW: rst = "software"; break;
    case ESP_RST_PANIC: rst = "panic"; break;
    case ESP_RST_INT_WDT: rst = "int-wdt"; break;
    case ESP_RST_TASK_WDT: rst = "task-wdt"; break;
    case ESP_RST_WDT: rst = "wdt"; break;
    case ESP_RST_BROWNOUT: rst = "brownout"; break;
    case ESP_RST_DEEPSLEEP: rst = "deepsleep"; break;
    default: break;
    }
    queue_fmt("firmware: %s\r\n", ota_version());
#ifdef WEATHER_BOARD_JC1060P470
    queue_fmt("touch: %s\r\n", p4_board_touch_ready() ? "ready" : "not ready");
#endif
    queue_fmt("reset: %s\r\n", rst);
    if (have_rssi) {
        queue_fmt("wifi: ip %s, rssi %d dBm\r\n", ip, rssi);
    } else {
        queue_fmt("wifi: ip %s, rssi n/a\r\n", ip);
    }
    int64_t up = esp_timer_get_time() / 1000000;
    queue_fmt("uptime: %lld s (%lld:%02lld:%02lld)\r\n", (long long)up, (long long)(up / 3600),
              (long long)(up / 60 % 60), (long long)(up % 60));
    queue_fmt("heap: internal %u free (min %u), psram %u free\r\n",
              (unsigned)heap_caps_get_free_size(MALLOC_CAP_INTERNAL),
              (unsigned)heap_caps_get_minimum_free_size(MALLOC_CAP_INTERNAL),
              (unsigned)heap_caps_get_free_size(MALLOC_CAP_SPIRAM));
}

#ifdef WEATHER_BOARD_JC1060P470
static void cmd_curve_print(void)
{
    float lux[5];
    int pct[5];
    ui_7in_get_curve(lux, pct);
    queue_text("curve:");
    for (int i = 0; i < 5; i++) {
        queue_fmt(" %.4g lux -> %d %%", (double)lux[i], pct[i]);
        if (i < 4) {
            queue_text(",");
        }
    }
    queue_fmt("\r\nfloor: %d %%\r\n", ui_7in_get_floor());
}
#endif

#ifdef WEATHER_CONSOLE_SENSORS
static bool parse_int(const char *s, int *out)
{
    if (!s || !*s) {
        return false;
    }
    char *end;
    long v = strtol(s, &end, 10);
    if (*end || v < -1000 || v > 100000) {
        return false;
    }
    *out = (int)v;
    return true;
}
#endif

#ifdef WEATHER_BOARD_JC1060P470
static bool parse_float(const char *s, float *out)
{
    if (!s || !*s) {
        return false;
    }
    char *end;
    float v = strtof(s, &end);
    if (*end || !(v >= 0.0f) || v > 100000.0f) {
        return false;
    }
    *out = v;
    return true;
}
#endif

/* Splits a line into words in place; returns the count (max max). */
static int split(char *line, char *w[], int max)
{
    int n = 0;
    char *save = NULL;
    for (char *t = strtok_r(line, " \t", &save); t && n < max; t = strtok_r(NULL, " \t", &save)) {
        w[n++] = t;
    }
    return n;
}

/* Handles one trimmed line. */
static void handle_line(char *line)
{
    char *w[12];
    int n = split(line, w, 12);
    if (n == 0) {
        return;
    }
    const char *c = w[0];
    if (!strcasecmp(c, "help") || !strcmp(c, "?")) {
        queue_text("commands:\r\n"
                   "  help                 this list\r\n"
#ifdef WEATHER_CONSOLE_SENSORS
                   "  sensors              BME280/SHT40/BMP388, VEML7700/6030 (raw, lux, gain, IT)"
#ifdef WEATHER_BOARD_JC1060P470
                   ", radar and backlight"
#endif
                   "\r\n"
#endif
                   "  i2c                  I2C bus line levels and live device scan\r\n"
                   "  status               firmware, Wi-Fi IP and RSSI, uptime, free heap\r\n"
                   "  mem | uptime         same as status\r\n"
#ifdef WEATHER_CONSOLE_SENSORS
                   "  gain <g> [it <ms>]   light sensor gain 1/8|1/4|1|2, IT 25|50|100|200|400|800 ms\r\n"
                   "  it <ms>              light sensor integration time, keep gain\r\n"
#endif
#ifdef WEATHER_BOARD_JC1060P470
                   "  bl <0-100|auto>      manual backlight override, or back to auto-dim\r\n"
                   "  floor <5-50>         auto-dim floor %\r\n"
                   "  curve                show the 5 (lux -> %) breakpoints and floor\r\n"
                   "  curve <l0> <p0> ... <l4> <p4>   set them (lux rising, 0 < lux, 0-100 %)\r\n"
                   "  curve reset          restore compiled breakpoints and floor\r\n"
#endif
                   "  log <on|off>         live log streaming for this session\r\n"
                   "  ota                  check for a firmware update now (aliases: reload, update)\r\n"
                   "  reboot               restart the panel\r\n"
                   "  quit                 close this console (alias: exit)\r\n"
#ifdef WEATHER_CONSOLE_SENSORS
                   "tuning (gain, it"
#ifdef WEATHER_BOARD_JC1060P470
                   ", bl, floor, curve"
#endif
                   ") is RAM only and resets on reboot\r\n"
#endif
        );
    } else if (!strcasecmp(c, "sensors")) {
#ifdef WEATHER_CONSOLE_SENSORS
        cmd_sensors();
#else
        queue_text("sensors: not available on this panel\r\n");
#endif
    } else if (!strcasecmp(c, "i2c")) {
#ifdef WEATHER_CONSOLE_SENSORS
        char buf[256];
        p4_sensors_i2c_diag(buf, sizeof(buf));
        queue_fmt("%s\r\n", buf);
#else
        queue_text("i2c: not available on this panel\r\n");
#endif
    } else if (!strcasecmp(c, "status") || !strcasecmp(c, "mem") || !strcasecmp(c, "uptime")) {
        cmd_status();
    } else if (!strcasecmp(c, "gain") || !strcasecmp(c, "it")) {
#ifdef WEATHER_CONSOLE_SENSORS
        const char *g = NULL;
        int it = 0;
        bool ok = true;
        if (!strcasecmp(c, "it")) {
            ok = n == 2 && parse_int(w[1], &it);
        } else if (n >= 2) {
            g = w[1];
            if (n == 3) {
                ok = parse_int(w[2], &it);
            } else if (n == 4 && !strcasecmp(w[2], "it")) {
                ok = parse_int(w[3], &it);
            } else if (n != 2) {
                ok = false;
            }
        } else {
            ok = false;
        }
        if (!ok) {
            queue_text("usage: gain <1/8|1/4|1|2> [it <25|50|100|200|400|800>]  or  it <ms>\r\n");
        } else if (!p4_sensors_set_veml6030(g, it)) {
            queue_text("light sensor: not changed (absent, bad value, or I2C error)\r\n");
        } else {
            char gain[8];
            int cur;
            p4_sensors_get_veml6030_config(gain, sizeof(gain), &cur);
            queue_fmt("%s: gain %s, IT %d ms\r\n",
                      p4_sensors_light_name()[0] ? p4_sensors_light_name() : "light sensor", gain, cur);
        }
#else
        queue_text("light sensor tuning: not available on this panel\r\n");
#endif
    } else if (!strcasecmp(c, "bl")) {
#ifdef WEATHER_BOARD_JC1060P470
        int v;
        if (n == 2 && !strcasecmp(w[1], "auto")) {
            ui_7in_set_backlight_override(-1);
            queue_text("backlight: auto\r\n");
        } else if (n == 2 && parse_int(w[1], &v) && v >= 0 && v <= 100) {
            ui_7in_set_backlight_override(v);
            queue_fmt("backlight: manual override %d %% (bl auto to release)\r\n", v);
        } else {
            queue_text("usage: bl <0-100|auto>\r\n");
        }
#else
        queue_text("backlight tuning: not available on this panel\r\n");
#endif
    } else if (!strcasecmp(c, "floor")) {
#ifdef WEATHER_BOARD_JC1060P470
        int v;
        if (n == 2 && parse_int(w[1], &v) && v >= 5 && v <= 50) {
            ui_7in_set_floor(v);
            queue_fmt("floor: %d %%\r\n", v);
        } else {
            queue_fmt("usage: floor <5-50> (now %d %%)\r\n", ui_7in_get_floor());
        }
#else
        queue_text("backlight tuning: not available on this panel\r\n");
#endif
    } else if (!strcasecmp(c, "curve")) {
#ifdef WEATHER_BOARD_JC1060P470
        if (n == 1) {
            cmd_curve_print();
        } else if (n == 2 && !strcasecmp(w[1], "reset")) {
            ui_7in_reset_curve();
            cmd_curve_print();
        } else if (n == 11) {
            float lux[5];
            int pct[5];
            bool ok = true;
            for (int i = 0; i < 5 && ok; i++) {
                ok = parse_float(w[1 + 2 * i], &lux[i]) && parse_int(w[2 + 2 * i], &pct[i]);
            }
            if (ok && ui_7in_set_curve(lux, pct)) {
                cmd_curve_print();
            } else {
                queue_text("curve: not changed (need lux > 0 rising, pct 0-100 non-decreasing)\r\n");
            }
        } else {
            queue_text("usage: curve | curve reset | curve <l0> <p0> <l1> <p1> <l2> <p2> <l3> <p3> <l4> <p4>\r\n");
        }
#else
        queue_text("backlight tuning: not available on this panel\r\n");
#endif
    } else if (!strcasecmp(c, "log")) {
        if (n == 2 && !strcasecmp(w[1], "on")) {
            s_pos = ring_head();
            s_log_on = true;
            queue_text("log: on\r\n");
        } else if (n == 2 && !strcasecmp(w[1], "off")) {
            s_log_on = false;
            queue_text("log: off\r\n");
        } else {
            queue_fmt("usage: log <on|off> (now %s)\r\n", s_log_on ? "on" : "off");
        }
    } else if (!strcasecmp(c, "ota") || !strcasecmp(c, "reload") || !strcasecmp(c, "update")) {
        if (ota_check_now()) {
            queue_text("ota: update check requested; watch the log (installs only a newer version)\r\n");
        } else {
            queue_text("ota: update check is not running (no galah configured?)\r\n");
        }
    } else if (!strcasecmp(c, "reboot")) {
        queue_text("rebooting\r\n");
        s_reboot_after_flush = true;
    } else if (!strcasecmp(c, "quit") || !strcasecmp(c, "exit")) {
        queue_text("bye\r\n");
        s_close_after_flush = true;
    } else {
        queue_text("unknown command (type 'help')\r\n");
    }
}

/* ---- server task ---- */

static int open_listener(void)
{
    int fd = socket(AF_INET, SOCK_STREAM, IPPROTO_TCP);
    if (fd < 0) {
        return -1;
    }
    int one = 1;
    setsockopt(fd, SOL_SOCKET, SO_REUSEADDR, &one, sizeof(one));
    struct sockaddr_in addr = {
        .sin_family = AF_INET,
        .sin_port = htons(TCP_CONSOLE_PORT),
        .sin_addr.s_addr = htonl(INADDR_ANY),
    };
    if (bind(fd, (struct sockaddr *)&addr, sizeof(addr)) != 0 || listen(fd, 2) != 0) {
        close(fd);
        return -1;
    }
    set_nonblock(fd);
    return fd;
}

static void accept_client(int lfd)
{
    struct sockaddr_in peer;
    socklen_t plen = sizeof(peer);
    int fd = accept(lfd, (struct sockaddr *)&peer, &plen);
    if (fd < 0) {
        return;
    }
    if (peer.sin_family != AF_INET || !peer_is_lan(&peer)) {
        close(fd); /* LAN only */
        return;
    }
    if (s_client >= 0) {
        close_client(); /* a new session replaces the old one */
    }
    set_nonblock(fd);
    int one = 1;
    setsockopt(fd, IPPROTO_TCP, TCP_NODELAY, &one, sizeof(one));
    s_client = fd;
    s_out_len = 0;
    s_line_len = 0;
    s_line_too_long = false;
    s_close_after_flush = false;
    s_reboot_after_flush = false;
    s_log_on = true;
#ifdef WEATHER_CONSOLE_SENSORS
    queue_text("weather-panel TCP console (type 'help' or 'sensors')\r\n");
#else
    queue_text("weather-panel TCP console (type 'help')\r\n");
#endif
    uint32_t head = ring_head();
    s_pos = head > TAIL_ON_CONNECT ? head - TAIL_ON_CONNECT : 0;
}

/* Sends as much of buf as the socket takes. Returns false if the client died. */
static bool send_some(const char *buf, size_t len, size_t *sent)
{
    *sent = 0;
    if (len == 0) {
        return true;
    }
    int n = send(s_client, buf, len, 0);
    if (n > 0) {
        *sent = (size_t)n;
        return true;
    }
    if (n < 0 && (errno == EAGAIN || errno == EWOULDBLOCK || errno == EINTR)) {
        return true;
    }
    return false;
}

static bool flush_client(void)
{
    size_t sent;
    if (s_out_len > 0) { /* replies first */
        if (!send_some(s_out, s_out_len, &sent)) {
            return false;
        }
        memmove(s_out, s_out + sent, s_out_len - sent);
        s_out_len -= sent;
        if (s_out_len > 0) {
            return true;
        }
    }
    if (s_reboot_after_flush) {
        ESP_LOGI(TAG, "reboot requested from the TCP console");
        vTaskDelay(pdMS_TO_TICKS(200));
        esp_restart();
    }
    if (s_close_after_flush) {
        return false;
    }
    if (!s_log_on) {
        s_pos = ring_head(); /* drop what arrives while logs are off */
        return true;
    }
    char buf[1024];
    size_t n = ring_read(&s_pos, buf, sizeof(buf));
    if (n > 0) {
        if (!send_some(buf, n, &sent)) {
            return false;
        }
        s_pos -= (uint32_t)(n - sent); /* resend the rest next time */
    }
    return true;
}

static bool read_client(void)
{
    char buf[128];
    int n = recv(s_client, buf, sizeof(buf), 0);
    if (n == 0) {
        return false;
    }
    if (n < 0) {
        return errno == EAGAIN || errno == EWOULDBLOCK || errno == EINTR;
    }
    for (int i = 0; i < n; i++) {
        char c = buf[i];
        if ((unsigned char)c == 0xff) { /* telnet/nc negotiation bytes: skip IAC + 2 */
            i += 2;
        } else if (c == '\n' || c == '\r') {
            if (s_line_too_long) {
                queue_text("line too long\r\n");
            } else if (s_line_len > 0) {
                s_line[s_line_len] = '\0';
                handle_line(s_line);
            }
            s_line_len = 0;
            s_line_too_long = false;
        } else if (c == 0x08 || c == 0x7f) {
            if (s_line_len > 0) {
                s_line_len--;
            }
        } else if ((unsigned char)c >= 0x20) {
            if (s_line_len < LINE_SIZE - 1) {
                s_line[s_line_len++] = c;
            } else {
                s_line_too_long = true;
            }
        }
    }
    return true;
}

static void console_task(void *arg)
{
    (void)arg;
    int lfd = -1;
    bool was_enabled = false;
    for (;;) {
        bool enabled = ota_channel_is_test();
        if (!enabled) {
            if (was_enabled) {
                ESP_LOGI(TAG, "TCP console closed: firmware channel is not test");
                was_enabled = false;
            }
            if (s_client >= 0) {
                close_client();
            }
            if (lfd >= 0) {
                close(lfd);
                lfd = -1;
            }
            vTaskDelay(pdMS_TO_TICKS(250));
            continue;
        }
        if (!was_enabled) {
            was_enabled = true;
            ESP_LOGI(TAG, "TCP console enabled on the test channel");
        }
        if (lfd < 0) {
            lfd = open_listener();
            if (lfd < 0) {
                vTaskDelay(pdMS_TO_TICKS(5000));
                continue;
            }
            ESP_LOGI(TAG, "TCP console listening on port %d (LAN peers only, test channel)", TCP_CONSOLE_PORT);
        }
        fd_set rfds;
        FD_ZERO(&rfds);
        FD_SET(lfd, &rfds);
        int maxfd = lfd;
        if (s_client >= 0) {
            FD_SET(s_client, &rfds);
            if (s_client > maxfd) {
                maxfd = s_client;
            }
        }
        struct timeval tv = {.tv_sec = 0, .tv_usec = 100 * 1000};
        int r = select(maxfd + 1, &rfds, NULL, NULL, &tv);
        if (r < 0 && errno != EINTR) {
            vTaskDelay(pdMS_TO_TICKS(100));
            continue;
        }
        if (r > 0 && FD_ISSET(lfd, &rfds)) {
            accept_client(lfd);
        }
        if (s_client >= 0 && r > 0 && FD_ISSET(s_client, &rfds) && !read_client()) {
            close_client();
        }
        /* Flush every loop; non-blocking sends retry on the next 100 ms tick. */
        if (s_client >= 0 && !flush_client()) {
            close_client();
        }
    }
}

void tcp_console_start(void)
{
    static bool started;
    if (started) {
        return;
    }
    started = true;
    s_prev_vprintf = esp_log_set_vprintf(console_vprintf);
    if (xTaskCreate(console_task, "tcp_console", 6144, NULL, 1, NULL) != pdPASS) {
        ESP_LOGE(TAG, "TCP console task failed");
    }
}

#else /* !WEATHER_DEV_CONSOLE */

void tcp_console_start(void) {}

#endif
