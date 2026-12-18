# Built only for the 10.1" JC8012P4A1C (WEATHER_BOARD=jc8012p4a1, set by
# scripts/build.sh); the other boards get an empty component.
if("$ENV{WEATHER_BOARD}" STREQUAL "jc8012p4a1")
    idf_component_register(SRCS "esp_lcd_touch_gsl3680.c" "gsl_point_id.c"
                           INCLUDE_DIRS "include"
                           REQUIRES esp_lcd esp_lcd_touch
                           PRIV_REQUIRES esp_driver_gpio esp_driver_i2c)
    # Supplier code: keep its warnings out of the build log.
    target_compile_options(${COMPONENT_LIB} PRIVATE -w)
else()
    idf_component_register()
endif()
