#include <inttypes.h>

#include "driver/gpio.h"
#include "driver/spi_master.h"
#include "esp_chip_info.h"
#include "esp_flash.h"
#include "esp_heap_caps.h"
#include "esp_lcd_panel_io.h"
#include "esp_lcd_panel_ops.h"
#include "esp_lcd_panel_vendor.h"
#include "esp_lcd_nv3041a.h"
#include "esp_log.h"
#if CONFIG_SPIRAM
#include "esp_psram.h"
#endif
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

static const char *TAG = "pineview";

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

static esp_lcd_panel_handle_t s_panel;
static uint16_t *s_frame;

static void backlight_set(int level)
{
    gpio_set_level(LCD_BL_GPIO, level);
}

static void display_init(void)
{
    const gpio_config_t bl_config = {
        .mode = GPIO_MODE_OUTPUT,
        .pin_bit_mask = 1ULL << LCD_BL_GPIO,
    };
    ESP_ERROR_CHECK(gpio_config(&bl_config));
    backlight_set(0);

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
        .quadwp_io_num = -1,
        .quadhd_io_num = -1,
        .max_transfer_sz = LCD_H_RES * LCD_V_RES * sizeof(uint16_t) + 64,
    };
    ESP_ERROR_CHECK(spi_bus_initialize(LCD_QSPI_HOST, &bus_config, SPI_DMA_CH_AUTO));

    esp_lcd_panel_io_handle_t io = NULL;
    const esp_lcd_panel_io_spi_config_t io_config = {
        .cs_gpio_num = LCD_QSPI_CS,
        .dc_gpio_num = -1,
        .spi_mode = 0,
        .pclk_hz = LCD_QSPI_CLOCK_HZ,
        .trans_queue_depth = 10,
        .lcd_cmd_bits = 32,
        .lcd_param_bits = 8,
        .flags.quad_mode = true,
    };
    ESP_ERROR_CHECK(esp_lcd_new_panel_io_spi((esp_lcd_spi_bus_handle_t)LCD_QSPI_HOST, &io_config, &io));

    const esp_lcd_panel_dev_config_t panel_config = {
        .reset_gpio_num = -1,
        .rgb_ele_order = LCD_RGB_ELEMENT_ORDER_RGB,
        .bits_per_pixel = 16,
    };
    ESP_ERROR_CHECK(esp_lcd_new_panel_nv3041a(io, &panel_config, &s_panel));
    ESP_ERROR_CHECK(esp_lcd_panel_reset(s_panel));
    ESP_ERROR_CHECK(esp_lcd_panel_init(s_panel));
    ESP_ERROR_CHECK(esp_lcd_panel_invert_color(s_panel, true));
    ESP_ERROR_CHECK(esp_lcd_panel_disp_on_off(s_panel, true));

    s_frame = heap_caps_malloc((size_t)LCD_H_RES * LCD_V_RES * sizeof(uint16_t), MALLOC_CAP_SPIRAM);
    if (s_frame == NULL) {
        ESP_LOGE(TAG, "no PSRAM frame buffer");
        abort();
    }
    backlight_set(1);
}

static uint16_t wire_colour(uint16_t colour)
{
    // The NV3041A QSPI path expects RGB565 in big-endian byte order.
    return (uint16_t)((colour >> 8) | (colour << 8));
}

static void display_show(void)
{
    ESP_ERROR_CHECK(esp_lcd_panel_draw_bitmap(s_panel, 0, 0, LCD_H_RES, LCD_V_RES, s_frame));
}

static void draw_colour_bars(void)
{
    // Left to right: white, yellow, cyan, green, magenta, red, blue, black.
    static const uint16_t bars[] = {
        0xFFFF, 0xFFE0, 0x07FF, 0x07E0,
        0xF81F, 0xF800, 0x001F, 0x0000,
    };
    const size_t bar_count = sizeof(bars) / sizeof(bars[0]);
    const size_t bar_height = 190;

    for (size_t y = 0; y < bar_height; ++y) {
        for (size_t x = 0; x < LCD_H_RES; ++x) {
            size_t bar = (x * bar_count) / LCD_H_RES;
            s_frame[y * LCD_H_RES + x] = wire_colour(bars[bar]);
        }
    }

    // Greyscale strip: black, 25%, 50%, 75%, white.
    static const uint16_t grey[] = {0x0000, 0x2104, 0x4208, 0x8410, 0xFFFF};
    const size_t grey_count = sizeof(grey) / sizeof(grey[0]);
    for (size_t y = bar_height; y < LCD_V_RES; ++y) {
        for (size_t x = 0; x < LCD_H_RES; ++x) {
            size_t step = (x * grey_count) / LCD_H_RES;
            s_frame[y * LCD_H_RES + x] = wire_colour(grey[step]);
        }
    }
    display_show();
}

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

    ESP_LOGI(TAG, "Pineview weather firmware");
    ESP_LOGI(TAG, "chip=%d cores=%u revision=%u flash=%" PRIu32 " bytes psram=%" PRIu32 " bytes",
             chip.model, chip.cores, chip.revision, flash_size, psram_size);

    display_init();
    ESP_LOGI(TAG, "NV3041A QSPI panel initialised");

    draw_colour_bars();
    ESP_LOGI(TAG, "colour bars: white yellow cyan green magenta red blue black");

    while (true) {
        vTaskDelay(pdMS_TO_TICKS(5000));
    }
}
