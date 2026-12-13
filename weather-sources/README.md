# Weather sources

The weather panels do not talk to a weather station directly. They poll one or
two small JSON files over plain HTTP, so **anything that can publish those files
can drive a panel**: WeeWX, a script that calls Open-Meteo or OpenWeatherMap, a
Home Assistant export, a cron job on a Raspberry Pi.

This page is the contract. It was written from the firmware parser
(`firmware/main/station.c` and `firmware/main/ui.c`), not from memory, so if the two ever
disagree the firmware wins. Please fix this page.

| Document | Default URL in the firmware | Polled | Needed? |
|---|---|---|---|
| `display.json` (current + today) | `http://weather.example.com/display.json` | every 60 s | yes, for the 4.3″ panel to show anything |
| `forecast.json` (daily forecast) | `http://weather.example.com/forecast.json` | every 30 min | no. Without it the Forecast page says "No forecast available." |
| `rss.xml` (WeeWX Seasons RSS) | `http://weather.example.com/rss.xml` | only if `display.json` fails | no. A legacy fallback that only understands the WeeWX Seasons feed |

**The default URLs are `weather.example.com` placeholders. Set your own before you flash.**
Add any of these to `firmware/main/wifi_secret.h` (copy it from
`wifi_secret.example.h`; the file is gitignored):

```c
#define WEATHER_DISPLAY_URL  "http://weather.example.lan/display.json"
#define WEATHER_FORECAST_URL "http://weather.example.lan/forecast.json"
#define WEATHER_RSS_URL      "http://weather.example.lan/rss.xml"
```

Transport rules, from `http_get()` in the firmware:

- A plain `GET` that returns **HTTP 200**, within 8 seconds. Anything else is ignored.
- The body must start with `{` and is read into a **16 KB buffer** (16,383 bytes of
  JSON at most). Keep the files small. Unknown fields are ignored.
- Only `http://` URLs have been exercised. HTTPS has not been configured in this repo.
- The panel keeps the last good reading if a poll fails, and shows the age
  ("5m ago", red after 20 minutes) from `time.epoch`.
- `Content-Type` is not checked, and there is no authentication. Do not put
  secrets in these files, and do not expose a private station to the internet.
  Serve them on your LAN.

## `display.json` (schema 1)

Required: `schema` is the number `1`, `current` is an object, and
`current.outTemp` is a number. If any of those fail, the whole document is
rejected and the panel falls back to `rss.xml`.

Every other number may be `null` or absent. Strings may be absent.
Numbers must be real JSON numbers (not quoted).

### Top level

| Key | Type | What the firmware does with it |
|---|---|---|
| `schema` | number | must equal `1` |
| `station.location` | string | the place label is the text before the first comma, cut to 23 characters. If it is missing the label shows a built-in default. `station.latitude`, `longitude` and `altitude_m` are **not read** (WeeWX emits them; harmless) |
| `time.epoch` | number | Unix seconds (UTC). Used for the "N m ago" indicator |
| `time.iso` | string | the clock shown on screen is the 5 characters after the `T` (`"2026-12-13T20:45:00+1030"` shows `20:45`). Give it in the station's **local** time |
| `units.temp` | string, max 7 chars | label only. A label containing `F` makes the panel treat values as °F for colouring. Values are never converted |
| `units.pressure` | string, max 7 | label only (`hPa`, `mbar`). Send **sea-level** pressure |
| `units.wind` | string, max 11 | label. Recognised for the wind-page logic: `km/h` (default), `mph`, `m/s`, `kt`, `knots` |
| `units.rain` | string, max 7 | label. Recognised: `cm` (default), `mm`, `in` |
| `units.rainRate` | string, max 7 | label. Recognised: `cm/h` (default), `mm/h`, `mm/hr`, `in/h`, `in/hr` |
| `current` | object | see below |
| `today` | object | see below |
| `sun.rise`, `sun.set` | string, max 7 | "HH:MM" |

### `current` (numbers)

| Key | Meaning |
|---|---|
| `outTemp` | **required.** Outside temperature |
| `inTemp` | Inside temperature |
| `outHumidity`, `inHumidity` | Relative humidity, % |
| `dewpoint`, `windchill`, `heatindex` | Same unit as `units.temp` |
| `barometer` | Sea-level pressure in `units.pressure` |
| `barometerTrend3h` | Change in pressure over about 3 hours (positive is rising). Used for the pressure arrow |
| `windSpeed`, `windGust` | In `units.wind` |
| `windDir` | Degrees, 0-360 (the direction the wind comes **from**) |
| `rainRate` | In `units.rainRate` |
| `rainToday` | Rain since local midnight, in `units.rain` |

### `today`

Numbers: `outTempMax`, `outTempMin`, `windGustMax`, `windGustMaxDir`, `rain`,
`rainRateMax`, `outHumidityMax`, `outHumidityMin`.
Strings (max 19 chars, "HH:MM"): `outTempMaxTime`, `outTempMinTime`, `windGustMaxTime`.

### What happens when a field is missing

- A missing number shows as `--` on the page that uses it.
- **If `inTemp`, `inHumidity` or `barometer` is missing, the firmware
  substitutes fixed placeholder values** (22.4, 46 % and 1016.4 hPa) and labels
  them "simulated". That is fine for testing. If you have no indoor sensor
  and want honest output, you currently need to change `simulate_room()` in
  `firmware/main/station.c`.
- The Wind page joins the automatic rotation at 30 km/h sustained, or gusts of
  40 km/h (now or the day's maximum). The Rain page joins when rain is falling
  or at least 0.01 cm has fallen today. The thresholds are converted from your units using
  the label recognition above, so use a recognised label or the numbers are treated as km/h and cm.

### Minimal valid file

```json
{
  "schema": 1,
  "station": {"location": "Your Town, Country"},
  "time": {"epoch": 1797156900, "iso": "2026-12-13T20:45:00+1030"},
  "units": {"temp": "°C", "pressure": "hPa", "wind": "km/h", "rain": "mm", "rainRate": "mm/h"},
  "current": {"outTemp": 24.3, "outHumidity": 57, "barometer": 1011.1, "windSpeed": 9.1, "windDir": 173, "windGust": 20.2},
  "today": {"outTempMax": 34.7, "outTempMin": 20.6, "rain": 0.5}
}
```

## `forecast.json` (schema 1)

Required: `schema` is the number `1` and `days` is an array. Otherwise the
document is ignored (the previous forecast stays on screen).

| Key | Type | Notes |
|---|---|---|
| `schema` | number | must equal `1` |
| `location.name` | string, max 23 chars | heading of the Forecast page (shows "BOM" if absent) |
| `days` | array | **first 5 entries** are used, in order. The first entry is labelled "Today" regardless of its date |
| `days[].date` | string `YYYY-MM-DD` | used to work out the weekday name for entries after the first |
| `days[].precis` | string, max 39 chars | the one-line summary, e.g. "Mostly sunny." |
| `days[].min`, `days[].max` | number or `null` | **degrees Celsius** (no unit conversion in the firmware). `null` shows `--`. For today, a missing value falls back to today's min/max from `display.json` |
| `days[].rainChance` | number 0-100 or `null` | shown as a percentage. 30 or more is highlighted as wet |
| `days[].rainRange` | string, max 19 chars, or `null` | appended after the chance, e.g. "1 to 5 mm" |

Extra keys such as `source`, `issued`, `icon`, `attribution` or `units` are
ignored. If your source requires attribution (the Australian Bureau of
Meteorology does), include it in the file for completeness; the panel does not
currently display it.

A forecast hand-off spec written for the Bureau of Meteorology (BOM) feed is in
[`docs/BOM-FORECAST-HANDOFF.md`](../docs/BOM-FORECAST-HANDOFF.md). Its example
file is a superset of the fields above.

## Ready-made sources

### WeeWX (reference setup)

[`weewx/`](weewx/README.md) holds a WeeWX skin that writes `display.json`
from your station, with install steps. It is what the panel was developed against.
WeeWX has no forecast, so `forecast.json` needs a separate producer (the BOM one
above, or the Open-Meteo script below).

### Open-Meteo (no station and no API key)

[`open-meteo/open_meteo_to_json.py`](open-meteo/open_meteo_to_json.py) writes
**both** files from [Open-Meteo](https://open-meteo.com/). Python 3, standard library only.

```sh
python3 weather-sources/open-meteo/open_meteo_to_json.py \
    --lat -34.6 --lon 138.9 --name "Your Town" --out /var/www/html
```

Run it every 10-15 minutes from cron or a systemd timer and serve the output
directory with any web server (`python3 -m http.server 8000` is enough to try
it). It was run against the live API when this page was written and produced
valid files. Open-Meteo returns model data for your coordinates, not readings
from your own garden, and it cannot supply indoor values, wind chill, heat
index, pressure trend or rain rate. Those are written as `null`, which means
the panel will show its "simulated" indoor placeholders (see above).

### Home Assistant, OpenWeatherMap, anything else

The recipe is always the same, and none of these converters are in this repo yet:

1. Read your source from a small script on a machine that is always on (the
   [Home Assistant REST API](https://developers.home-assistant.io/docs/api/rest/)
   with a long-lived token, the OpenWeatherMap API with your key, an MQTT
   subscription, a serial gateway, whatever you have).
2. Map the values onto the keys above, with the right unit labels.
3. Write `display.json` (and optionally `forecast.json`) **atomically**
   (write a temp file, then rename), so the panel never reads half a file.
4. Serve the folder over HTTP on your LAN and set `WEATHER_DISPLAY_URL` /
   `WEATHER_FORECAST_URL` as shown above.

API keys and tokens stay on the server that runs the script. They never go in
the firmware or the JSON files. You can check any file with:

```sh
curl -fsS http://your-host/display.json | python3 -m json.tool
```

Contributions of converters (Home Assistant, OpenWeatherMap, Ecowitt, Davis,
MQTT) are welcome. Put each in its own folder here.

## Running without a weather source

- **4.3″ weather console (`jc4827w543`):** this firmware *is* a weather
  display. With no reachable `display.json` and no `rss.xml` it shows its status
  line ("Station unavailable") instead of readings. There is no photo mode in
  this firmware, and no way to switch weather off. The quickest no-station
  setup is the Open-Meteo script above.
- **Photo frame ( `jc8012p4a1`, 10.1″):** its firmware is not written yet (see
  [`firmware/boards/jc8012p4a1/`](../firmware/boards/jc8012p4a1/README.md)). It is planned to
  fetch photos from the [`galah`](../server/galah/README.md) server. `galah` has
  **no weather code at all**. It runs happily on its own, so a photo-frame-only
  setup needs no weather source. The weather strip on the frame is planned to
  be optional.
- **The Mac preview** (`preview/serve.py`) reads the same two files. Point it
  at your own host with `WEATHER_UPSTREAM=http://your-host python3 preview/serve.py`.
