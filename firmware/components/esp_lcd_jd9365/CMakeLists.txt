# Built only for the 10.1" JC8012P4A1C (WEATHER_BOARD=jc8012p4a1, set by
# scripts/build.sh); the other boards get an empty component.
if("$ENV{WEATHER_BOARD}" STREQUAL "jc8012p4a1")
    idf_component_register(SRCS "esp_lcd_jd9365.c"
                           INCLUDE_DIRS "include"
                           REQUIRES esp_lcd
                           PRIV_REQUIRES esp_driver_gpio)
else()
    idf_component_register()
endif()
