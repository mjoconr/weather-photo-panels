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
    # Wi-Fi goes through the onboard ESP32-C6 (esp_wifi_remote + esp_hosted).
    # station.c, wifi_setup.c, wifi_portal.c and ui_wifi.c are shared with the
    # 4.3" board. WEATHER_DEMO=1 builds the offline demo data (station_demo.c)
    # instead of station.c, for screenshots and bench tests.
    # assets/: Inter bitmap fonts (compiled in), icon PNGs and sample photos
    # (embedded in flash). Regenerate with tools/gen_assets.js.
    file(GLOB UI_FONTS "assets/fonts/*.c")
    file(GLOB UI_PNGS "assets/icons/*.png")
    file(GLOB UI_JPGS "assets/photos/*.jpg")
    file(GLOB UI_JSONS "assets/photos/*.json")
    if("$ENV{WEATHER_DEMO}" STREQUAL "1")
        set(P4_STATION "station_demo.c")
    else()
        set(P4_STATION "station.c")
    endif()
    idf_component_register(SRCS "p4_main.c" "ui_7in.c" "ui_photos.c" "photo_embedded.c" ${P4_STATION}
                                "photo_sd.c" "photo_galah.c" "photo_match.c" "ota.c" "galah_pair.c" "moon.c" "wifi_setup.c" "wifi_portal.c" "ui_wifi.c" ${UI_FONTS}
                           INCLUDE_DIRS "."
                           PRIV_INCLUDE_DIRS "../boards/jc1060p470"
                           EMBED_FILES ${UI_PNGS} ${UI_JPGS}
                           EMBED_TXTFILES ${UI_JSONS}
                           REQUIRES esp_lcd esp_driver_gpio esp_driver_i2c esp_driver_ledc esp_driver_jpeg esp_driver_ppa
                                    esp_hw_support esp_psram esp_timer lvgl esp_lvgl_port
                                    esp_lcd_jd9165 esp_lcd_touch esp_lcd_touch_gt911
                                    nvs_flash esp_wifi esp_netif esp_event esp_http_server esp_http_client lwip cjson mbedtls
                                    fatfs sdmmc esp_driver_sdmmc app_update esp_app_format)
    # snprintf into fixed buffers truncates on purpose; GCC's static guess at the
    # worst case is not useful here.
    target_compile_options(${COMPONENT_LIB} PRIVATE -Wno-format-truncation)
    # Debug aid: WEATHER_SNAPSHOT=1 dumps screenshots over the console.
    if("$ENV{WEATHER_SNAPSHOT}" STREQUAL "1")
        target_sources(${COMPONENT_LIB} PRIVATE "ui_snapshot.c")
        target_compile_definitions(${COMPONENT_LIB} PRIVATE UI_SNAPSHOT_DEBUG)
    endif()
elseif(WEATHER_BOARD STREQUAL "jc4827w543")
    idf_component_register(SRCS "app_main.c" "station.c" "ui.c" "ui_wifi.c" "wifi_setup.c" "wifi_portal.c" "ota.c" "galah_pair.c" "moon.c"
                           INCLUDE_DIRS "."
                           REQUIRES esp_lcd_nv3041a esp_lcd spi_flash esp_psram esp_timer driver
                                    lvgl esp_lcd_touch esp_lcd_touch_gt911
                                    nvs_flash esp_wifi esp_netif esp_event esp_http_client cjson
                                    esp_http_server lwip mbedtls app_update esp_app_format)
else()
    message(FATAL_ERROR "WEATHER_BOARD '${WEATHER_BOARD}' has no firmware yet (jc4827w543 or jc1060p470)")
endif()

# OTA (ota.c): the board id galah files images under, and a test-only build
# whose health check always fails (WEATHER_OTA_FAIL_HEALTH=1), to check rollback.
target_compile_definitions(${COMPONENT_LIB} PRIVATE WEATHER_BOARD_ID="${WEATHER_BOARD}")
if("$ENV{WEATHER_OTA_FAIL_HEALTH}" STREQUAL "1")
    target_compile_definitions(${COMPONENT_LIB} PRIVATE WEATHER_OTA_FAIL_HEALTH)
endif()
