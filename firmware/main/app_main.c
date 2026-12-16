#include <inttypes.h>
#include <string.h>

#include "galah_pair.h"
#include "ota.h"
#include "p4_sensors.h"
#include "tcp_console.h"
#include "driver/gpio.h"
#include "driver/i2c_master.h"
#include "driver/spi_master.h"
#include "esp_chip_info.h"
#include "esp_flash.h"
#include "esp_heap_caps.h"
#include "esp_lcd_panel_io.h"
#include "esp_lcd_touch.h"
#include "esp_lcd_touch_gt911.h"
#include "esp_log.h"
#include "esp_timer.h"
#if CONFIG_SPIRAM
#include "esp_psram.h"
#endif
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "lvgl.h"
#include "sdkconfig.h"
#include "station.h"
#include "ui.h"
#if CONFIG_WEATHER_BME280
#include "bme280.h"
#endif

static const char *TAG = "weather_panel";

#define LCD_H_RES 480
#define LCD_V_RES 272
#define LCD_BL_GPIO 1
#define LCD_QSPI_HOST SPI2_HOST
#define LCD_QSPI_CS 45
#define LCD_QSPI_SCLK 47
#define LCD_QSPI_D0 21
#define LCD_QSPI_D1 48
#define LCD_QSPI_D2 40
#define LCD_QSPI_D3 39
#define LCD_QSPI_CLOCK_HZ (32 * 1000 * 1000)

#define LV_DRAW_LINES 40
#define LV_DRAW_BUF_BYTES (LCD_H_RES * LV_DRAW_LINES * 2)

// The vendor's own LVGL build never writes partial windows: it renders into a
// full-frame canvas in PSRAM and flushes the whole 480x272 once per frame.
#define LV_FULL_FRAME_BYTES (LCD_H_RES * LCD_V_RES * 2)

// Arduino_ESP32QSPI::writePixels sends at most 1024 pixels per transaction and
// reorders each pair into a DMA buffer. The reorder stays off the main stack.
#define LCD_MAX_PIXELS_PER_XFER 1024

#define TOUCH_I2C_SDA 8
#define TOUCH_I2C_SCL 4
/* External sensor plug P5 (indoor BME280, bme280.c), on its own bus.
 * Cable order shared by all three boards: 1 GND, 2 3.3V, 3 SCL, 4 SDA
 * (7" CN3 and 10.1" CN4 use the same order). On P5 that is IO17 = SCL, IO18 = SDA. */
#define SENSOR_I2C_PORT I2C_NUM_1
#define SENSOR_I2C_SCL 17
#define SENSOR_I2C_SDA 18
#define TOUCH_RST 38
#define TOUCH_INT 3

static spi_device_handle_t s_lcd_spi;
static spi_transaction_ext_t s_lcd_ext;
static uint8_t *s_pix_dma;
static esp_lcd_touch_handle_t s_touch;
static int s_touch_x_max = LCD_H_RES;
static int s_touch_y_max = LCD_V_RES;
static lv_display_t *s_display;

// Arduino_GFX 1.4.4 nv3041a_init_operations, the table in the supplier sketch
// that is on the glass now. Opcodes match spi_operation_type_t: 0x00 begin,
// 0x07 writeC8D8, 0x0b end, 0x0c delay (one byte, milliseconds).
static const uint8_t nv3041a_144_init[] = {
    0x00, 0x07, 0xff, 0xa5, 0x07, 0x36, 0xc0, 0x07, 0x3a, 0x01, 0x07, 0x41,
    0x03, 0x07, 0x44, 0x15, 0x07, 0x45, 0x15, 0x07, 0x7d, 0x03, 0x07, 0xc1,
    0xab, 0x07, 0xc2, 0x17, 0x07, 0xc3, 0x10, 0x07, 0xc6, 0x3a, 0x07, 0xc7,
    0x25, 0x07, 0xc8, 0x11, 0x07, 0x7a, 0x49, 0x07, 0x6f, 0x2f, 0x07, 0x78,
    0x4b, 0x07, 0xc9, 0x00, 0x07, 0x67, 0x33, 0x07, 0x51, 0x4b, 0x07, 0x52,
    0x7c, 0x07, 0x53, 0x1c, 0x07, 0x54, 0x77, 0x07, 0x46, 0x0a, 0x07, 0x47,
    0x2a, 0x07, 0x48, 0x0a, 0x07, 0x49, 0x1a, 0x07, 0x56, 0x43, 0x07, 0x57,
    0x42, 0x07, 0x58, 0x3c, 0x07, 0x59, 0x64, 0x07, 0x5a, 0x41, 0x07, 0x5b,
    0x3c, 0x07, 0x5c, 0x02, 0x07, 0x5d, 0x3c, 0x07, 0x5e, 0x1f, 0x07, 0x60,
    0x80, 0x07, 0x61, 0x3f, 0x07, 0x62, 0x21, 0x07, 0x63, 0x07, 0x07, 0x64,
    0xe0, 0x07, 0x65, 0x01, 0x07, 0xca, 0x20, 0x07, 0xcb, 0x52, 0x07, 0xcc,
    0x10, 0x07, 0xcd, 0x42, 0x07, 0xd0, 0x20, 0x07, 0xd1, 0x52, 0x07, 0xd2,
    0x10, 0x07, 0xd3, 0x42, 0x07, 0xd4, 0x0a, 0x07, 0xd5, 0x32, 0x07, 0x80,
    0x04, 0x07, 0xa0, 0x00, 0x07, 0x81, 0x07, 0x07, 0xa1, 0x05, 0x07, 0x82,
    0x06, 0x07, 0xa2, 0x04, 0x07, 0x86, 0x2c, 0x07, 0xa6, 0x2a, 0x07, 0x87,
    0x46, 0x07, 0xa7, 0x44, 0x07, 0x83, 0x39, 0x07, 0xa3, 0x39, 0x07, 0x84,
    0x3a, 0x07, 0xa4, 0x3a, 0x07, 0x85, 0x3f, 0x07, 0xa5, 0x3f, 0x07, 0x88,
    0x08, 0x07, 0xa8, 0x08, 0x07, 0x89, 0x0f, 0x07, 0xa9, 0x0f, 0x07, 0x8a,
    0x17, 0x07, 0xaa, 0x17, 0x07, 0x8b, 0x10, 0x07, 0xab, 0x10, 0x07, 0x8c,
    0x16, 0x07, 0xac, 0x16, 0x07, 0x8d, 0x14, 0x07, 0xad, 0x14, 0x07, 0x8e,
    0x11, 0x07, 0xae, 0x11, 0x07, 0x8f, 0x14, 0x07, 0xaf, 0x14, 0x07, 0x90,
    0x06, 0x07, 0xb0, 0x06, 0x07, 0x91, 0x0f, 0x07, 0xb1, 0x0f, 0x07, 0x92,
    0x16, 0x07, 0xb2, 0x16, 0x07, 0xff, 0x00, 0x07, 0x11, 0x00, 0x0b, 0x0c,
    0x78, 0x00, 0x07, 0x29, 0x00, 0x0b, 0x0c, 0x64,
};

static void backlight_set(int level)
{
    gpio_set_level(LCD_BL_GPIO, level);
}

static void lcd_cs(int level)
{
    gpio_set_level(LCD_QSPI_CS, level);
}

static void lcd_poll(void)
{
    ESP_ERROR_CHECK(spi_device_polling_transmit(s_lcd_spi, &s_lcd_ext.base));
}

// Arduino_ESP32QSPI::writeC8D8. Opcode 0x02, command and the one data byte on
// a single line, chip select around this transaction only.
static void lcd_write_c8d8(uint8_t cmd, uint8_t value)
{
    memset(&s_lcd_ext, 0, sizeof(s_lcd_ext));
    s_lcd_ext.base.flags = SPI_TRANS_USE_TXDATA | SPI_TRANS_MULTILINE_CMD | SPI_TRANS_MULTILINE_ADDR;
    s_lcd_ext.base.cmd = 0x02;
    s_lcd_ext.base.addr = ((uint32_t)cmd) << 8;
    s_lcd_ext.base.tx_data[0] = value;
    s_lcd_ext.base.length = 8;
    lcd_cs(0);
    lcd_poll();
    lcd_cs(1);
}

// Arduino_ESP32QSPI::writeCommand. Opcode 0x02 and address (0x00, cmd, 0x00)
// in the command and address phases, no data bytes. A four-byte data-phase
// stand-in plus a pixel XOR looked black only until the panel lost power.
static void lcd_write_command(uint8_t cmd)
{
    memset(&s_lcd_ext, 0, sizeof(s_lcd_ext));
    s_lcd_ext.base.flags = SPI_TRANS_MULTILINE_CMD | SPI_TRANS_MULTILINE_ADDR;
    s_lcd_ext.base.cmd = 0x02;
    s_lcd_ext.base.addr = ((uint32_t)cmd) << 8;
    s_lcd_ext.base.length = 0;
    lcd_cs(0);
    lcd_poll();
    lcd_cs(1);
}

// Arduino_ESP32QSPI::write. One quad byte, opcode 0x32, address 0x003C00.
static void lcd_write_quad_byte(uint8_t value)
{
    memset(&s_lcd_ext, 0, sizeof(s_lcd_ext));
    s_lcd_ext.base.flags = SPI_TRANS_USE_TXDATA | SPI_TRANS_MODE_QIO;
    s_lcd_ext.base.cmd = 0x32;
    s_lcd_ext.base.addr = 0x003c00;
    s_lcd_ext.base.tx_data[0] = value;
    s_lcd_ext.base.length = 8;
    lcd_cs(0);
    lcd_poll();
    lcd_cs(1);
}

// Arduino_DataBus::writeC8D16D16Split. The QSPI class does not override it, so
// the window is a command plus four separate quad bytes, then RAMWR.
static void lcd_window(int x, int y, int w, int h)
{
    const uint16_t x2 = (uint16_t)(x + w - 1);
    const uint16_t y2 = (uint16_t)(y + h - 1);

    lcd_write_command(0x2a);
    lcd_write_quad_byte((uint8_t)(x >> 8));
    lcd_write_quad_byte((uint8_t)x);
    lcd_write_quad_byte((uint8_t)(x2 >> 8));
    lcd_write_quad_byte((uint8_t)x2);

    lcd_write_command(0x2b);
    lcd_write_quad_byte((uint8_t)(y >> 8));
    lcd_write_quad_byte((uint8_t)y);
    lcd_write_quad_byte((uint8_t)(y2 >> 8));
    lcd_write_quad_byte((uint8_t)y2);

    lcd_write_command(0x2c);
}

static void lcd_batch(const uint8_t *ops, size_t len)
{
    for (size_t i = 0; i < len; ++i) {
        switch (ops[i]) {
        case 0x00:
        case 0x0b:
            break;
        case 0x07:
            if (i + 2 >= len) {
                ESP_LOGE(TAG, "init batch truncated");
                return;
            }
            {
                uint8_t cmd = ops[++i];
                uint8_t value = ops[++i];
                lcd_write_c8d8(cmd, value);
            }
            break;
        case 0x0c:
            if (i + 1 >= len) {
                ESP_LOGE(TAG, "init batch truncated");
                return;
            }
            vTaskDelay(pdMS_TO_TICKS(ops[++i]));
            break;
        default:
            ESP_LOGE(TAG, "init batch op 0x%02x at %u", ops[i], (unsigned)i);
            return;
        }
    }
}

// x2 and y2 are exclusive, matching the previous caller. Pixels are packed the
// way Arduino_ESP32QSPI::writePixels packs them (MSB_32_16_16_SET). The panel
// inverts the colours in hardware (INVON). Do not XOR the pixels as well.
static void lcd_pixels(int x1, int y1, int x2, int y2, const void *data)
{
    const uint16_t *src = (const uint16_t *)data;
    size_t count = (size_t)(x2 - x1) * (size_t)(y2 - y1);
    bool first = true;

    lcd_window(x1, y1, x2 - x1, y2 - y1);
    lcd_cs(0);
    while (count) {
        size_t n = count > LCD_MAX_PIXELS_PER_XFER ? LCD_MAX_PIXELS_PER_XFER : count;
        uint32_t *dst = (uint32_t *)s_pix_dma;
        size_t pairs = n / 2;
        for (size_t i = 0; i < pairs; ++i) {
            uint16_t p1 = *src++;
            uint16_t p2 = *src++;
            dst[i] = (((uint32_t)p2 & 0xff00) << 8) | (((uint32_t)p2 & 0xff) << 24) |
                     ((p1 & 0xff00) >> 8) | ((uint32_t)(p1 & 0xff) << 8);
        }
        if (n & 1) {
            uint16_t p1 = *src++;
            s_pix_dma[(n - 1) * 2] = (uint8_t)(p1 >> 8);
            s_pix_dma[(n - 1) * 2 + 1] = (uint8_t)p1;
        }

        memset(&s_lcd_ext, 0, sizeof(s_lcd_ext));
        s_lcd_ext.base.tx_buffer = s_pix_dma;
        s_lcd_ext.base.length = n * 16;
        if (first) {
            s_lcd_ext.base.flags = SPI_TRANS_MODE_QIO;
            s_lcd_ext.base.cmd = 0x32;
            s_lcd_ext.base.addr = 0x003c00;
            first = false;
        } else {
            s_lcd_ext.base.flags = SPI_TRANS_MODE_QIO | SPI_TRANS_VARIABLE_CMD |
                                   SPI_TRANS_VARIABLE_ADDR | SPI_TRANS_VARIABLE_DUMMY;
        }
        lcd_poll();
        count -= n;
    }
    lcd_cs(1);
}

static void display_init(void)
{
    const gpio_config_t bl_config = {
        .mode = GPIO_MODE_OUTPUT,
        .pin_bit_mask = 1ULL << LCD_BL_GPIO,
    };
    ESP_ERROR_CHECK(gpio_config(&bl_config));
    backlight_set(0);

    // Arduino_ESP32QSPI drives CS itself and leaves the peripheral CS unused.
    const gpio_config_t cs_config = {
        .mode = GPIO_MODE_OUTPUT,
        .pin_bit_mask = 1ULL << LCD_QSPI_CS,
    };
    ESP_ERROR_CHECK(gpio_config(&cs_config));
    lcd_cs(1);

    const spi_bus_config_t bus_config = {
        .data0_io_num = LCD_QSPI_D0,
        .data1_io_num = LCD_QSPI_D1,
        .data2_io_num = LCD_QSPI_D2,
        .data3_io_num = LCD_QSPI_D3,
        .data4_io_num = -1,
        .data5_io_num = -1,
        .data6_io_num = -1,
        .data7_io_num = -1,
        .sclk_io_num = LCD_QSPI_SCLK,
        .max_transfer_sz = (LCD_MAX_PIXELS_PER_XFER * 16) + 8,
        .flags = SPICOMMON_BUSFLAG_MASTER | SPICOMMON_BUSFLAG_GPIO_PINS,
    };
    ESP_ERROR_CHECK(spi_bus_initialize(LCD_QSPI_HOST, &bus_config, SPI_DMA_CH_AUTO));

    const spi_device_interface_config_t dev_config = {
        .command_bits = 8,
        .address_bits = 24,
        .dummy_bits = 0,
        .mode = 0,
        .clock_speed_hz = LCD_QSPI_CLOCK_HZ,
        .spics_io_num = -1,
        .queue_size = 1,
        .flags = SPI_DEVICE_HALFDUPLEX,
    };
    ESP_ERROR_CHECK(spi_bus_add_device(LCD_QSPI_HOST, &dev_config, &s_lcd_spi));
    ESP_ERROR_CHECK(spi_device_acquire_bus(s_lcd_spi, portMAX_DELAY));

    s_pix_dma = heap_caps_aligned_alloc(16, LCD_MAX_PIXELS_PER_XFER * 2, MALLOC_CAP_DMA | MALLOC_CAP_INTERNAL);
    if (s_pix_dma == NULL) {
        ESP_LOGE(TAG, "no DMA pixel buffer");
        abort();
    }

    // Reset is unwired. Give the panel a moment after the rails come up, then
    // SWRESET and the 1.4.4 table. IPS true sends INVON with no parameter.
    // Rotation 0 rewrites MADCTL 0xC0 as a command plus one quad byte.
    vTaskDelay(pdMS_TO_TICKS(120));
    lcd_write_command(0x01);
    vTaskDelay(pdMS_TO_TICKS(120));
    lcd_batch(nv3041a_144_init, sizeof(nv3041a_144_init));
    lcd_write_command(0x21);
    lcd_write_command(0x36);
    lcd_write_quad_byte(0xc0);
}

static void touch_init(void)
{
    const i2c_master_bus_config_t bus_config = {
        .i2c_port = I2C_NUM_0,
        .sda_io_num = TOUCH_I2C_SDA,
        .scl_io_num = TOUCH_I2C_SCL,
        .clk_source = I2C_CLK_SRC_DEFAULT,
        .glitch_ignore_cnt = 7,
        .flags.enable_internal_pullup = true,
    };
    i2c_master_bus_handle_t bus = NULL;
    ESP_ERROR_CHECK(i2c_new_master_bus(&bus_config, &bus));

    esp_lcd_panel_io_handle_t tp_io = NULL;
    const esp_lcd_panel_io_i2c_config_t tp_io_config = {
        .dev_addr = ESP_LCD_TOUCH_IO_I2C_GT911_ADDRESS,
        .control_phase_bytes = 1,
        .dc_bit_offset = 0,
        .lcd_cmd_bits = 16,
        .lcd_param_bits = 0,
        .scl_speed_hz = 400000,
        .flags.disable_control_phase = 1,
    };
    ESP_ERROR_CHECK(esp_lcd_new_panel_io_i2c(bus, &tp_io_config, &tp_io));

    // GT911 latches its I2C address from INT during reset; passing dev_addr in
    // driver_data makes the driver drive INT and select 0x5D deterministically.
    static esp_lcd_touch_io_gt911_config_t gt911_config = {
        .dev_addr = ESP_LCD_TOUCH_IO_I2C_GT911_ADDRESS,
    };

    const esp_lcd_touch_config_t tp_config = {
        .x_max = LCD_H_RES,
        .y_max = LCD_V_RES,
        .rst_gpio_num = TOUCH_RST,
        .int_gpio_num = TOUCH_INT,
        .levels = {
            .reset = 0,
            .interrupt = 0,
        },
        .flags = {
            .swap_xy = 0,
            .mirror_x = 0,
            .mirror_y = 0,
        },
        .driver_data = &gt911_config,
    };
    ESP_ERROR_CHECK(esp_lcd_touch_new_i2c_gt911(tp_io, &tp_config, &s_touch));

    uint8_t range[4] = {0};
    if (esp_lcd_panel_io_rx_param(s_touch->io, 0x8048, range, sizeof(range)) == ESP_OK) {
        int x_max = range[0] | (range[1] << 8);
        int y_max = range[2] | (range[3] << 8);
        ESP_LOGI(TAG, "GT911 range %d x %d", x_max, y_max);
        if (x_max >= LCD_H_RES && y_max >= LCD_V_RES) {
            s_touch_x_max = x_max;
            s_touch_y_max = y_max;
        }
    }
}

static uint32_t lv_tick_cb(void)
{
    return (uint32_t)(esp_timer_get_time() / 1000);
}

static void lv_flush_cb(lv_display_t *display, const lv_area_t *area, uint8_t *px_map)
{
    lcd_pixels(area->x1, area->y1, area->x2 + 1, area->y2 + 1, px_map);
    lv_display_flush_ready(display);
}

static void touch_read_cb(lv_indev_t *indev, lv_indev_data_t *data)
{
    (void)indev;
    uint16_t x = 0;
    uint16_t y = 0;
    uint16_t strength = 0;
    uint8_t count = 0;

    static int last_x;
    static int last_y;
    static int64_t last_down_us;
    esp_lcd_touch_read_data(s_touch);
    const bool pressed = esp_lcd_touch_get_coordinates(s_touch, &x, &y, &strength, &count, 1);
    if (pressed && count > 0) {
        if (s_touch_x_max > LCD_H_RES) {
            x = (uint16_t)((uint32_t)x * (LCD_H_RES - 1) / (uint32_t)(s_touch_x_max - 1));
        }
        if (s_touch_y_max > LCD_V_RES) {
            y = (uint16_t)((uint32_t)y * (LCD_V_RES - 1) / (uint32_t)(s_touch_y_max - 1));
        }
        last_x = x;
        last_y = y;
        last_down_us = esp_timer_get_time();
        data->point.x = x;
        data->point.y = y;
        data->state = LV_INDEV_STATE_PRESSED;
        ui_pointer(x, y, true);
    } else if (last_down_us != 0 && esp_timer_get_time() - last_down_us < 80000) {
        /* GT911 clears its ready bit between scans. Hold the point across that gap. */
        data->point.x = last_x;
        data->point.y = last_y;
        data->state = LV_INDEV_STATE_PRESSED;
        ui_pointer(last_x, last_y, true);
    } else {
        data->point.x = last_x;
        data->point.y = last_y;
        data->state = LV_INDEV_STATE_RELEASED;
        ui_pointer(last_x, last_y, false);
    }
}

static void sensors_start(void)
{
    const i2c_master_bus_config_t bus_config = {
        .i2c_port = SENSOR_I2C_PORT,
        .sda_io_num = SENSOR_I2C_SDA,
        .scl_io_num = SENSOR_I2C_SCL,
        .clk_source = I2C_CLK_SRC_DEFAULT,
        .glitch_ignore_cnt = 7,
        .flags.enable_internal_pullup = true,
    };
    i2c_master_bus_handle_t bus = NULL;
    if (i2c_new_master_bus(&bus_config, &bus) == ESP_OK) {
        p4_sensors_start(bus);
    } else {
        ESP_LOGW(TAG, "sensor I2C bus failed; sensors skipped");
    }
}

static void lvgl_init(void)
{
    lv_init();
    lv_tick_set_cb(lv_tick_cb);

    s_display = lv_display_create(LCD_H_RES, LCD_V_RES);
    uint8_t *buffer = heap_caps_malloc(LV_FULL_FRAME_BYTES, MALLOC_CAP_SPIRAM);
    if (buffer == NULL) {
        ESP_LOGE(TAG, "no PSRAAM display buffer");
        abort();
    }
    lv_display_set_buffers(s_display, buffer, NULL, LV_FULL_FRAME_BYTES,
                           LV_DISPLAY_RENDER_MODE_FULL);
    lv_display_set_flush_cb(s_display, lv_flush_cb);
    lv_display_set_default(s_display);

    lv_indev_t *indev = lv_indev_create();
    lv_indev_set_type(indev, LV_INDEV_TYPE_POINTER);
    lv_indev_set_read_cb(indev, touch_read_cb);
    lv_indev_set_display(indev, s_display);

    ui_init();
}

static void ui_task(void *arg);

void app_main(void)
{
    esp_chip_info_t chip;
    esp_chip_info(&chip);

    uint32_t flash_size = 0;
    esp_flash_get_size(NULL, &flash_size);
    uint32_t psram_size = 0;
#if CONFIG_SPIRAM
    psram_size = (uint32_t)esp_psram_get_size();
#endif

    ESP_LOGI(TAG, "Weather panel firmware");
    ESP_LOGI(TAG, "chip=%d cores=%u revision=%u flash=%" PRIu32 " bytes psram=%" PRIu32 " bytes",
             chip.model, chip.cores, chip.revision, flash_size, psram_size);

    display_init();
    touch_init();
    sensors_start(); /* optional BME280 / VEML6030 on P5, I2C1 */
    lvgl_init();
    backlight_set(1);
    ESP_LOGI(TAG, "NV3041A + GT911 + LVGL ready");

    // The main task is 3584 bytes. The first full-frame flush through the QSPI
    // driver overflows it and the reboot looks like a white flash. LVGL runs
    // on its own stack.
    const BaseType_t created = xTaskCreatePinnedToCore(ui_task, "ui", 24576, NULL, 5, NULL, 1);
    if (created != pdPASS) {
        ESP_LOGE(TAG, "ui task create failed");
        abort();
    }
    station_start();
    galah_pair_start(); /* galah token and pairing */
    ota_start(); /* after Wi-Fi and NVS are up */
    tcp_console_start(); /* LAN-only TCP log/dev console; only opens on the test channel */
#if CONFIG_WEATHER_BME280
    // Starts a task; probing and reading happen there, so a missing sensor
    // never delays boot.
    bme280_start(SENSOR_I2C_PORT, SENSOR_I2C_SCL, SENSOR_I2C_SDA);
#endif
}

static void ui_task(void *arg)
{
    (void)arg;
    while (true) {
        ui_tick();
        lv_timer_handler();
        vTaskDelay(pdMS_TO_TICKS(5));
    }
}
