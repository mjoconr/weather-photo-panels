idf_component_register(SRCS "app_main.c"
                       INCLUDE_DIRS "."
                       REQUIRES esp_lcd_nv3041a esp_lcd spi_flash esp_psram driver)
