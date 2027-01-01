/* ESP32-P4 board bring-up, shared by the two P4 panels:
 *
 *  - 7" JC1060P470C (jc1060p470): JD9165 over MIPI-DSI, GT911 touch, 1024x600.
 *    The JD9165 register table is in boards/jc1060p470/jd9165_init.inc.
 *  - 10.1" JC8012P4A1C (jc8012p4a1, WEATHER_BOARD_JC8012P4A1): JD9365 over
 *    MIPI-DSI, GSL3680 touch, 800x1280 portrait, turned 180 degrees (display
 *    and touch) so the USB-C / power cable exits at the bottom. The
 *    JD9365 register table is in boards/jc8012p4a1/jd9365_init.inc.
 *
 * Both: PWM backlight on GPIO23, LVGL through esp_lvgl_port, Wi-Fi through the
 * ESP32-C6 over SDIO. Panel timings, the pin maps and the PSRAM/LVGL buffer
 * choices are the ones the supplier's demos run with on these boards (see the
 * headers of the .inc files for their source). */
#include <inttypes.h>
#include <string.h>

#include "ota.h"
#include "driver/gpio.h"
#include "driver/i2c_master.h"
#include "driver/ledc.h"
#include "esp_chip_info.h"
#include "esp_check.h"
#include "esp_heap_caps.h"
#include "esp_timer.h"
#include "esp_ldo_regulator.h"
#ifdef WEATHER_BOARD_JC8012P4A1
#include "esp_lcd_jd9365.h"
#include "esp_lcd_touch.h"
/* From the managed guition/esp_lcd_touch_gsl3680 component (MIT). */
#include "esp_lcd_touch_gsl3680.h"
#define GSL3680_I2C_ADDR 0x40
#else
#include "esp_lcd_jd9165.h"
#include "esp_lcd_touch_gt911.h"
#endif
#include "esp_lcd_mipi_dsi.h"
#include "esp_lcd_panel_io.h"
#include "esp_lcd_panel_ops.h"
#include "esp_lcd_panel_vendor.h"
#include "esp_log.h"
#include "esp_lvgl_port.h"
#include "esp_psram.h"
#include "esp_rom_sys.h"
#include "hal/cache_ll.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "lvgl.h"
#include "station.h"
#include "galah_pair.h"
#include "photo_galah.h"
#include "photo_sd.h"
#include "p4_sensors.h"
#include "p4_radar.h"
#include "wifi_setup.h"
#include "tcp_console.h"
#include "ui.h"

static const char *TAG = "weather_p4";
static bool s_touch_ready;

/* Work around espressif/esp-idf#19369 on ESP32-P4 v3.x with IDF 6.1.1:
 * cache_hal_init() leaves L2 cache arbitration in arbitrary/random mode (2),
 * where one core can starve the other until the data bus times out with
 * Load/Store access faults on valid SRAM or HP WDT resets. Force round-robin. */
__attribute__((constructor(101))) static void p4_cache_round_robin(void)
{
    cache_ll_preload_set_strategy(CACHE_LL_LEVEL_ALL, CACHE_TYPE_ALL, CACHE_LL_ID_ALL,
                                  CACHE_LL_PRELOAD_UNTIL_FETCH_DONE);
}

#ifdef WEATHER_BOARD_JC8012P4A1
#define BOARD_NAME "JC8012P4A1C (10.1in)"
#define PANEL_NAME "JD9365"
#define TOUCH_NAME "GSL3680"
#define LCD_H_RES 800  /* portrait, rotated 180 degrees */
#define LCD_V_RES 1280
#define LCD_RST_GPIO 27
#define LCD_DSI_LANE_MBPS 840
#define LCD_DPI_CLOCK_MHZ 70
#define TOUCH_RST_GPIO 22
#define TOUCH_INT_GPIO 21
#else
#define BOARD_NAME "JC1060P470C"
#define PANEL_NAME "JD9165"
#define TOUCH_NAME "GT911"
#define LCD_H_RES 1024
#define LCD_V_RES 600
#define LCD_RST_GPIO 0
#define LCD_DSI_LANE_MBPS 750
#define LCD_DPI_CLOCK_MHZ 52
#endif
#if LCD_H_RES != PANEL_W || LCD_V_RES != PANEL_H
#error "PANEL_W/PANEL_H from main/CMakeLists.txt do not match this board"
#endif
#define LCD_BL_GPIO 23
#define LCD_DSI_LANES 2
#define DSI_PHY_LDO_CHAN 3
#define DSI_PHY_LDO_MV 2500
#define TOUCH_I2C_PORT I2C_NUM_1
#define TOUCH_I2C_SDA 7
#define TOUCH_I2C_SCL 8
#define TOUCH_I2C_HZ 400000

#ifdef WEATHER_BOARD_JC8012P4A1
#include "jd9365_init.inc"
#else
#include "jd9165_init.inc"
#endif

#ifndef WEATHER_BOARD_JC8012P4A1
/* The GT911 on this board is configured for 800x480 on some panel revisions.
 * Read what it reports and scale to the 1024x600 panel only if it differs. */
static uint32_t s_touch_x_max = LCD_H_RES;
static uint32_t s_touch_y_max = LCD_V_RES;

static void touch_scale(esp_lcd_touch_handle_t tp, uint16_t *x, uint16_t *y, uint16_t *strength,
                        uint8_t *point_num, uint8_t max_point_num)
{
    (void)tp;
    (void)strength;
    (void)max_point_num;
    for (uint8_t i = 0; i < *point_num; ++i) {
        uint32_t sx = (uint32_t)x[i] * LCD_H_RES / s_touch_x_max;
        uint32_t sy = (uint32_t)y[i] * LCD_V_RES / s_touch_y_max;
        x[i] = sx >= LCD_H_RES ? LCD_H_RES - 1 : (uint16_t)sx;
        y[i] = sy >= LCD_V_RES ? LCD_V_RES - 1 : (uint16_t)sy;
    }
}
#endif

static esp_err_t backlight_init(void)
{
    const ledc_timer_config_t timer = {
        .speed_mode = LEDC_LOW_SPEED_MODE,
        .duty_resolution = LEDC_TIMER_10_BIT,
        .timer_num = LEDC_TIMER_1,
        .freq_hz = 20000,
        .clk_cfg = LEDC_AUTO_CLK,
    };
    ESP_RETURN_ON_ERROR(ledc_timer_config(&timer), TAG, "backlight timer");
    const ledc_channel_config_t channel = {
        .gpio_num = LCD_BL_GPIO,
        .speed_mode = LEDC_LOW_SPEED_MODE,
        .channel = LEDC_CHANNEL_1,
        .timer_sel = LEDC_TIMER_1,
        .duty = 0,
        .hpoint = 0,
    };
    return ledc_channel_config(&channel);
}

static void backlight_set(int percent)
{
    uint32_t duty = (1023u * (uint32_t)percent) / 100u;
    ledc_set_duty(LEDC_LOW_SPEED_MODE, LEDC_CHANNEL_1, duty);
    ledc_update_duty(LEDC_LOW_SPEED_MODE, LEDC_CHANNEL_1);
}

void p4_backlight_set(int percent)
{
    backlight_set(percent < 0 ? 0 : percent > 100 ? 100 : percent);
}

static lv_display_t *display_start(void)
{
    static esp_ldo_channel_handle_t phy_ldo;
    const esp_ldo_channel_config_t ldo = {.chan_id = DSI_PHY_LDO_CHAN, .voltage_mv = DSI_PHY_LDO_MV};
    ESP_ERROR_CHECK(esp_ldo_acquire_channel(&ldo, &phy_ldo));

    esp_lcd_dsi_bus_handle_t bus = NULL;
    const esp_lcd_dsi_bus_config_t bus_cfg = {
        .bus_id = 0,
        .num_data_lanes = LCD_DSI_LANES,
        .phy_clk_src = 0,
        .lane_bit_rate_mbps = LCD_DSI_LANE_MBPS,
    };
    ESP_ERROR_CHECK(esp_lcd_new_dsi_bus(&bus_cfg, &bus));

    esp_lcd_panel_io_handle_t io = NULL;
    const esp_lcd_dbi_io_config_t dbi = {.virtual_channel = 0, .lcd_cmd_bits = 8, .lcd_param_bits = 8};
    ESP_ERROR_CHECK(esp_lcd_new_panel_io_dbi(bus, &dbi, &io));

    const esp_lcd_dpi_panel_config_t dpi = {
        .dpi_clk_src = MIPI_DSI_DPI_CLK_SRC_DEFAULT,
        .dpi_clock_freq_mhz = LCD_DPI_CLOCK_MHZ,
        .virtual_channel = 0,
        .in_color_format = LCD_COLOR_FMT_RGB565,
        .out_color_format = LCD_COLOR_FMT_RGB565,
        .num_fbs = 1,
#ifdef WEATHER_BOARD_JC8012P4A1
        .video_timing = {
            .h_size = LCD_H_RES,
            .v_size = LCD_V_RES,
            .hsync_back_porch = 20,
            .hsync_pulse_width = 20,
            .hsync_front_porch = 40,
            .vsync_back_porch = 10,
            .vsync_pulse_width = 4,
            .vsync_front_porch = 30,
        },
    };
    jd9365_vendor_config_t vendor = {
        .init_cmds = jd9365_init_cmds,
        .init_cmds_size = sizeof(jd9365_init_cmds) / sizeof(jd9365_init_cmds[0]),
        .mipi_config = {.dsi_bus = bus, .dpi_config = &dpi, .lane_num = LCD_DSI_LANES},
    };
#else
        .video_timing = {
            .h_size = LCD_H_RES,
            .v_size = LCD_V_RES,
            .hsync_back_porch = 136,
            .hsync_pulse_width = 24,
            .hsync_front_porch = 160,
            .vsync_back_porch = 21,
            .vsync_pulse_width = 2,
            .vsync_front_porch = 12,
        },
    };
    jd9165_vendor_config_t vendor = {
        .init_cmds = jd9165_init_cmds,
        .init_cmds_size = sizeof(jd9165_init_cmds) / sizeof(jd9165_init_cmds[0]),
        .mipi_config = {.dsi_bus = bus, .dpi_config = &dpi},
    };
#endif
    const esp_lcd_panel_dev_config_t dev = {
        .bits_per_pixel = 16,
        .rgb_ele_order = LCD_RGB_ELEMENT_ORDER_RGB,
        .reset_gpio_num = LCD_RST_GPIO,
        .vendor_config = &vendor,
    };
    esp_lcd_panel_handle_t panel = NULL;
#ifdef WEATHER_BOARD_JC8012P4A1
    ESP_ERROR_CHECK(esp_lcd_new_panel_jd9365(io, &dev, &panel));
    /* The JD9365 driver wraps the DPI panel, so this is the DPI handle: let
     * the 2D-DMA copy LVGL's draw areas into the frame buffer (as the BSP). */
    if (esp_lcd_dpi_panel_enable_dma2d(panel) != ESP_OK) {
        ESP_LOGW(TAG, "DMA2D not available for the panel, CPU copies");
    }
    ESP_ERROR_CHECK(esp_lcd_panel_reset(panel));
    ESP_ERROR_CHECK(esp_lcd_panel_init(panel));
    ESP_ERROR_CHECK(esp_lcd_panel_disp_on_off(panel, true));
#else
    ESP_ERROR_CHECK(esp_lcd_new_panel_jd9165(io, &dev, &panel));
    ESP_ERROR_CHECK(esp_lcd_panel_reset(panel));
    ESP_ERROR_CHECK(esp_lcd_panel_init(panel));
#endif
    ESP_LOGI(TAG, PANEL_NAME " panel up, %dx%d", LCD_H_RES, LCD_V_RES);

    const lvgl_port_display_cfg_t disp_cfg = {
        .io_handle = io,
        .panel_handle = panel,
        .buffer_size = LCD_H_RES * 50,
        .double_buffer = false,
        .hres = LCD_H_RES,
        .vres = LCD_V_RES,
        .monochrome = false,
#ifdef WEATHER_BOARD_JC8012P4A1
        /* Portrait 800x1280, as galah renders it, turned 180 degrees so the
         * USB-C / power cable leaves at the bottom of the mounted frame.
         * sw_rotate stays false, so esp_lvgl_port applies this as the panel's
         * hardware MADCTL mirrors (JD9365 GS + SS bits) and LVGL keeps
         * rotation 0: LVGL does not move touch points, the touch flags below
         * do the matching 180 degree turn. */
        .rotation = {.swap_xy = false, .mirror_x = true, .mirror_y = true},
        .color_format = LV_COLOR_FORMAT_RGB565,
        .flags = {.buff_dma = false, .buff_spiram = false, .sw_rotate = false},
#else
        .rotation = {.swap_xy = true, .mirror_x = false, .mirror_y = false},
        .color_format = LV_COLOR_FORMAT_RGB565,
        .flags = {.buff_dma = false, .buff_spiram = false, .sw_rotate = true},
#endif
    };
    const lvgl_port_display_dsi_cfg_t dsi_cfg = {.flags = {.avoid_tearing = false}};
    lv_display_t *disp = lvgl_port_add_disp_dsi(&disp_cfg, &dsi_cfg);
    ESP_ERROR_CHECK(disp ? ESP_OK : ESP_FAIL);
    return disp;
}

/* Clear a stuck shared I2C bus before the master driver takes the pins: if a
 * slave holds SDA low (for example after an ESP-only reset or a warm reboot),
 * clock SCL up to 9 times with SDA released, then issue a STOP. A healthy bus
 * (SDA/SCL high) is left untouched; the line levels are logged for diagnosis. */
static void i2c_bus_clear(int sda, int scl)
{
    const gpio_config_t od = {
        .pin_bit_mask = (1ULL << sda) | (1ULL << scl),
        .mode = GPIO_MODE_INPUT_OUTPUT_OD,
        .pull_up_en = GPIO_PULLUP_ENABLE,
        .pull_down_en = GPIO_PULLDOWN_DISABLE,
        .intr_type = GPIO_INTR_DISABLE,
    };
    gpio_config(&od);
    gpio_set_level(sda, 1);
    gpio_set_level(scl, 1);
    esp_rom_delay_us(20);
    const int sda0 = gpio_get_level(sda), scl0 = gpio_get_level(scl);
    if (sda0 == 0) {
        for (int i = 0; i < 9 && gpio_get_level(sda) == 0; ++i) {
            gpio_set_level(scl, 0);
            esp_rom_delay_us(5);
            gpio_set_level(scl, 1);
            esp_rom_delay_us(5);
        }
        gpio_set_level(scl, 0);
        esp_rom_delay_us(5);
        gpio_set_level(sda, 0);
        esp_rom_delay_us(5);
        gpio_set_level(scl, 1);
        esp_rom_delay_us(5);
        gpio_set_level(sda, 1);
        esp_rom_delay_us(5);
    }
    const int sda1 = gpio_get_level(sda), scl1 = gpio_get_level(scl);
    ESP_LOGI(TAG, "i2c: touch bus SDA=%d SCL=%d%s, after clear SDA=%d SCL=%d",
             sda0, scl0, sda0 == 0 ? " (SDA low)" : "", sda1, scl1);
    const gpio_config_t in = {
        .pin_bit_mask = (1ULL << sda) | (1ULL << scl),
        .mode = GPIO_MODE_INPUT,
        .pull_up_en = GPIO_PULLUP_ENABLE,
        .pull_down_en = GPIO_PULLDOWN_DISABLE,
        .intr_type = GPIO_INTR_DISABLE,
    };
    gpio_config(&in);
}

static void touch_start(lv_display_t *disp)
{
    i2c_bus_clear(TOUCH_I2C_SDA, TOUCH_I2C_SCL);
    i2c_master_bus_handle_t i2c = NULL;
    const i2c_master_bus_config_t bus_cfg = {
        .clk_source = I2C_CLK_SRC_DEFAULT,
        .sda_io_num = TOUCH_I2C_SDA,
        .scl_io_num = TOUCH_I2C_SCL,
        .i2c_port = TOUCH_I2C_PORT,
    };
    if (i2c_new_master_bus(&bus_cfg, &i2c) != ESP_OK) {
        ESP_LOGW(TAG, "touch I2C bus failed, running without touch");
        return;
    }

#ifdef WEATHER_BOARD_JC8012P4A1
    /* GSL3680 at 0x40: the driver resets it (GPIO22), uploads its firmware and
     * waits for it to start. Any failure here only costs touch: the display
     * and the rest of the firmware carry on. */
    esp_lcd_panel_io_handle_t tp_io = NULL;
    const esp_lcd_panel_io_i2c_config_t io_cfg = {
        .dev_addr = GSL3680_I2C_ADDR,
        .control_phase_bytes = 1,
        .dc_bit_offset = 0,
        .lcd_cmd_bits = 8,
        .flags = {.disable_control_phase = 1},
        .scl_speed_hz = TOUCH_I2C_HZ,
    };
    if (esp_lcd_new_panel_io_i2c(i2c, &io_cfg, &tp_io) != ESP_OK) {
        ESP_LOGW(TAG, "touch: GSL3680 panel IO failed, running without touch");
        return;
    }
    const esp_lcd_touch_config_t tp_cfg = {
        .x_max = LCD_H_RES,
        .y_max = LCD_V_RES,
        .rst_gpio_num = TOUCH_RST_GPIO,
        .int_gpio_num = TOUCH_INT_GPIO,
        .levels = {.reset = 0, .interrupt = 0},
        /* Raw GSL3680 output is portrait: X 0..800, Y 0..1280 (its config maps
         * the axes and swaps them back when reporting). The supplier's BSP sets
         * mirror_y = 1, but its LVGL display is also set up mirrored in X and Y
         * (180 degrees). With the display unmirrored, the 10.1" panel was tested:
         * Y is right way up with mirror_y = 0 (with mirror_y = 1 a tap at the
         * bottom was reported near the top), but X is mirrored left-to-right, so
         * tapping Forget on the left triggered Keep on the right and vice versa;
         * mirror_x = 1 corrected that. The display is now turned 180 degrees
         * (both MADCTL mirrors), so both touch axes are flipped again to match:
         * mirror_x = 0, mirror_y = 1. */
        .flags = {.swap_xy = 0, .mirror_x = 0, .mirror_y = 1},
    };
    esp_lcd_touch_handle_t tp = NULL;
    int64_t t0 = esp_timer_get_time();
    esp_err_t err = esp_lcd_touch_new_i2c_gsl3680(tp_io, &tp_cfg, &tp);
    if (err != ESP_OK) {
        /* On failure the driver frees its handle (but still returns it). */
        ESP_LOGE(TAG, "touch: GSL3680 did not start (%s) after %d ms; running WITHOUT touch, display unaffected",
                 esp_err_to_name(err), (int)((esp_timer_get_time() - t0) / 1000));
        return;
    }
    const lvgl_port_touch_cfg_t touch_cfg = {.disp = disp, .handle = tp};
    if (lvgl_port_add_touch(&touch_cfg) == NULL) {
        ESP_LOGW(TAG, "touch: LVGL input device failed, running without touch");
        return;
    }
    s_touch_ready = true;
    ESP_LOGI(TAG, "touch: GSL3680 ready in %d ms", (int)((esp_timer_get_time() - t0) / 1000));
#else
    esp_lcd_panel_io_handle_t tp_io = NULL;
    esp_lcd_panel_io_i2c_config_t io_cfg = ESP_LCD_TOUCH_IO_I2C_GT911_CONFIG();
    io_cfg.scl_speed_hz = TOUCH_I2C_HZ;
    if (esp_lcd_new_panel_io_i2c(i2c, &io_cfg, &tp_io) != ESP_OK) {
        ESP_LOGW(TAG, "touch panel IO failed");
        return;
    }
    const esp_lcd_touch_config_t tp_cfg = {
        .x_max = LCD_H_RES,
        .y_max = LCD_V_RES,
        .rst_gpio_num = GPIO_NUM_NC,
        .int_gpio_num = GPIO_NUM_NC,
        .levels = {.reset = 0, .interrupt = 0},
        .flags = {.swap_xy = 0, .mirror_x = 0, .mirror_y = 0},
        .process_coordinates = touch_scale,
    };
    esp_lcd_touch_handle_t tp = NULL;
    if (esp_lcd_touch_new_i2c_gt911(tp_io, &tp_cfg, &tp) != ESP_OK) {
        ESP_LOGW(TAG, "GT911 not found, running without touch");
        return;
    }

    uint8_t range[4] = {0};
    if (esp_lcd_panel_io_rx_param(tp_io, 0x8048, range, sizeof(range)) == ESP_OK) {
        uint32_t xm = range[0] | (range[1] << 8);
        uint32_t ym = range[2] | (range[3] << 8);
        ESP_LOGI(TAG, "GT911 reports %" PRIu32 " x %" PRIu32 ", panel is %d x %d", xm, ym, LCD_H_RES, LCD_V_RES);
        if (xm >= 320 && ym >= 240) {
            s_touch_x_max = xm;
            s_touch_y_max = ym;
        }
    }

    const lvgl_port_touch_cfg_t touch_cfg = {.disp = disp, .handle = tp};
    if (lvgl_port_add_touch(&touch_cfg) == NULL) {
        ESP_LOGW(TAG, "touch: LVGL input device failed, running without touch");
        return;
    }
    s_touch_ready = true;
    ESP_LOGI(TAG, "GT911 touch ready");
#endif
}

bool p4_board_touch_ready(void)
{
    return s_touch_ready;
}

/* Refresh statistics, logged every 10 s: how often LVGL redrew, how long a
 * refresh took, and how much memory is left. */
static volatile int64_t s_fl_t0, s_fl_sum_us;
static volatile uint32_t s_fl_n;
static volatile uint32_t s_fl_padded;
static void flush_start_cb(lv_event_t *e)
{
    /* A partial area whose LVGL stride is wider than width * 2 bytes cannot be
     * handed to esp_lcd_panel_draw_bitmap(), which assumes packed rows. */
    const lv_area_t *a = lv_event_get_param(e);
    if (a) {
        uint32_t w = (uint32_t)lv_area_get_width(a);
        if (lv_draw_buf_width_to_stride(w, LV_COLOR_FORMAT_RGB565) != w * 2) {
            ++s_fl_padded;
        }
    }
    s_fl_t0 = esp_timer_get_time();
}
static void flush_done_cb(lv_event_t *e)
{
    (void)e;
    s_fl_sum_us += esp_timer_get_time() - s_fl_t0;
    ++s_fl_n;
}
static volatile uint32_t s_refr_n;
static volatile int64_t s_refr_t0, s_refr_sum_us, s_refr_max_us;

static void refr_start_cb(lv_event_t *e)
{
    (void)e;
    s_refr_t0 = esp_timer_get_time();
}

static void refr_done_cb(lv_event_t *e)
{
    (void)e;
    int64_t us = esp_timer_get_time() - s_refr_t0;
    s_refr_sum_us += us;
    if (us > s_refr_max_us) {
        s_refr_max_us = us;
    }
    ++s_refr_n;
}

#ifdef UI_SNAPSHOT_DEBUG
void ui_snapshot_dump(int seq);
#endif

static void ui_task(void *arg)
{
    (void)arg;
    int64_t last = esp_timer_get_time(), tick_max_us = 0;
    while (true) {
        if (lvgl_port_lock(0)) {
            int64_t t0 = esp_timer_get_time();
            ui_tick();
            int64_t d = esp_timer_get_time() - t0;
            if (d > tick_max_us) {
                tick_max_us = d;
            }
#ifdef UI_SNAPSHOT_DEBUG
            static int snap_seq, snap_last = -1;
            int sec = (int)(esp_timer_get_time() / 1000000);
            if (sec % 12 == 6 && sec != snap_last) {
                snap_last = sec;
                ui_snapshot_dump(snap_seq++);
            }
            /* Open the phone setup once so its view is captured too. */
            static bool setup_opened;
            if (sec >= 50 && !setup_opened) {
                setup_opened = true;
                wifi_setup_open();
            }
#endif
            lvgl_port_unlock();
        }
        int64_t now = esp_timer_get_time();
        if (now - last >= 10 * 1000000LL) {
            uint32_t n = s_refr_n;
            ESP_LOGI(TAG, "ui: %u refreshes in 10 s, avg %d ms, max %d ms; ui_tick max %d ms; free internal %u (min %u) psram %u (min %u)",
                     (unsigned)n, n ? (int)(s_refr_sum_us / n / 1000) : 0, (int)(s_refr_max_us / 1000),
                     (int)(tick_max_us / 1000), (unsigned)heap_caps_get_free_size(MALLOC_CAP_INTERNAL),
                     (unsigned)heap_caps_get_minimum_free_size(MALLOC_CAP_INTERNAL),
                     (unsigned)heap_caps_get_free_size(MALLOC_CAP_SPIRAM),
                     (unsigned)heap_caps_get_minimum_free_size(MALLOC_CAP_SPIRAM));
            ESP_LOGI(TAG, "flush: %u chunks (%u with padded stride), %d ms total, %d us avg", (unsigned)s_fl_n, (unsigned)s_fl_padded, (int)(s_fl_sum_us / 1000), s_fl_n ? (int)(s_fl_sum_us / s_fl_n) : 0);
            s_fl_n = 0;
            s_fl_padded = 0;
            s_fl_sum_us = 0;
            s_refr_n = 0;
            s_refr_sum_us = s_refr_max_us = 0;
            tick_max_us = 0;
            last = now;
        }
        vTaskDelay(pdMS_TO_TICKS(100));
    }
}

void app_main(void)
{
    esp_chip_info_t chip;
    esp_chip_info(&chip);
    ESP_LOGI(TAG, "Weather panel firmware, " BOARD_NAME);
    ESP_LOGI(TAG, "chip=%d cores=%u revision=%u psram=%u bytes", chip.model, chip.cores, chip.revision,
             (unsigned)esp_psram_get_size());

    ESP_ERROR_CHECK(backlight_init());

    const lvgl_port_cfg_t port_cfg = {
        .task_priority = 4,
        .task_stack = 16384,
        .task_affinity = -1,
        .task_max_sleep_ms = 500,
        .task_stack_caps = MALLOC_CAP_INTERNAL | MALLOC_CAP_DEFAULT,
        .timer_period_ms = 5,
    };
    ESP_ERROR_CHECK(lvgl_port_init(&port_cfg));

    lv_display_t *disp = display_start();
    touch_start(disp);

#ifndef WEATHER_BOARD_JC8012P4A1
    /* 7" CN3 sensor plug shares this bus: Galah Universal Sensor PCB or the
     * older PiicoDev BME280/VEML6030. J5 UART1 carries the LD2410B radar. */
    i2c_master_bus_handle_t sensor_bus = NULL;
    if (i2c_master_get_bus_handle(TOUCH_I2C_PORT, &sensor_bus) == ESP_OK) {
        p4_sensors_start(sensor_bus);
    }
    p4_radar_start();
#endif

    if (lvgl_port_lock(0)) {
        lv_display_add_event_cb(disp, flush_start_cb, LV_EVENT_FLUSH_START, NULL);
        lv_display_add_event_cb(disp, flush_done_cb, LV_EVENT_FLUSH_FINISH, NULL);
        lv_display_add_event_cb(disp, refr_start_cb, LV_EVENT_REFR_START, NULL);
        lv_display_add_event_cb(disp, refr_done_cb, LV_EVENT_REFR_READY, NULL);
        ui_init();
        lvgl_port_unlock();
    }
    /* microSD before Wi-Fi: both use the SDMMC controller (slots 0 and 1). */
    photo_sd_start();
    station_start(); /* starts Wi-Fi */
    galah_pair_start(); /* galah token and pairing, before its users */
    photo_galah_start();
    ota_start(); /* after Wi-Fi and NVS are up */
    tcp_console_start(); /* LAN-only TCP log/dev console; only opens on the test channel */
    /* Both P4 panels start dark: ui_7in / ui_10in turn the backlight on through
     * night_mode once the time is known (or Wi-Fi setup needs the screen), so a
     * night restart stays black. */
    ESP_LOGI(TAG, PANEL_NAME " + " TOUCH_NAME " + LVGL ready");

    xTaskCreate(ui_task, "ui_tick", 8192, NULL, 3, NULL);
}
