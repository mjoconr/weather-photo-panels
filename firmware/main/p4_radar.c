/* p4_radar.c: HLK-LD2410B-P presence radar on the 7" J5 UART1 header.
 *
 * The Galah Universal Sensor PCB carries J5 (TX1 GPIO26, RX1 GPIO27, 256000
 * 8N1) to the off-board LD2410B. The module reports target state, moving and
 * static target distances/energies and detection distance in binary frames:
 *
 *   F4 F3 F2 F1 | len16le | intra-frame data | F8 F7 F6 F5
 *   intra: 02 (type) AA (head) state (1) moving dist (2le) energy (1)
 *          static dist (2le) energy (1) detect dist (2le) 55 00
 *
 * This driver only listens (no configuration writes), stores the latest frame
 * with a 5 s freshness window, and lets the UI/console read it. On the 7",
 * RADAR_OUT is only on test pad TP8, so UART is the sole presence path. */
#include "p4_radar.h"

#include <string.h>

#include "driver/uart.h"
#include "esp_log.h"
#include "esp_timer.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

static const char *TAG = "radar";

#define RADAR_UART_PORT UART_NUM_1
#define RADAR_TX_GPIO 26
#define RADAR_RX_GPIO 27
#define RADAR_BAUD 256000
#define RADAR_FRAME_MAX 64
#define RADAR_FRESH_US (5LL * 1000 * 1000)

typedef struct {
    bool valid;
    int64_t at_us;
    p4_radar_reading_t reading;
} radar_state_t;

static portMUX_TYPE s_mux = portMUX_INITIALIZER_UNLOCKED;
static radar_state_t s_state;
static bool s_started;
static bool s_logged_first;
static uint8_t s_last_logged_state = 0xFF;

static void radar_task(void *arg);

void p4_radar_start(void)
{
    if (s_started) {
        return;
    }
    s_started = true;
    const uart_config_t cfg = {
        .baud_rate = RADAR_BAUD,
        .data_bits = UART_DATA_8_BITS,
        .parity = UART_PARITY_DISABLE,
        .stop_bits = UART_STOP_BITS_1,
        .flow_ctrl = UART_HW_FLOWCTRL_DISABLE,
        .source_clk = UART_SCLK_DEFAULT,
    };
    esp_err_t err = uart_driver_install(RADAR_UART_PORT, 1024, 0, 0, NULL, 0);
    if (err == ESP_OK) {
        err = uart_param_config(RADAR_UART_PORT, &cfg);
    }
    if (err == ESP_OK) {
        err = uart_set_pin(RADAR_UART_PORT, RADAR_TX_GPIO, RADAR_RX_GPIO,
                           UART_PIN_NO_CHANGE, UART_PIN_NO_CHANGE);
    }
    if (err != ESP_OK) {
        ESP_LOGW(TAG, "UART1 setup failed (%s); radar disabled", esp_err_to_name(err));
        return;
    }
    ESP_LOGI(TAG, "LD2410B UART1 listening on TX GPIO%d / RX GPIO%d at %d 8N1",
             RADAR_TX_GPIO, RADAR_RX_GPIO, RADAR_BAUD);
    if (xTaskCreate(radar_task, "p4_radar", 4096, NULL, 2, NULL) != pdPASS) {
        ESP_LOGW(TAG, "radar task did not start");
    }
}

static void publish_frame(const uint8_t *data, size_t len)
{
    if (len < 13 || data[0] != 0x02 || data[1] != 0xAA || data[len - 2] != 0x55 || data[len - 1] != 0x00) {
        return;
    }
    p4_radar_reading_t r;
    r.state = data[2];
    r.moving_cm = (uint16_t)(data[3] | ((uint16_t)data[4] << 8));
    r.moving_energy = data[5];
    r.static_cm = (uint16_t)(data[6] | ((uint16_t)data[7] << 8));
    r.static_energy = data[8];
    r.detect_cm = (uint16_t)(data[9] | ((uint16_t)data[10] << 8));

    int64_t now = esp_timer_get_time();
    portENTER_CRITICAL(&s_mux);
    s_state.reading = r;
    s_state.at_us = now;
    s_state.valid = true;
    portEXIT_CRITICAL(&s_mux);

    if (!s_logged_first || r.state != s_last_logged_state) {
        s_logged_first = true;
        s_last_logged_state = r.state;
        ESP_LOGI(TAG, "state %u: moving %u cm (%u%%), static %u cm (%u%%), detect %u cm",
                 r.state, r.moving_cm, r.moving_energy, r.static_cm, r.static_energy, r.detect_cm);
    }
}

typedef enum { RADAR_HDR, RADAR_LEN, RADAR_DATA, RADAR_FOOT } radar_parse_t;

static void radar_byte(uint8_t b, radar_parse_t *p, uint8_t *lenb,
                       uint8_t *data, size_t *data_len, size_t *pos, uint8_t *foot)
{
    static const uint8_t header[4] = {0xF4, 0xF3, 0xF2, 0xF1};
    static const uint8_t footer[4] = {0xF8, 0xF7, 0xF6, 0xF5};
    switch (*p) {
    case RADAR_HDR:
        if (b == header[*pos]) {
            ++*pos;
            if (*pos == 4) {
                *p = RADAR_LEN;
                *pos = 0;
            }
        } else {
            *pos = (b == header[0]) ? 1 : 0;
        }
        break;
    case RADAR_LEN:
        lenb[(*pos)++] = b;
        if (*pos == 2) {
            size_t n = (size_t)(lenb[0] | ((uint16_t)lenb[1] << 8));
            if (n == 0 || n > RADAR_FRAME_MAX) {
                *p = RADAR_HDR;
                *pos = 0;
            } else {
                *data_len = n;
                *pos = 0;
                *p = RADAR_DATA;
            }
        }
        break;
    case RADAR_DATA:
        if (*pos < RADAR_FRAME_MAX) {
            data[(*pos)++] = b;
        } else {
            *p = RADAR_HDR;
            *pos = 0;
        }
        if (*pos == *data_len) {
            *p = RADAR_FOOT;
            *pos = 0;
        }
        break;
    case RADAR_FOOT:
        foot[(*pos)++] = b;
        if (*pos == 4) {
            if (memcmp(foot, footer, 4) == 0) {
                publish_frame(data, *data_len);
            }
            *p = RADAR_HDR;
            *pos = 0;
        }
        break;
    }
}

static void radar_task(void *arg)
{
    (void)arg;
    uint8_t buf[128];
    uint8_t lenb[2] = {0}, foot[4] = {0}, data[RADAR_FRAME_MAX];
    size_t data_len = 0, pos = 0;
    radar_parse_t p = RADAR_HDR;
    while (true) {
        int n = uart_read_bytes(RADAR_UART_PORT, buf, sizeof(buf), pdMS_TO_TICKS(200));
        for (int i = 0; i < n; ++i) {
            radar_byte(buf[i], &p, lenb, data, &data_len, &pos, foot);
        }
    }
}

bool p4_radar_get(p4_radar_reading_t *out)
{
    bool ok = false;
    p4_radar_reading_t r;
    int64_t now = esp_timer_get_time();
    portENTER_CRITICAL(&s_mux);
    if (s_state.valid) {
        int64_t age = now - s_state.at_us;
        if (age >= 0 && age <= RADAR_FRESH_US) {
            r = s_state.reading;
            ok = true;
        }
    }
    portEXIT_CRITICAL(&s_mux);
    if (ok && out) {
        *out = r;
    }
    return ok;
}
