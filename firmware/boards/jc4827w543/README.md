# JC4827W543: 4.3″ weather console (ESP32-S3)

The code is in [../../main/](../../main/), shared with the 7″ and 10.1″ boards;
this folder holds only the board-specific build settings:

- `sdkconfig.defaults`: 4 MB flash, USB-Serial/JTAG console, octal PSRAM, LVGL fonts.
- `partitions.csv`: two 1.94 MiB OTA app slots (`ota_0`, `ota_1`) with rollback,
  plus `otadata`. No SPIFFS.

| | |
|---|---|
| Guition model | JC4827W543 (the seller lists it as JC4827W543C/R_I; C is capacitive touch, R is resistive) |
| MCU | ESP32-S3, 4 MB flash, 8 MB octal PSRAM |
| Display | 4.3″ IPS, 480×272, NV3041A over QSPI (`../../components/esp_lcd_nv3041a`) |
| Touch | GT911 capacitive over I²C. The firmware only drives the GT911, so a resistive (XPT2046) unit is not supported yet |
| Pins used by the firmware | QSPI CS 45, SCLK 47, D0-D3 21/48/40/39 at 32 MHz; backlight GPIO 1; touch SDA 8, SCL 4, RST 38, INT 3 |
| ESP-IDF | 6.1.1 |

```sh
./firmware/scripts/build.sh jc4827w543
./firmware/scripts/flash.sh --board jc4827w543 --port /dev/cu.usbmodemXXXX
```

See [../../README.md](../../README.md) for the build and flash details,
[../../../weather-sources/README.md](../../../weather-sources/README.md) for the weather data it needs,
[../../../hardware/](../../../hardware/README.md) for enclosures, and
[../../../docs/DISPLAY-BRINGUP-NOTES.md](../../../docs/DISPLAY-BRINGUP-NOTES.md)
for what was learned bringing the panel up.

## Sensor plug (P5)

P5 is a 4-pin plug: 1 GND, 2 3.3V, 3 IO17, 4 IO18. The firmware probes it at
boot for the shared optional sensor drivers (`p4_sensors.c`, the same used on
the 7" CN3): the Galah Universal Sensor PCB (`sht40-bmp390`: SHT40 0x44,
TOKMAS BMP388/SPL06 0x77, VEML7700 0x10) and the earlier PiicoDev BME280
(0x77/0x76) / VEML6030 (0x10/0x48), on `I2C_NUM_1` with **IO17 = SCL and
IO18 = SDA** (`SENSOR_I2C_*` in `main/app_main.c`), so the cable order is
1 GND, 2 3.3V, 3 SCL, 4 SDA, the same as the 7" board's CN3 (SCL GPIO8, SDA
GPIO7). One sensor cable fits both boards. If no sensor answers, the probe logs
it and skips; on the test-channel TCP console `sensors` shows readings and
`gain`/`it` tune the light sensor. The touch controller stays on its own bus
(`I2C_NUM_0`, SDA 8, SCL 4).

The indoor values on screen come from that sensor when it has a fresh
reading (`main/bme280.c` samples the shared driver every 30 s by default,
`CONFIG_WEATHER_BME280_PERIOD_S`): the BME280 if one is fitted, otherwise the
SHT40 temperature and humidity with the BMP388 pressure. A missing sensor is
harmless: the panel boots and runs as before. While a reading is fresh, it
replaces the indoor values on the Now page's "Inside" card (labelled "sensor")
and the Pressure page's Inside and Humidity lines. If no fresh reading arrives
for 90 s, the station values come back. The sensor's pressure is not shown,
because it is station pressure, not sea-level pressure.

Sending the readings to the weather server is off by default
(`CONFIG_WEATHER_INDOOR_PUSH`). When enabled, each reading is POSTed as JSON
with sensor name, inTemp, inHumidity and pressure (degrees C, %RH and station
pressure in hPa) to `WEATHER_INDOOR_PUSH_URL` from `wifi_secret.h`, with an
`Authorization: Bearer` header if `WEATHER_INDOOR_PUSH_TOKEN` is set. The
receiver and the WeeWX service for this are in
[../../../server/indoor-push/](../../../server/indoor-push/README.md).
