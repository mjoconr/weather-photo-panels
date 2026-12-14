# weather-photo-panels

Open-source firmware and a photo server for **Guition ESP32 IPS touch panels**:
a weather console for the 4.3″ **JC4827W543** (ESP32-S3), with the 7″
**JC1060P470C** and 10.1″ **JC8012P4A1C** (ESP32-P4 + C6) planned as a larger
weather console and a family photo frame. Built with ESP-IDF and LVGL 9.

Keywords people search for: Guition JC4827W543, JC1060P470C, JC8012P4A1C,
ESP32-S3 4.3 inch 480x272 NV3041A GT911, ESP32-P4 MIPI-DSI, ESP-IDF LVGL weather
station display, WeeWX display, ESP32 photo frame.

## What is in the box

| Part | What it is | Status |
|---|---|---|
| [firmware/](firmware/README.md) | ESP-IDF + LVGL 9 firmware, one config folder per board | 4.3″ **JC4827W543** runs a live weather console. 7″ and 10.1″ are designed ([7″](docs/DESIGN-7IN-JC1060P470.md), [10.1″](docs/DESIGN-10IN-JC8012P4A1.md)), firmware not yet written |
| [weather-sources/](weather-sources/README.md) | The JSON the panels read (`display.json`, `forecast.json`), plus WeeWX and Open-Meteo sources | working |
| [server/galah/](server/galah/README.md) | A small Go server that collects family photos from WhatsApp groups or manual upload and serves them to a frame | builds and passes its tests. Not yet used by any panel firmware |
| [preview/](preview/README.md) | Browser previews of all three panels (4.3″ console, 7″ console, 10.1″ photo frame) against live data, on your computer | working |
| [hardware/](hardware/README.md) | 3D case files for the 4.3″ panel, supplier mechanical drawings, sensor datasheets | 4.3″ case only |
| [docs/](docs/README.md) | Project notes: design decisions, display bring-up, board findings | notes, not a manual |

## Supported boards

| Guition model | Folder | Chip | Display | Planned role |
|---|---|---|---|---|
| JC4827W543 (C/R_I) | [`firmware/boards/jc4827w543`](firmware/boards/jc4827w543/README.md) | ESP32-S3, 4 MB flash, 8 MB PSRAM | 4.3″ IPS 480×272 | weather console (**works**) |
| JC1060P470C | [`firmware/boards/jc1060p470`](firmware/boards/jc1060p470/README.md) | ESP32-P4 + C6 | 7″ IPS 1024×600 | weather console, landscape |
| JC8012P4A1C | [`firmware/boards/jc8012p4a1`](firmware/boards/jc8012p4a1/README.md) | ESP32-P4 + C6 | 10.1″ IPS 800×1280 | photo frame + weather strip, portrait |

The 4.3″ firmware drives the GT911 capacitive touch controller only. If your
JC4827W543 is the resistive (R) variant it will not respond to touch yet.

## What the 4.3″ console shows

Pages (swipe sideways): **Now**, **Today**, **Forecast**, **Pressure**, plus **Wind**
and **Rain**, which join the rotation only while the weather calls for them.
Outside and inside temperature, humidity, dew point, wind chill or heat index,
pressure with a 3-hour trend, wind, rain, today's high and low, and a 5-day forecast.

## Quick start (4.3″ JC4827W543, on a Mac)

1. Install ESP-IDF 5.5.4 and Python 3.12. See [firmware/README.md](firmware/README.md).
2. Give the panel a weather source, which is the part everyone has to do themselves:
   - **No station?** Run the [Open-Meteo script](weather-sources/open-meteo/open_meteo_to_json.py)
     on any always-on machine and serve its output folder over HTTP.
   - **WeeWX?** Install the [skin](weather-sources/weewx/README.md).
   - **Something else?** Publish the [JSON contract](weather-sources/README.md).
3. Configure and build:

   ```sh
   cp firmware/main/wifi_secret.example.h firmware/main/wifi_secret.h
   # edit it: WEATHER_DISPLAY_URL / WEATHER_FORECAST_URL (Wi-Fi name/password optional)
   ./firmware/scripts/build.sh jc4827w543
   ./firmware/scripts/flash.sh --board jc4827w543 --port /dev/cu.usbmodemXXXX
   ```

The default weather URLs in the firmware are `weather.example.com` placeholders
(see [weather-sources/README.md](weather-sources/README.md)). **Set your own** in `wifi_secret.h`,
or the panel will have no weather to show.

**First-time Wi-Fi from your phone.** You don't have to put Wi-Fi in `wifi_secret.h`.
A panel with no saved Wi-Fi shows **Wi-Fi setup** with a hotspot name
(`WeatherPanel-XXXX`), a password and a QR code. Scan the code with your phone camera,
and a setup page opens where you pick your network and type its password. To change
networks later, hold the screen for 5 seconds. Details are in
[firmware/README.md](firmware/README.md#wi-fi-setup-from-a-phone).

To see the layout without hardware:

```sh
python3 preview/serve.py        # http://127.0.0.1:8765/  (/43in/, /7in, /10in)
WEATHER_UPSTREAM=http://your-host python3 preview/serve.py
GALAH_URL=https://photos.example.com GALAH_TOKEN=... python3 preview/serve.py   # your photos on /10in
```

## Repository layout

```text
firmware/                ESP-IDF project (main/, components/, scripts/, tools/)
  boards/<board>/        per-board sdkconfig.defaults + partitions.csv + README
weather-sources/         JSON contract, WeeWX skin, Open-Meteo example
server/galah/            Go photo-frame server (WhatsApp ingest, 800x1280 JPEG API)
preview/                 browser previews: serve.py + console/ (4.3in), panel7/ (7in), panel10/ (10.1in)
hardware/                cases/, mechanical/ (supplier files), sensors/
docs/                    design notes and supplier material
```

## Photo frame server

[`galah`](server/galah/README.md) listens read-only to the WhatsApp groups you
choose (as a linked device), saves the photos, renders each as an 800×1280
baseline JPEG, and serves them from a small token-protected JSON API. It was
written for the 10.1″ JC8012P4A1C, whose firmware does not exist yet. It has no weather
code and runs on its own.

## Status and caveats

- Only the 4.3″ firmware exists, and only on macOS build hosts so far. The
  scripts are bash and expect ESP-IDF under `~/esp`.
- The timezone is hard-coded to South Australia in the firmware. This is a known
  rough edge.
- Indoor temperature, indoor humidity and pressure are replaced with labelled
  placeholders when the weather source does not provide them. No indoor sensor
  is wired or supported yet (see [hardware/sensors/](hardware/sensors/README.md)).
- The supplier's own documentation is the authority for pinouts. Panel and touch
  notes are in [docs/DISPLAY-BRINGUP-NOTES.md](docs/DISPLAY-BRINGUP-NOTES.md).

## Licence

[MIT](LICENSE). `firmware/components/esp_lcd_nv3041a` is adapted from MIT-licensed
code (see its README); keep that attribution.
