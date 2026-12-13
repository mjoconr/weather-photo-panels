# JC4827W543: 4.3″ weather console (ESP32-S3)

The only board with an application today. The code is in [../../main/](../../main/);
this folder holds only the board-specific build settings:

- `sdkconfig.defaults`: 4 MB flash, USB-Serial/JTAG console, octal PSRAM, LVGL fonts.
- `partitions.csv`: one factory app (about 3 MB) and SPIFFS. No OTA.

| | |
|---|---|
| Guition model | JC4827W543 (the seller lists it as JC4827W543C/R_I; C is capacitive touch, R is resistive) |
| MCU | ESP32-S3, 4 MB flash, 8 MB octal PSRAM |
| Display | 4.3″ IPS, 480×272, NV3041A over QSPI (`../../components/esp_lcd_nv3041a`) |
| Touch | GT911 capacitive over I²C. The firmware only drives the GT911, so a resistive (XPT2046) unit is not supported yet |
| Pins used by the firmware | QSPI CS 45, SCLK 47, D0-D3 21/48/40/39 at 32 MHz; backlight GPIO 1; touch SDA 8, SCL 4, RST 38, INT 3 |
| ESP-IDF | 5.5.4 |

```sh
./firmware/scripts/build.sh jc4827w543
./firmware/scripts/flash.sh --board jc4827w543 --port /dev/cu.usbmodemXXXX
```

See [../../README.md](../../README.md) for the build and flash details,
[../../../weather-sources/README.md](../../../weather-sources/README.md) for the weather data it needs,
[../../../hardware/](../../../hardware/README.md) for enclosures, and
[../../../docs/DISPLAY-BRINGUP-NOTES.md](../../../docs/DISPLAY-BRINGUP-NOTES.md)
for what was learned bringing the panel up.
