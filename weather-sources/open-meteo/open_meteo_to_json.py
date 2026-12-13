#!/usr/bin/env python3
"""Write display.json and forecast.json from Open-Meteo (no API key).

This is an example weather source for weather-photo-panels. It produces the
JSON documents described in weather-sources/README.md. Python 3 standard
library only.

    python3 open_meteo_to_json.py --lat -34.6 --lon 138.9 --name Lyndoch --out /var/www/html

Run it from cron or a systemd timer every 10-15 minutes and serve --out with
any web server. Open-Meteo is a model/forecast service, not a measurement of
your garden. Its free tier is for non-commercial use; see https://open-meteo.com/.
Fields it cannot supply (indoor values, wind chill, heat index, barometer
trend, rain rate) are written as null.
"""

import argparse
import json
import os
import tempfile
import urllib.parse
import urllib.request
from datetime import datetime, timedelta, timezone

API = "https://api.open-meteo.com/v1/forecast"

# WMO weather interpretation codes -> short text (the panel shows <= 39 chars).
WMO = {
    0: "Clear", 1: "Mainly clear", 2: "Partly cloudy", 3: "Overcast",
    45: "Fog", 48: "Rime fog",
    51: "Light drizzle", 53: "Drizzle", 55: "Heavy drizzle",
    56: "Freezing drizzle", 57: "Freezing drizzle",
    61: "Light rain", 63: "Rain", 65: "Heavy rain",
    66: "Freezing rain", 67: "Freezing rain",
    71: "Light snow", 73: "Snow", 75: "Heavy snow", 77: "Snow grains",
    80: "Light showers", 81: "Showers", 82: "Heavy showers",
    85: "Snow showers", 86: "Heavy snow showers",
    95: "Thunderstorm", 96: "Thunderstorm, hail", 99: "Thunderstorm, hail",
}


def fetch(lat, lon, days):
    query = urllib.parse.urlencode({
        "latitude": lat,
        "longitude": lon,
        "timezone": "auto",
        "forecast_days": days,
        "wind_speed_unit": "kmh",
        "temperature_unit": "celsius",
        "precipitation_unit": "mm",
        "current": ",".join([
            "temperature_2m", "relative_humidity_2m", "dew_point_2m",
            "pressure_msl", "wind_speed_10m", "wind_direction_10m",
            "wind_gusts_10m",
        ]),
        "daily": ",".join([
            "weather_code", "temperature_2m_max", "temperature_2m_min",
            "precipitation_probability_max", "precipitation_sum",
            "wind_gusts_10m_max", "sunrise", "sunset",
        ]),
    })
    request = urllib.request.Request(API + "?" + query, headers={"User-Agent": "weather-photo-panels/0.1"})
    with urllib.request.urlopen(request, timeout=20) as response:
        return json.load(response)


def rnd(value, digits):
    return None if value is None else round(value, digits)


def hhmm(iso):
    return iso[11:16] if iso else None


def build(raw, name):
    cur, units, daily = raw["current"], raw["current_units"], raw["daily"]
    tz = timezone(timedelta(seconds=raw["utc_offset_seconds"]))
    now = datetime.fromisoformat(cur["time"]).replace(tzinfo=tz)
    display = {
        "schema": 1,
        "station": {
            "location": name,
            "latitude": raw["latitude"],
            "longitude": raw["longitude"],
            "altitude_m": raw.get("elevation"),
        },
        "time": {"epoch": int(now.timestamp()), "iso": now.strftime("%Y-%m-%dT%H:%M:%S%z")},
        "units": {
            "temp": units["temperature_2m"].replace(" ", ""),
            "pressure": units["pressure_msl"],
            "wind": units["wind_speed_10m"],
            "rain": "mm",
            "rainRate": "mm/h",
        },
        "current": {
            "outTemp": rnd(cur["temperature_2m"], 1),
            "inTemp": None,
            "outHumidity": rnd(cur["relative_humidity_2m"], 0),
            "inHumidity": None,
            "dewpoint": rnd(cur["dew_point_2m"], 1),
            "windchill": None,
            "heatindex": None,
            "barometer": rnd(cur["pressure_msl"], 1),
            "barometerTrend3h": None,
            "windSpeed": rnd(cur["wind_speed_10m"], 1),
            "windDir": rnd(cur["wind_direction_10m"], 0),
            "windGust": rnd(cur["wind_gusts_10m"], 1),
            "rainRate": None,
            "rainToday": rnd(daily["precipitation_sum"][0], 2),
        },
        "today": {
            "outTempMax": rnd(daily["temperature_2m_max"][0], 1),
            "outTempMaxTime": None,
            "outTempMin": rnd(daily["temperature_2m_min"][0], 1),
            "outTempMinTime": None,
            "windGustMax": rnd(daily["wind_gusts_10m_max"][0], 1),
            "windGustMaxDir": None,
            "windGustMaxTime": None,
            "rain": rnd(daily["precipitation_sum"][0], 2),
            "rainRateMax": None,
            "outHumidityMax": None,
            "outHumidityMin": None,
        },
        "sun": {"rise": hhmm(daily["sunrise"][0]), "set": hhmm(daily["sunset"][0])},
    }
    forecast = {
        "schema": 1,
        "source": "open-meteo",
        "location": {"name": name},
        "generated": now.isoformat(),
        "units": {"temp": "\u00b0C", "rain": "mm"},
        "days": [
            {
                "date": daily["time"][i],
                "min": rnd(daily["temperature_2m_min"][i], 0),
                "max": rnd(daily["temperature_2m_max"][i], 0),
                "precis": WMO.get(daily["weather_code"][i], "--"),
                "rainChance": daily["precipitation_probability_max"][i],
                "rainRange": None,
            }
            for i in range(len(daily["time"]))
        ],
    }
    return display, forecast


def write_atomic(path, document):
    directory = os.path.dirname(os.path.abspath(path))
    fd, tmp = tempfile.mkstemp(dir=directory, prefix=".tmp-", suffix=".json")
    with os.fdopen(fd, "w", encoding="utf-8") as handle:
        json.dump(document, handle, ensure_ascii=False, indent=2)
        handle.write("\n")
    os.chmod(tmp, 0o644)
    os.replace(tmp, path)


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--lat", type=float, required=True)
    parser.add_argument("--lon", type=float, required=True)
    parser.add_argument("--name", required=True, help="place name shown on the panel (max 23 characters)")
    parser.add_argument("--out", required=True, help="directory served over HTTP")
    parser.add_argument("--days", type=int, default=5, help="forecast days (the firmware shows 5)")
    args = parser.parse_args()
    display, forecast = build(fetch(args.lat, args.lon, args.days), args.name)
    write_atomic(os.path.join(args.out, "display.json"), display)
    write_atomic(os.path.join(args.out, "forecast.json"), forecast)
    print("wrote display.json and forecast.json to", args.out)


if __name__ == "__main__":
    main()
