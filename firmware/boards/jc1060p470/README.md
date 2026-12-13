# JC1060P470C: 7″ weather console (ESP32-P4 + C6)

**No application for this board yet.** The design is written and can be tried
in the browser; the firmware follows when the hardware is on the bench.

- **Design:** [docs/DESIGN-7IN-JC1060P470.md](../../../docs/DESIGN-7IN-JC1060P470.md):
  Open Photo + Scrim layout, four pages (Now, Today, Forecast, Pressure · Wind · Rain),
  whole-number hPa, weather-driven microSD backgrounds (`/bg/sunny|cloudy|rain|storm|night/`).
- **Browser preview:** `python3 preview/serve.py` then open `/7in` (live data from
  `$WEATHER_UPSTREAM`). See [preview/README.md](../../../preview/README.md).

| | |
|---|---|
| Guition model | JC1060P470C |
| MCU | ESP32-P4 with an ESP32-C6 for Wi-Fi/BLE |
| Display | 7″ IPS, 1024×600, landscape, JD9165 over MIPI-DSI |
| Memory | 16 MB flash, 32 MB PSRAM, microSD slot |
| Role | landscape weather console: same JSON as the 4.3″ ([weather-sources](../../../weather-sources/README.md)), full-screen weather photos |
| ESP-IDF | 6.x (the version that supports the P4 v3.x silicon) |

What exists:

- `sdkconfig.defaults`: sets 16 MB flash and the partition table path.
- `partitions.csv`: 6 MB factory app and SPIFFS, no OTA.
- `../../scripts/build.sh jc1060p470` selects target `esp32p4` and ESP-IDF 6.x. It has not been run for this board.

Pins (backlight, touch, SDMMC) are still to be recorded here from the vendor
pack at bring-up. Specs above come from the supplier listing and have not been
verified on hardware. The vendor pack is not in the repository.
