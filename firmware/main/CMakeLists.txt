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

if(WEATHER_BOARD STREQUAL "jc1060p470" OR WEATHER_BOARD STREQUAL "jc8012p4a1")
    # ESP32-P4 boards. 7" jc1060p470: JD9165 over MIPI-DSI, GT911, ui_7in.c.
    # 10.1" jc8012p4a1: JD9365 over MIPI-DSI, GSL3680 (managed guition/esp_lcd_touch_gsl3680, MIT), ui_10in.c,
    # 800x1280 portrait photo frame. Both use LVGL through esp_lvgl_port.
    # Wi-Fi goes through the onboard ESP32-C6 (esp_wifi_remote + esp_hosted).
    # station.c, wifi_setup.c, wifi_portal.c and ui_wifi.c are shared with the
    # 4.3" board. WEATHER_DEMO=1 builds the offline demo data (station_demo.c)
    # instead of station.c, for screenshots and bench tests.
    # assets/: Inter bitmap fonts (compiled in; unused ones are dropped at link
    # time), icon PNGs and sample photos (embedded in flash). The 10.1" has
    # its own 800x1280 samples in assets/photos10. Regenerate with tools/gen_assets.js.
    if(WEATHER_BOARD STREQUAL "jc8012p4a1")
        set(P4_UI "ui_10in.c")
        set(P4_PHOTOS "assets/photos10")
        set(P4_PANEL_REQS esp_lcd_jd9365 esp_lcd_touch_gsl3680)
        set(P4_PANEL_W 800)
        set(P4_PANEL_H 1280)
    else()
        set(P4_UI "ui_7in.c")
        set(P4_PHOTOS "assets/photos")
        set(P4_PANEL_REQS esp_lcd_jd9165 esp_lcd_touch_gt911)
        set(P4_PANEL_W 1024)
        set(P4_PANEL_H 600)
    endif()
    file(GLOB UI_FONTS "assets/fonts/*.c")
    file(GLOB UI_PNGS "assets/icons/*.png")
    file(GLOB UI_JPGS "${P4_PHOTOS}/*.jpg")
    file(GLOB UI_JSONS "${P4_PHOTOS}/*.json")
    if("$ENV{WEATHER_DEMO}" STREQUAL "1")
        set(P4_STATION "station_demo.c")
    else()
        set(P4_STATION "station.c")
    endif()
    # LAN-only TCP log/dev console on port 2323. It is runtime-gated on galah
    # serving the test channel; WEATHER_DEV_CONSOLE=0 leaves it out entirely
    # for a stable/family build.
    set(P4_CONSOLE "tcp_console.c")
    idf_component_register(SRCS "p4_main.c" "p4_sensors.c" "p4_radar.c" ${P4_CONSOLE} ${P4_UI} "ui_photos.c" "photo_embedded.c" ${P4_STATION}
                                "night_mode.c" "photo_sd.c" "photo_galah.c" "photo_match.c" "ota.c" "galah_pair.c" "moon.c" "wifi_setup.c" "wifi_portal.c" "ui_wifi.c" ${UI_FONTS}
                           INCLUDE_DIRS "."
                           PRIV_INCLUDE_DIRS "../boards/${WEATHER_BOARD}"
                           EMBED_FILES ${UI_PNGS} ${UI_JPGS}
                           EMBED_TXTFILES ${UI_JSONS}
                           REQUIRES esp_lcd esp_driver_gpio esp_driver_i2c esp_driver_ledc esp_driver_jpeg esp_driver_ppa esp_driver_uart
                                    esp_hw_support esp_psram esp_timer lvgl esp_lvgl_port
                                    esp_lcd_touch ${P4_PANEL_REQS}
                                    nvs_flash esp_wifi esp_netif esp_event esp_http_server esp_http_client lwip cjson mbedtls
                                    fatfs sdmmc esp_driver_sdmmc app_update esp_app_format)
    # snprintf into fixed buffers truncates on purpose; GCC's static guess at the
    # worst case is not useful here.
    target_compile_options(${COMPONENT_LIB} PRIVATE -Wno-format-truncation)
    # Panel size for the shared P4 code (ui_photos.h: PHOTO_W/PHOTO_H, galah's ?size=).
    target_compile_definitions(${COMPONENT_LIB} PRIVATE PANEL_W=${P4_PANEL_W} PANEL_H=${P4_PANEL_H})
    if(WEATHER_BOARD STREQUAL "jc8012p4a1")
        target_compile_definitions(${COMPONENT_LIB} PRIVATE WEATHER_BOARD_JC8012P4A1=1)
    else()
        target_compile_definitions(${COMPONENT_LIB} PRIVATE WEATHER_BOARD_JC1060P470=1)
    endif()
    # Debug aid: WEATHER_SNAPSHOT=1 dumps screenshots over the console.
    if("$ENV{WEATHER_SNAPSHOT}" STREQUAL "1")
        target_sources(${COMPONENT_LIB} PRIVATE "ui_snapshot.c")
        target_compile_definitions(${COMPONENT_LIB} PRIVATE UI_SNAPSHOT_DEBUG)
    endif()
elseif(WEATHER_BOARD STREQUAL "jc4827w543")
    idf_component_register(SRCS "app_main.c" "station.c" "ui.c" "ui_wifi.c" "wifi_setup.c" "wifi_portal.c" "ota.c" "galah_pair.c" "moon.c" "tcp_console.c" "p4_sensors.c" "bme280.c" "indoor_push.c"
                           INCLUDE_DIRS "."
                           REQUIRES esp_lcd_nv3041a esp_lcd spi_flash esp_psram esp_timer driver esp_driver_i2c
                                    lvgl esp_lcd_touch esp_lcd_touch_gt911
                                    nvs_flash esp_wifi esp_netif esp_event esp_http_client cjson
                                    esp_http_server lwip mbedtls app_update esp_app_format)
    target_compile_definitions(${COMPONENT_LIB} PRIVATE WEATHER_BOARD_JC4827W543=1)
else()
    message(FATAL_ERROR "WEATHER_BOARD '${WEATHER_BOARD}' has no firmware yet (jc4827w543, jc1060p470 or jc8012p4a1)")
endif()

# OTA (ota.c): the board id galah files images under, and a test-only build
# whose health check always fails (WEATHER_OTA_FAIL_HEALTH=1), to check rollback.
target_compile_definitions(${COMPONENT_LIB} PRIVATE WEATHER_BOARD_ID="${WEATHER_BOARD}")
if("$ENV{WEATHER_OTA_FAIL_HEALTH}" STREQUAL "1")
    target_compile_definitions(${COMPONENT_LIB} PRIVATE WEATHER_OTA_FAIL_HEALTH)
endif()

if(DEFINED ENV{WEATHER_DEV_CONSOLE})
    target_compile_definitions(${COMPONENT_LIB} PRIVATE WEATHER_DEV_CONSOLE=$ENV{WEATHER_DEV_CONSOLE})
endif()
