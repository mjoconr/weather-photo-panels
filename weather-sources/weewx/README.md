# WeeWX as a weather source

[WeeWX](https://weewx.com/) is the reference source this project was built
against. The skin in this folder writes the `display.json` document described in
[../README.md](../README.md) from your station's data. It needs nothing from a
third party.

Files:

- `skin.conf` is a minimal skin whose only job is to render one template.
- `display.json.tmpl` is a Cheetah template that WeeWX fills in each archive
  interval. It emits `null` for missing observations (`inTemp`, `inHumidity`,
  `barometer`, `windGust`, and so on) and uses the station's own unit system.

## Install

Copy both files to a new skin folder on the WeeWX machine. On a package install:

```sh
sudo mkdir -p /etc/weewx/skins/display
sudo cp skin.conf display.json.tmpl /etc/weewx/skins/display/
```

A pip install uses `~/weewx-data/skins/display/` instead. Do not put the
`.tmpl` file in the web root.

Find the directory that is already published as your site:

```sh
grep -n "HTML_ROOT" /etc/weewx/weewx.conf
```

Add a report next to the existing Seasons report, using that same `HTML_ROOT`
(not the example path):

```ini
[StdReport]
    [[Seasons]]
        # leave this as it is
    [[DisplayJSON]]
        skin = display
        HTML_ROOT = /var/www/html/weewx
        enable = true
```

Restart WeeWX so it loads the report, then generate the file once:

```sh
sudo systemctl restart weewx
sudo weectl report run DisplayJSON
```

Open `http://your-station/display.json`. It should be JSON with
`"schema": 1`, not an HTML error page. WeeWX rewrites it every archive interval.

If report generation fails, the usual cause is a tag your database does not
have. `journalctl -u weewx` (or `/var/log/syslog`) names the line.

## Things to know

- **Units follow your WeeWX unit system.** The template writes the unit labels
  (`units.temp` and so on) from WeeWX, and the firmware recognises `km/h`, `mph`,
  `m/s`, `kt`, `cm`, `mm`, `in` and the matching rates. The author's station uses
  metric with rain in **centimetres**.
- **Indoor temperature and pressure.** A stock station may not publish
  `inTemp`, `inHumidity` or `barometer`. Until it does, the panel shows labelled
  placeholders. See [../README.md](../README.md) for what that means.
- **Forecasts are separate.** WeeWX has no forecast. Publish `forecast.json`
  from another script. See [../README.md](../README.md) and
  [../../docs/BOM-FORECAST-HANDOFF.md](../../docs/BOM-FORECAST-HANDOFF.md).
- **RSS fallback.** If `display.json` is unavailable the 4.3″ firmware tries the
  Seasons `rss.xml` feed (`WEATHER_RSS_URL`). It lacks indoor values, pressure and
  the current gust, so prefer `display.json`.
- `barometerTrend3h` is the change over the skin's trend window (3 hours unless
  `[Trend] time_delta` was changed). Positive is rising.
- Nothing needs MQTT. `weewx-mqtt` could push each LOOP packet later if the
  archive interval feels slow for wind, but the panel only polls files.

Example output (from the author's station, rain in cm):

```json
{
  "schema": 1,
  "station": {"location": "Lyndoch, South Australia, Australia", "latitude": -34.6, "longitude": 138.89, "altitude_m": 220},
  "time": {"epoch": 1764593100, "iso": "2026-12-01T20:45:00+1030"},
  "units": {"temp": "°C", "pressure": "mbar", "wind": "km/h", "rain": "cm", "rainRate": "cm/h"},
  "current": {"outTemp": 24.8, "inTemp": null, "outHumidity": 29, "inHumidity": null, "dewpoint": 5.7,
              "windchill": 24.8, "heatindex": 24.1, "barometer": null, "barometerTrend3h": null,
              "windSpeed": 0, "windDir": null, "windGust": null, "rainRate": 0.0, "rainToday": 0.0},
  "today": {"outTempMax": 35.3, "outTempMaxTime": "16:26", "outTempMin": 8.5, "outTempMinTime": "05:59",
            "windGustMax": 28, "windGustMaxDir": 179, "windGustMaxTime": "17:38",
            "rain": 0.0, "rainRateMax": 0.0, "outHumidityMax": 86, "outHumidityMin": 19},
  "sun": {"rise": "05:54", "set": "20:12"}
}
```
