# Board selection: set WEATHER_BOARD=<board> in the environment (scripts/build.sh does).
# The default is the 4.3" jc4827w543, so a plain idf.py build is unchanged.
# The component's early requirements scan does not see -D cache entries, so
# the environment variable is the reliable carrier.
if(NOT DEFINED WEATHER_BOARD)
    if(DEFINED ENV{WEATHER_BOARD})
        set(WEATHER_BOARD "$ENV{WEATHER_BOARD}")
    else()
        set(WEATHER_BOARD jc4827w543)
    endif()
endif()

if(WEATHER_BOARD STREQUAL "jc1060p470")
    # 7" ESP32-P4: JD9165 over MIPI-DSI, GT911, LVGL through esp_lvgl_port.
    # The network layer is a placeholder (station_demo.c) until esp_hosted
    # to the ESP32-C6 is wired in.
    idf_component_register(SRCS "p4_main.c" "ui_7in.c" "station_demo.c"
                           INCLUDE_DIRS "."
                           PRIV_INCLUDE_DIRS "../boards/jc1060p470"
                           REQUIRES esp_lcd esp_driver_gpio esp_driver_i2c esp_driver_ledc
                                    esp_hw_support esp_psram esp_timer lvgl esp_lvgl_port
                                    esp_lcd_jd9165 esp_lcd_touch esp_lcd_touch_gt911)
elseif(WEATHER_BOARD STREQUAL "jc4827w543")
    idf_component_register(SRCS "app_main.c" "station.c" "ui.c" "ui_wifi.c" "wifi_setup.c" "wifi_portal.c"
                           INCLUDE_DIRS "."
                           REQUIRES esp_lcd_nv3041a esp_lcd spi_flash esp_psram esp_timer driver
                                    lvgl esp_lcd_touch esp_lcd_touch_gt911
                                    nvs_flash esp_wifi esp_netif esp_event esp_http_client json
                                    esp_http_server lwip)
else()
    message(FATAL_ERROR "WEATHER_BOARD '${WEATHER_BOARD}' has no firmware yet (jc4827w543 or jc1060p470)")
endif()
