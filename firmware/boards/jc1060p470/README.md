# JC1060P470C: 7" weather console (ESP32-P4 + C6)

**Phase 1 runs on the bench.** The 7" UI renders on the panel from a built-in
sample snapshot ("Demo data, no network"). Wi-Fi through the ESP32-C6
(esp_hosted) is phase 2, and the weather photos from microSD are not written yet.

- **Design:** [docs/DESIGN-7IN-JC1060P470.md](../../../docs/DESIGN-7IN-JC1060P470.md)
- **Browser preview:** python3 preview/serve.py, then open /7in.

| | |
|---|---|
| Guition model | JC1060P470C |
| MCU | ESP32-P4 (rev v3.x) with an ESP32-C6 for Wi-Fi/BLE |
| Display | 7" IPS, 1024x600, landscape, JD9165 over MIPI-DSI (2 lanes, 750 Mbps, DPI clock 52 MHz) |
| Touch | GT911 at 0x5D, I2C port 1, SDA 7, SCL 8, no reset or interrupt pin |
| Pins | LCD reset GPIO0, backlight GPIO23 (LEDC, 20 kHz) |
| Memory | 16 MB flash, 32 MB PSRAM at 200 MHz |
| ESP-IDF | 6.1.1 (Python 3.13 environment) |

## Build and flash

    ./firmware/scripts/build.sh jc1060p470
    ./firmware/scripts/flash.sh --board jc1060p470 --port /dev/cu.usbmodemXXXX

- build.sh sets WEATHER_BOARD, which main/CMakeLists.txt uses to pick the P4
  sources (p4_main.c, ui_7in.c, station_demo.c). It uses its own
  dependencies.lock inside the build folder.
- The board's USB reset drops it into download mode, so flash.sh resets it with
  the watchdog (--after watchdog-reset). Use the same for any serial monitor.
- The JD9165 register table is in jd9165_init.inc next to this file. It is the
  panel init sequence for the V3 board, taken from the supplier's (Guition) demo
  BSP and included as functional hardware configuration data; the header in the
  file gives its source. A clean checkout builds without the supplier pack.
  Other panel revisions may need a different sequence.

## Known limits (phase 1)

- Stock Montserrat fonts: big numbers are the 48 px font scaled up, and the
  caption uses "(c)" and a bullet because those fonts have no (c) or middle-dot
  glyphs. A custom font (lv_font_conv or Tiny TTF) fixes both.
- Backdrop is a gradient chosen from the weather. The scrim, tabs and caption
  code follow the design; the microSD photo loader and caption sidecar wiring
  (ui_7in_caption_from_json is written) are not connected yet.
- Network is stubbed. Wi-Fi setup, the portal and station.c are 4.3" only for now.
