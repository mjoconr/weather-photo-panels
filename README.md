# Pineview indoor console

A 480×272 weather console for the Guition JC4827W543 4.3″ panel. The seller lists it as JC4827W543C/R_I. C is capacitive touch and R is resistive. AliExpress listings for this family often ship either one, so the touch chip is unconfirmed until the board arrives. The module is an ESP32-S3 with 8 MB PSRAM and 4 MB flash. This repository currently runs that screen on a Mac, at the panel’s real pixel size, using the WeeWX station at [weather.example.com](http://weather.example.com/).

The station is WeeWX 5.5.2 with the Seasons skin, in Lyndoch, South Australia. Units on the site today are °C, km/h, and cm. The public pages include outside temperature, humidity, dew point, wind, wind chill, heat index, and rain. They do not include indoor temperature or barometric pressure. Those two lived in the old head unit, so the new panel has to measure them itself.

## Run it on the Mac

```bash
python3 serve.py
```

Then open http://127.0.0.1:8765/. The window is the 4.3″ panel scaled up, with a bezel. Arrow keys or a sideways drag move between pages. The buttons under the bezel are only for this Mac preview.

What you should see with the live station:

- **Now** — outside temperature from WeeWX, a large inside temperature, pressure, wind, and rain today.
- **Today** — high, low, today’s strongest gust, rain, and the humidity range.
- **Pressure** — the big barometer reading.

Inside temperature, inside humidity, and pressure are marked **simulated** until the panel has its own sensor, or until WeeWX starts publishing `inTemp` and `barometer`. Wind and Rain are always available from a tile. They join the automatic rotation only while the weather calls for them:

- Wind joins when the sustained wind is at least 30 km/h, or a gust (now or the day’s max) is at least 40 km/h. That is the bottom of a strong breeze.
- Rain joins when rain is falling, or the total since midnight is at least 0.01 cm.

The **Strong wind**, **Rain**, and **Hot afternoon** buttons overwrite those fields so the rotation can be checked in calm weather. **Live** returns to the station.

`python3 serve.py --check` parses a saved sample and prints one live reading.

## What a fixed console shows

The layout follows the current-conditions screen of a Davis Vantage Vue console, which is the usual replacement for a failed indoor head unit:

- Time, and outside and inside temperature together, because that is the glance from across the room.
- Humidity with each temperature, plus dew point. Heat index or wind chill appears when it differs from the air temperature by a degree or more.
- Barometer with a three-hour trend. Davis uses a rising or falling arrow for the same reason: the trend matters more than the absolute number.
- Wind speed and direction, and rain total since midnight with the current rate.
- A second page for today’s high, low, and strongest gust.

The WeatherLink Console does the same job on a larger touchscreen and lets you pick which of those readings stay on the home page. This panel is 480×272, so the home page keeps the glance values and the rest are one tap away, or one step of the rotation.

## How the console gets WeeWX data

Two files are already public and need no change:

| URL | What it is | Used now? |
| --- | --- | --- |
| http://weather.example.com/rss.xml | Seasons RSS. Regenerated every archive interval (the feed says 5 minutes). | Yes. The Mac app reads this until the JSON file exists. |
| http://weather.example.com/ | The HTML report. | No. It is for a browser, not a device. |

RSS is text inside HTML, and it omits indoor temperature, pressure, a numeric wind direction when the wind is calm, and the current gust. The panel should poll one JSON file instead.

### Add `display.json`

On the WeeWX machine, copy this repository’s `weewx/` directory to a new skin folder. On a package install that is usually:

```bash
sudo mkdir -p /etc/weewx/skins/display
sudo cp skin.conf display.json.tmpl /etc/weewx/skins/display/
```

A pip install uses `~/weewx-data/skins/display/` instead of `/etc/weewx/skins/display/`. Copy both files either way. `display.json.tmpl` is a Cheetah template. WeeWX fills it in. Do not put the `.tmpl` file in the web root.

Find the directory that is already published as the site:

```bash
grep -n "HTML_ROOT" /etc/weewx/weewx.conf
```

Add a report next to the existing Seasons report, with that same `HTML_ROOT`:

```ini
[StdReport]
    [[Seasons]]
        # leave this as it is
    [[DisplayJSON]]
        skin = display
        HTML_ROOT = /var/www/html/weewx
        enable = true
```

Use the real `HTML_ROOT` from the grep, not the example path. Restart WeeWX so it loads the new report, then generate the file once:

```bash
sudo systemctl restart weewx
sudo weectl report run DisplayJSON
```

The file should then be at:

http://weather.example.com/display.json

Open that URL. It should be JSON with `"schema": 1`, not an HTML error page. After the next archive interval, WeeWX rewrites it on its own. The Mac app prefers this file and falls back to `rss.xml` while it is missing.

The same URL is what the ESP32 will request. The file contains the same weather readings as the public site, and no credentials.

If report generation fails, the usual cause is a tag the database does not have. `/var/log/syslog` or `journalctl -u weewx` names the line. The template already emits `null` for missing observations, including `inTemp`, `inHumidity`, `barometer`, and `windGust`.

### Shape of `display.json`

```json
{
  "schema": 1,
  "station": {"location": "Lyndoch, South Australia, Australia", "latitude": -34.6, "longitude": 138.89, "altitude_m": 220},
  "time": {"epoch": 1764593100, "iso": "2026-12-01T20:45:00+1030"},
  "units": {"temp": "°C", "pressure": "mbar", "wind": "km/h", "rain": "cm", "rainRate": "cm/h"},
  "current": {
    "outTemp": 24.8, "inTemp": null, "outHumidity": 29, "inHumidity": null,
    "dewpoint": 5.7, "windchill": 24.8, "heatindex": 24.1,
    "barometer": null, "barometerTrend3h": null,
    "windSpeed": 0, "windDir": null, "windGust": null,
    "rainRate": 0.0, "rainToday": 0.0
  },
  "today": {
    "outTempMax": 35.3, "outTempMaxTime": "16:26",
    "outTempMin": 8.5, "outTempMinTime": "05:59",
    "windGustMax": 28, "windGustMaxDir": 179, "windGustMaxTime": "17:38",
    "rain": 0.0, "rainRateMax": 0.0,
    "outHumidityMax": 86, "outHumidityMin": 19
  },
  "sun": {"rise": "05:54", "set": "20:12"}
}
```

Numbers are in the station’s unit system, which is metric today (rain in centimetres, not millimetres). `barometerTrend3h` is the change over the skin’s trend window, 3 hours unless `[Trend] time_delta` was changed. A positive value is rising.

Nothing has to be installed from a third party. MQTT (`weewx-mqtt`) can push each LOOP packet every few seconds later, if the archive interval feels slow for wind. The JSON file is enough for a wall display.

## Indoor temperature and pressure

The JC4827W543 is a display, Wi-Fi radio, and touch controller. It does not include a thermometer or a barometer. A BME280 covers indoor temperature, humidity, and pressure, which is what the failed head unit was contributing. Which pins it can use depends on the touch chip. A capacitive board has a GT911. A resistive board has an XPT2046. The silkscreen, or the chip next to the display flex, says which one arrived. The console only needs a single press and a sideways drag, so either chip can run this layout. The sensor is wired after that chip is known, so it does not share a pin with the touch controller.

The reading people compare with the Bureau forecast is sea-level pressure. The sensor reports station pressure. At the station altitude of about 220 m that is roughly 26 hPa lower, so the firmware will reduce it to sea level before showing it. Until that sensor is fitted, this preview draws a stand-in and labels it simulated.

Outside readings stay with WeeWX. If `display.json` later includes `inTemp` or `barometer`, the preview uses those real values and drops the stand-in.

## When the panel arrives

The Mac page is the layout source for an LVGL build at 480×272. Pages, the rotation rule, and the JSON document stay as they are here. The firmware work is a separate step: the JC4827W543 pinout, the touch controller, the BME280, and a poll of `http://weather.example.com/display.json`.

Seller notes and the download link are in `Docs/model.txt` and `Docs/website`. The archive that came down from that link is named JC8048F543. That is a different module, 800×480, so its schematic and pin list do not apply to this panel. The pack to use is the one titled JC4827W543.
