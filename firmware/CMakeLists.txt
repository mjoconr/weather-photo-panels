cmake_minimum_required(VERSION 3.16)

# Firmware version (esp_app_desc_t.version), which the OTA check compares: a UTC
# build stamp and the git commit, e.g. 202612161305-113425f (a trailing "d"
# marks uncommitted firmware changes). scripts/build.sh passes a fresh one on
# every build; a plain idf.py build stamps it when CMake configures.
if(DEFINED WEATHER_VERSION AND NOT WEATHER_VERSION STREQUAL "")
    set(PROJECT_VER "${WEATHER_VERSION}")
else()
    string(TIMESTAMP _weather_stamp "%Y%m%d%H%M" UTC)
    set(PROJECT_VER "${_weather_stamp}-dev")
endif()

include($ENV{IDF_PATH}/tools/cmake/project.cmake)
project(weather_panel)
