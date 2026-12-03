#!/usr/bin/env python3
"""Serve the 480x272 console and a normalized copy of the WeeWX data.

The browser talks only to this process. Upstream is weather.example.com, which
does not send CORS headers. display.json is preferred once it is published.
Until then the public Seasons rss.xml feed is parsed into the same shape.
"""

from __future__ import annotations

import argparse
import json
import re
import threading
import time
import urllib.error
import urllib.request
import webbrowser
from datetime import datetime, timedelta, timezone
from email.utils import parsedate_to_datetime
from html import unescape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent
WEB = ROOT / "console"
UPSTREAM = "http://weather.example.com"
USER_AGENT = "pineview-console/0.1"
CACHE_SECONDS = 20
FORECAST_CACHE_SECONDS = 300

# Australian civil abbreviations that the RSS pubDate uses.
TZ_OFFSETS = {
    "ACDT": timedelta(hours=10, minutes=30),
    "ACST": timedelta(hours=9, minutes=30),
    "AEDT": timedelta(hours=11),
    "AEST": timedelta(hours=10),
}

_cache_lock = threading.Lock()
_cache: dict[str, tuple[float, dict]] = {}


def fetch(path: str, timeout: float = 12) -> tuple[int, str, str]:
    request = urllib.request.Request(
        UPSTREAM + path,
        headers={"User-Agent": USER_AGENT, "Accept": "application/json, application/rss+xml, */*"},
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            charset = response.headers.get_content_charset() or "utf-8"
            body = response.read().decode(charset, errors="replace")
            return response.status, response.headers.get("Content-Type", ""), body
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        return exc.code, exc.headers.get("Content-Type", ""), body
    except (urllib.error.URLError, TimeoutError) as exc:
        return 0, "", str(exc)


def _blank() -> dict:
    return {
        "schema": 1,
        "source": "none",
        "error": None,
        "station": {"location": None, "latitude": None, "longitude": None, "altitude_m": None},
        "time": {"epoch": None, "iso": None},
        "units": {"temp": "°C", "pressure": "hPa", "wind": "km/h", "rain": "cm", "rainRate": "cm/h"},
        "current": {},
        "today": {},
        "sun": {"rise": None, "set": None},
        "forecast": {"schema": 1, "source": "none", "days": []},
    }


def _parse_pubdate(text: str) -> datetime | None:
    match = re.search(r"([A-Za-z]{3},\s+\d{1,2}\s+[A-Za-z]{3}\s+\d{4}\s+\d{2}:\d{2}:\d{2})(?:\s+([A-Z]{2,5}))?", text)
    if not match:
        try:
            return parsedate_to_datetime(text)
        except (TypeError, ValueError):
            return None
    try:
        stamp = datetime.strptime(match.group(1), "%a, %d %b %Y %H:%M:%S")
    except ValueError:
        return None
    offset = TZ_OFFSETS.get(match.group(2) or "", timedelta(0))
    return stamp.replace(tzinfo=timezone(offset))


def _fields(description: str) -> dict[str, str]:
    found: dict[str, str] = {}
    for part in unescape(description).split(";"):
        if ":" not in part:
            continue
        key, value = part.split(":", 1)
        found[key.strip()] = value.strip()
    return found


def _measure(text: str) -> tuple[float | None, str | None, str | None]:
    """Return value, unit, and an optional 'at' clock time."""
    moment = None
    body = text.strip()
    if " at " in body:
        body, moment = body.split(" at ", 1)
        moment = moment.strip() or None
    match = re.match(r"(-?\d+(?:\.\d+)?)\s*(.*)$", body.strip())
    if not match:
        return None, None, moment
    unit = match.group(2).strip() or None
    return float(match.group(1)), unit, moment


def _wind(text: str) -> dict:
    match = re.match(
        r"(-?\d+(?:\.\d+)?)\s*([A-Za-z/]+)\s+from\s+(.+?)(?:\s+at\s+(.+))?$",
        text.strip(),
    )
    if not match:
        return {}
    raw_dir = match.group(3).strip()
    degrees = None
    if raw_dir.upper() not in {"N/A", "NA", "NONE", "--"}:
        number = re.match(r"(-?\d+(?:\.\d+)?)", raw_dir.replace("°", ""))
        if number:
            degrees = float(number.group(1))
    return {
        "speed": float(match.group(1)),
        "unit": match.group(2),
        "dir": degrees,
        "at": match.group(4).strip() if match.group(4) else None,
    }


def parse_rss(xml: str) -> dict:
    """Turn the Seasons rss.xml document into the display.json shape."""
    data = _blank()
    data["source"] = "rss"
    title = re.search(r"<title>\s*Weather Conditions\s*:\s*(.*?)\s*</title>", xml, re.S)
    if title:
        data["station"]["location"] = unescape(title.group(1)).strip()
    lat = re.search(r"<geo:lat>\s*([^<]+)\s*</geo:lat>", xml)
    lon = re.search(r"<geo:long>\s*([^<]+)\s*</geo:long>", xml)
    if lat and lon:
        data["station"]["latitude"] = float(lat.group(1))
        data["station"]["longitude"] = float(lon.group(1))

    current_fields: dict[str, str] = {}
    daily_fields: dict[str, str] = {}
    current_when: datetime | None = None
    for item in re.findall(r"<item>(.*?)</item>", xml, re.S):
        item_title = re.search(r"<title>(.*?)</title>", item, re.S)
        desc = re.search(r"<description>(.*?)</description>", item, re.S)
        if not item_title or not desc:
            continue
        name = unescape(item_title.group(1)).strip()
        if name.startswith("Weather Conditions"):
            current_fields = _fields(desc.group(1))
            published = re.search(r"<pubDate>(.*?)</pubDate>", item, re.S)
            if published:
                current_when = _parse_pubdate(unescape(published.group(1)))
        elif name.startswith("Daily summary"):
            daily_fields = _fields(desc.group(1))

    if current_when is not None:
        data["time"] = {"epoch": int(current_when.timestamp()), "iso": current_when.isoformat()}

    out_temp, temp_unit, _ = _measure(current_fields.get("Outside Temperature", ""))
    humidity, _, _ = _measure(current_fields.get("Humidity", ""))
    dew, _, _ = _measure(current_fields.get("Dew Point", ""))
    chill, _, _ = _measure(current_fields.get("Wind Chill", ""))
    heat, _, _ = _measure(current_fields.get("Heat Index", ""))
    rain, rain_unit, _ = _measure(current_fields.get("Rain", ""))
    rate, rate_unit, _ = _measure(current_fields.get("Rain Rate", ""))
    wind = _wind(current_fields.get("Wind", ""))

    data["current"] = {
        "outTemp": out_temp,
        "inTemp": None,
        "outHumidity": humidity,
        "inHumidity": None,
        "dewpoint": dew,
        "windchill": chill,
        "heatindex": heat,
        "barometer": None,
        "barometerTrend3h": None,
        "windSpeed": wind.get("speed"),
        "windDir": wind.get("dir"),
        "windGust": None,
        "rainRate": rate,
        "rainToday": rain,
    }
    if temp_unit:
        data["units"]["temp"] = temp_unit
    if wind.get("unit"):
        data["units"]["wind"] = wind["unit"]
    if rain_unit:
        data["units"]["rain"] = rain_unit
    if rate_unit:
        data["units"]["rainRate"] = rate_unit

    high, _, high_at = _measure(daily_fields.get("Max Outside Temperature", ""))
    low, _, low_at = _measure(daily_fields.get("Min Outside Temperature", ""))
    gust = _wind(daily_fields.get("Max Wind", ""))
    day_rain, _, _ = _measure(daily_fields.get("Rain", ""))
    day_rate, _, _ = _measure(daily_fields.get("Max Rain Rate", ""))
    hum_max, _, _ = _measure(daily_fields.get("Max Humidity", ""))
    hum_min, _, _ = _measure(daily_fields.get("Min Humidity", ""))
    data["today"] = {
        "outTempMax": high,
        "outTempMaxTime": high_at,
        "outTempMin": low,
        "outTempMinTime": low_at,
        "windGustMax": gust.get("speed"),
        "windGustMaxDir": gust.get("dir"),
        "windGustMaxTime": gust.get("at"),
        "rain": day_rain if day_rain is not None else rain,
        "rainRateMax": day_rate,
        "outHumidityMax": hum_max,
        "outHumidityMin": hum_min,
    }
    if not current_fields:
        data["error"] = "rss.xml did not contain a current-conditions item"
    return data


def _looks_like_display(payload: object) -> bool:
    return isinstance(payload, dict) and payload.get("schema") == 1 and isinstance(payload.get("current"), dict)


def _looks_like_forecast(payload: object) -> bool:
    return isinstance(payload, dict) and payload.get("schema") == 1 and isinstance(payload.get("days"), list)


def load_forecast(force: bool = False) -> dict:
    """Fetch the BOM forecast feed, cached for a few minutes."""
    now = time.monotonic()
    with _cache_lock:
        cached = _cache.get("forecast")
        if cached and not force and now - cached[0] < FORECAST_CACHE_SECONDS:
            return cached[1]

    status, content_type, body = fetch("/forecast.json")
    payload: dict
    if status == 200 and ("json" in content_type.lower() or body.lstrip().startswith("{")):
        try:
            parsed = json.loads(body)
        except json.JSONDecodeError:
            parsed = None
        if _looks_like_forecast(parsed):
            payload = parsed
            payload["source"] = payload.get("source") or "bom"
            payload["error"] = None
        else:
            payload = {
                "schema": 1,
                "source": "unavailable",
                "days": [],
                "error": "forecast.json was not a forecast document",
            }
    else:
        payload = {
            "schema": 1,
            "source": "unavailable",
            "days": [],
            "error": f"forecast.json did not load (HTTP {status})",
        }

    with _cache_lock:
        _cache["forecast"] = (now, payload)
    return payload


def load_conditions(force: bool = False) -> dict:
    now = time.monotonic()
    with _cache_lock:
        cached = _cache.get("conditions")
        if cached and not force and now - cached[0] < CACHE_SECONDS:
            return cached[1]

    data: dict | None = None
    status, content_type, body = fetch("/display.json")
    json_body = status == 200 and ("json" in content_type.lower() or body.lstrip().startswith("{"))
    if json_body:
        try:
            payload = json.loads(body)
        except json.JSONDecodeError:
            payload = None
        if _looks_like_display(payload):
            data = payload
            data["source"] = data.get("source") or "display.json"
            data["error"] = None

    if data is None:
        status, _, body = fetch("/rss.xml")
        if status == 200 and "<rss" in body[:400]:
            data = parse_rss(body)
        else:
            data = _blank()
            data["error"] = f"WeeWX did not return rss.xml (HTTP {status})"

    data["forecast"] = load_forecast(force=force)

    with _cache_lock:
        _cache["conditions"] = (now, data)
    return data


class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt: str, *args) -> None:
        print("[%s] %s" % (self.log_date_time_string(), fmt % args))

    def do_GET(self) -> None:  # noqa: N802
        path = self.path.split("?", 1)[0]
        if path == "/api/forecast":
            body = json.dumps(load_forecast()).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Cache-Control", "no-store")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if path == "/api/conditions":
            body = json.dumps(load_conditions()).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Cache-Control", "no-store")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if path in ("/", ""):
            path = "/index.html"
        rel = path.lstrip("/")
        file_path = (WEB / rel).resolve()
        if not str(file_path).startswith(str(WEB)) or not file_path.is_file():
            self.send_error(404)
            return
        kind = {
            ".html": "text/html; charset=utf-8",
            ".js": "text/javascript; charset=utf-8",
            ".css": "text/css; charset=utf-8",
            ".json": "application/json; charset=utf-8",
        }.get(file_path.suffix, "application/octet-stream")
        payload = file_path.read_bytes()
        self.send_response(200)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


def self_check() -> None:
    sample = """<?xml version="1.0"?>
    <rss version="2.0" xmlns:geo="http://www.w3.org/2003/01/geo/wgs84_pos#">
      <channel>
        <title>Weather Conditions : Lyndoch, South Australia, Australia</title>
        <item>
          <title>Weather Conditions at 12/01/2026 08:45:00 PM</title>
          <description>
            Outside Temperature: 24.8&#176;C;
            Wind: 0 km/h from N/A;
            Rain: 0.00 cm;
            Rain Rate: 0.00 cm/h;
            Wind Chill: 24.8&#176;C;
            Heat Index: 24.1&#176;C;
            Dew Point: 5.7&#176;C;
            Humidity: 29%;
          </description>
          <pubDate>Tue, 01 Dec 2026 20:45:00 ACDT</pubDate>
          <geo:lat>-34.601429</geo:lat>
          <geo:long>138.89096</geo:long>
        </item>
        <item>
          <title>Daily summary as of 12/01/2026 08:45:00 PM</title>
          <description>
            Min Outside Temperature: 8.5&#176;C at 05:59:54 AM;
            Max Outside Temperature: 35.3&#176;C at 04:26:51 PM;
            Max Wind: 28 km/h from 179&#176; at 05:38:19 PM;
            Rain: 0.00 cm;
            Max Rain Rate: 0.00 cm/h;
            Min Humidity: 19% at 04:19:07 PM;
            Max Humidity: 86% at 06:01:46 AM;
          </description>
        </item>
      </channel>
    </rss>"""
    parsed = parse_rss(sample)
    assert parsed["station"]["location"].startswith("Lyndoch"), parsed["station"]
    assert parsed["current"]["outTemp"] == 24.8
    assert parsed["current"]["outHumidity"] == 29
    assert parsed["current"]["windSpeed"] == 0
    assert parsed["current"]["windDir"] is None
    assert parsed["units"]["temp"] == "°C"
    assert parsed["units"]["rain"] == "cm"
    assert parsed["today"]["outTempMax"] == 35.3
    assert parsed["today"]["outTempMin"] == 8.5
    assert parsed["today"]["windGustMax"] == 28
    assert parsed["today"]["windGustMaxDir"] == 179
    assert parsed["time"]["epoch"]
    print("sample rss ok", parsed["time"]["iso"])

    live = load_conditions(force=True)
    print(json.dumps({k: live[k] for k in ("source", "error", "station", "time", "units")}, indent=2))
    print("current", json.dumps(live["current"]))
    print("today", json.dumps(live["today"]))
    forecast = live.get("forecast") or {}
    print(
        "forecast",
        json.dumps(
            {
                "source": forecast.get("source"),
                "location": (forecast.get("location") or {}).get("name"),
                "issued": forecast.get("issued"),
                "days": len(forecast.get("days") or []),
                "error": forecast.get("error"),
            }
        ),
    )
    if forecast.get("days"):
        print("forecast first", json.dumps(forecast["days"][0]))
    if live["current"].get("outTemp") is None:
        raise SystemExit(live.get("error") or "live feed had no temperature")


def main() -> None:
    parser = argparse.ArgumentParser(description="Run the Weather console on this Mac.")
    parser.add_argument("--port", type=int, default=8765)
    parser.add_argument("--no-open", action="store_true")
    parser.add_argument("--check", action="store_true", help="Parse the sample and the live feed, then exit.")
    args = parser.parse_args()
    if args.check:
        self_check()
        return
    try:
        server = ThreadingHTTPServer(("127.0.0.1", args.port), Handler)
    except OSError as exc:
        if exc.errno == 48:
            raise SystemExit(f"Port {args.port} is already in use. Try: python3 serve.py --port {args.port + 1}") from exc
        raise
    url = f"http://127.0.0.1:{args.port}/"
    print(f"Console at {url}")
    print("Readings come from http://weather.example.com/display.json when present, otherwise rss.xml.")
    print("Forecast comes from http://weather.example.com/forecast.json (BOM, Nuriootpa).")
    if not args.no_open:
        threading.Timer(0.4, lambda: webbrowser.open(url)).start()
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        print("\nStopped.")


if __name__ == "__main__":
    main()
