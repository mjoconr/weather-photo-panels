idf_component_register(SRCS "app_main.c" "station.c" "ui.c"
                       INCLUDE_DIRS "."
                       REQUIRES esp_lcd_nv3041a esp_lcd spi_flash esp_psram esp_timer driver
                                lvgl esp_lcd_touch esp_lcd_touch_gt911
                                nvs_flash esp_wifi esp_netif esp_event esp_http_client json)
