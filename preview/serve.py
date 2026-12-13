#!/usr/bin/env python3
"""Browser previews of every panel in this repo, fed by real data.

    python3 preview/serve.py            # opens http://127.0.0.1:8765/
    python3 preview/serve.py --check    # parse samples + live feeds, then exit

Routes:
    /         launcher
    /43in/    4.3" JC4827W543 console (480x272)       preview/console/
    /7in      7" JC1060P470 weather console (1024x600) preview/panel7/
    /10in     10.1" JC8012P4A1 photo frame (800x1280)  preview/panel10/
    /api/weather      display.json + forecast.json, normalised (alias: /api/conditions)
    /api/forecast     forecast.json only
    /api/photos       galah photos.json (or the bundled samples)
    /api/photo/<id>.jpg   one 800x1280 photo (proxied from galah, or a sample)

The browser talks only to this process, so nothing upstream needs CORS and the
galah token never reaches the browser.

Environment:
    WEATHER_UPSTREAM  base URL serving display.json, forecast.json and optionally
                      rss.xml (default: http://weather.example.com, a placeholder; set your own).
                      display.json is preferred; the WeeWX Seasons rss.xml is a fallback.
    GALAH_URL         base URL of a galah server, e.g. https://galah.example.com
                      (optional; without it /10in shows the bundled samples)
    GALAH_TOKEN       galah API bearer token (only used server-side)

Standard library only. Python 3.9+.
"""

from __future__ import annotations

import argparse
import errno
import http.client
import json
import os
import re
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import webbrowser
from collections import OrderedDict
from datetime import datetime, timedelta, timezone
from email.utils import parsedate_to_datetime
from html import escape, unescape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parent
PANELS = {
    "43in": ROOT / "console",
    "7in": ROOT / "panel7",
    "10in": ROOT / "panel10",
}
SAMPLES = ROOT / "panel10" / "samples"
# Base URL that serves display.json, forecast.json and (optionally) rss.xml.
# Override with WEATHER_UPSTREAM=http://host to preview your own weather source.
UPSTREAM = os.environ.get("WEATHER_UPSTREAM", "http://weather.example.com").rstrip("/")
GALAH_URL = os.environ.get("GALAH_URL", "").strip().rstrip("/")
GALAH_TOKEN = os.environ.get("GALAH_TOKEN", "").strip()
USER_AGENT = "weather-photo-panels-preview/0.2"
CACHE_SECONDS = 20
FORECAST_CACHE_SECONDS = 300
PHOTOS_CACHE_SECONDS = 120
PHOTO_CACHE_MAX = 48  # rendered JPEGs kept in memory (each ~150-300 KB)
SAMPLE_FRAME = {
    "width": 800,
    "height": 1280,
    "slide_seconds": 30,
    "night_start": "21:00",
    "night_end": "06:00",
    "timezone": "",
}

CONTENT_TYPES = {
    ".html": "text/html; charset=utf-8",
    ".js": "text/javascript; charset=utf-8",
    ".css": "text/css; charset=utf-8",
    ".json": "application/json; charset=utf-8",
    ".png": "image/png",
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
    ".svg": "image/svg+xml",
    ".webp": "image/webp",
}

# Australian civil abbreviations that the RSS pubDate uses.
TZ_OFFSETS = {
    "ACDT": timedelta(hours=10, minutes=30),
    "ACST": timedelta(hours=9, minutes=30),
    "AEDT": timedelta(hours=11),
    "AEST": timedelta(hours=10),
}

_cache_lock = threading.Lock()
_cache: dict[str, tuple[float, dict]] = {}
_photo_lock = threading.Lock()
_photo_cache: "OrderedDict[str, bytes]" = OrderedDict()
_galah_etag: dict[str, object] = {"etag": None, "body": None}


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
    except (urllib.error.URLError, http.client.HTTPException, OSError) as exc:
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
    """Fetch forecast.json (any producer), cached for a few minutes."""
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


# ---- galah photos -------------------------------------------------------------

_ID_RE = re.compile(r"^[A-Za-z0-9_-]{1,64}$")


def galah_get(path: str, etag: str | None = None, timeout: float = 15) -> tuple[int, dict, bytes]:
    headers = {"User-Agent": USER_AGENT, "Authorization": f"Bearer {GALAH_TOKEN}"}
    if etag:
        headers["If-None-Match"] = etag
    request = urllib.request.Request(GALAH_URL + path, headers=headers)
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            return response.status, dict(response.headers.items()), response.read()
    except urllib.error.HTTPError as exc:
        return exc.code, dict(exc.headers.items()) if exc.headers else {}, exc.read()
    except (urllib.error.URLError, http.client.HTTPException, OSError) as exc:
        return 0, {}, str(exc).encode("utf-8", "replace")


def load_samples() -> dict:
    """The bundled sample photos, in the same shape as galah's photos.json."""
    manifest = SAMPLES / "samples.json"
    photos = []
    try:
        entries = json.loads(manifest.read_text("utf-8")).get("photos", [])
    except (OSError, ValueError):
        entries = []
    for entry in entries:
        pid = str(entry.get("id", ""))
        if _ID_RE.match(pid) and (SAMPLES / entry.get("file", "")).is_file():
            photos.append(
                {
                    "id": pid,
                    "url": f"/api/photo/{pid}.jpg",
                    "sender": "",
                    "caption": entry.get("caption", ""),
                    "group": "samples",
                    "taken_at": "",
                    "layout": entry.get("layout"),
                }
            )
    return {"schema": 1, "source": "samples", "error": None, "frame": dict(SAMPLE_FRAME), "photos": photos}


def load_photos(force: bool = False) -> dict:
    """galah's photos.json via GALAH_URL/GALAH_TOKEN (ETag-aware), else the samples."""
    if not (GALAH_URL and GALAH_TOKEN):
        data = load_samples()
        if GALAH_URL and not GALAH_TOKEN:
            data["error"] = "GALAH_URL is set but GALAH_TOKEN is not; showing samples"
        return data
    now = time.monotonic()
    with _cache_lock:
        cached = _cache.get("photos")
        if cached and not force and now - cached[0] < PHOTOS_CACHE_SECONDS:
            return cached[1]
    status, headers, body = galah_get("/api/v1/photos.json", etag=_galah_etag["etag"])  # type: ignore[arg-type]
    payload: dict | None = None
    error = None
    if status == 304 and _galah_etag["body"] is not None:
        payload = _galah_etag["body"]  # type: ignore[assignment]
    elif status == 200:
        try:
            parsed = json.loads(body.decode("utf-8"))
        except (UnicodeDecodeError, ValueError):
            parsed = None
        if isinstance(parsed, dict) and parsed.get("schema") == 1 and isinstance(parsed.get("photos"), list):
            payload = parsed
            _galah_etag["etag"] = {k.lower(): v for k, v in headers.items()}.get("etag")
            _galah_etag["body"] = parsed
        else:
            error = "galah photos.json was not schema 1"
    elif status in (401, 403):
        error = f"galah refused the token (HTTP {status})"
    else:
        error = f"galah did not answer (HTTP {status or 'no connection'})"

    if payload is None:
        data = load_samples()
        data["error"] = (error or "galah unavailable") + "; showing samples"
        return data

    photos = []
    for p in payload.get("photos", []):
        pid = str(p.get("id", ""))
        if not _ID_RE.match(pid):
            continue
        item = {k: p.get(k) for k in ("id", "sender", "caption", "group", "taken_at", "sha256", "bytes")}
        item["url"] = f"/api/photo/{pid}.jpg"
        photos.append(item)
    frame = dict(SAMPLE_FRAME)
    frame.update({k: v for k, v in (payload.get("frame") or {}).items() if v not in (None, "")})
    data = {"schema": 1, "source": "galah", "error": None, "frame": frame, "photos": photos}
    with _cache_lock:
        _cache["photos"] = (now, data)
    return data


def load_photo(pid: str) -> bytes | None:
    if not _ID_RE.match(pid):
        return None
    if GALAH_URL and GALAH_TOKEN:
        with _photo_lock:
            if pid in _photo_cache:
                _photo_cache.move_to_end(pid)
                return _photo_cache[pid]
        status, _, body = galah_get(f"/api/v1/photos/{urllib.parse.quote(pid)}.jpg")
        if status == 200 and body[:2] == b"\xff\xd8":
            with _photo_lock:
                _photo_cache[pid] = body
                while len(_photo_cache) > PHOTO_CACHE_MAX:
                    _photo_cache.popitem(last=False)
            return body
    sample = SAMPLES / f"{pid}.jpg"
    if sample.is_file():
        return sample.read_bytes()
    return None


# ---- HTTP -----------------------------------------------------------------------

def launcher_html() -> bytes:
    cards = []
    if (PANELS["43in"] / "index.html").is_file():
        cards.append(("/43in/", "4.3″ console", "JC4827W543 · 480×272 · ESP32-S3", "The original weather console, pixel for pixel."))
    cards.append(("/7in", "7″ weather console", "JC1060P470C · 1024×600 · ESP32-P4", "Open Photo + Scrim over weather-matched Australian scenes. Four pages."))
    cards.append(("/10in", "10.1″ photo frame", "JC8012P4A1C · 800×1280 portrait · ESP32-P4", "Family photos from galah with an optional weather strip and night blackout."))
    items = "\n".join(
        f'<a class="card" href="{href}"><h2>{escape(title)}</h2><p class="hw">{escape(hw)}</p><p>{escape(text)}</p></a>'
        for href, title, hw, text in cards
    )
    galah = escape(GALAH_URL) if GALAH_URL and GALAH_TOKEN else "bundled samples (set GALAH_URL and GALAH_TOKEN for live photos)"
    page = f"""<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>weather-photo-panels preview</title>
<style>
body{{margin:0;background:#0d1117;color:#e6edf3;font:16px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif}}
main{{max-width:980px;margin:0 auto;padding:48px 24px}}
h1{{font-size:28px;margin:0 0 4px}} .sub{{color:#9aa7b4;margin:0 0 32px}}
.grid{{display:grid;grid-template-columns:repeat(auto-fit,minmax(260px,1fr));gap:18px}}
.card{{display:block;padding:22px;border:1px solid #30363d;border-radius:14px;background:#161b22;color:inherit;text-decoration:none}}
.card:hover{{border-color:#58a6ff}} .card h2{{margin:0 0 4px;font-size:21px}} .hw{{color:#58a6ff;margin:0 0 10px;font-size:14px}}
.card p{{margin:0}} dl{{margin-top:36px;color:#9aa7b4;font-size:14px}} dt{{float:left;width:150px}} dd{{margin:0 0 6px 150px;color:#e6edf3;word-break:break-all}}
</style></head><body><main>
<h1>weather-photo-panels</h1><p class="sub">Live browser previews of each panel, fed by real data through this server.</p>
<div class="grid">{items}</div>
<dl><dt>Weather source</dt><dd>{escape(UPSTREAM)}/display.json, /forecast.json</dd>
<dt>Photos</dt><dd>{galah}</dd></dl>
</main></body></html>"""
    return page.encode("utf-8")


class Handler(BaseHTTPRequestHandler):
    server_version = "weather-photo-panels-preview"

    def log_message(self, fmt: str, *args) -> None:
        print("[%s] %s" % (self.log_date_time_string(), fmt % args))

    def _send(self, status: int, kind: str, payload: bytes, cache: str = "no-store") -> None:
        self.send_response(status)
        self.send_header("Content-Type", kind)
        self.send_header("Cache-Control", cache)
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(payload)

    def _json(self, data: dict) -> None:
        self._send(200, "application/json; charset=utf-8", json.dumps(data).encode("utf-8"))

    def _redirect(self, location: str) -> None:
        self.send_response(302)
        self.send_header("Location", location)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def _static(self, base: Path, rel: str) -> None:
        if rel in ("", "/"):
            rel = "index.html"
        file_path = (base / rel.lstrip("/")).resolve()
        try:
            file_path.relative_to(base.resolve())
        except ValueError:
            self.send_error(404)
            return
        if not file_path.is_file():
            self.send_error(404)
            return
        kind = CONTENT_TYPES.get(file_path.suffix.lower(), "application/octet-stream")
        cache = "no-cache" if file_path.suffix in (".html", ".js", ".css") else "max-age=3600"
        self._send(200, kind, file_path.read_bytes(), cache)

    def do_HEAD(self) -> None:  # noqa: N802
        self.do_GET()

    def do_GET(self) -> None:  # noqa: N802
        path = urllib.parse.unquote(self.path.split("?", 1)[0])
        if path in ("/api/weather", "/api/conditions"):
            self._json(load_conditions())
            return
        if path == "/api/forecast":
            self._json(load_forecast())
            return
        if path == "/api/photos":
            self._json(load_photos())
            return
        match = re.fullmatch(r"/api/photo/([A-Za-z0-9_-]{1,64})\.jpg", path)
        if match:
            body = load_photo(match.group(1))
            if body is None:
                self.send_error(404)
            else:
                self._send(200, "image/jpeg", body, "max-age=86400")
            return
        if path in ("/", "/index.html"):
            self._send(200, "text/html; charset=utf-8", launcher_html())
            return
        if path in ("/console", "/console/", "/43in"):
            self._redirect("/43in/")
            return
        # The 4.3" console's own files are relative to its page, so it lives under /43in/.
        for name, base in PANELS.items():
            prefix = "/" + name
            if path == prefix or path.startswith(prefix + "/"):
                self._static(base, path[len(prefix):])
                return
        self.send_error(404)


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


    for name, base in PANELS.items():
        index = base / "index.html"
        print(f"panel {name}: {'ok' if index.is_file() else 'MISSING'} {index.relative_to(ROOT.parent)}")
    backgrounds = sorted(p.name for p in (PANELS["7in"] / "backgrounds").glob("*.png"))
    print("7in backgrounds", backgrounds)
    assert len(backgrounds) >= 4, "preview/panel7/backgrounds needs the four scene PNGs"
    # Each 7" background needs a JSON sidecar (same base name) with its credit/location.
    sidecars = []
    for bg in backgrounds:
        side = (PANELS["7in"] / "backgrounds" / bg).with_suffix(".json")
        assert side.is_file(), f"missing sidecar {side.relative_to(ROOT.parent)} for {bg}"
        meta = json.loads(side.read_text("utf-8"))
        assert isinstance(meta, dict), f"{side.name} is not a JSON object"
        assert meta.get("credit") or meta.get("location"), f"{side.name} has neither credit nor location"
        sidecars.append(side.name)
    print("7in sidecars", sidecars)
    photos = load_photos(force=True)
    print(
        "photos",
        json.dumps({"source": photos["source"], "count": len(photos["photos"]), "error": photos.get("error"), "frame": photos["frame"]}),
    )
    assert photos["photos"], "no photos (neither galah nor preview/panel10/samples)"
    first = load_photo(photos["photos"][0]["id"])
    assert first and first[:2] == b"\xff\xd8", "first photo is not a JPEG"
    print("first photo", photos["photos"][0]["id"], len(first), "bytes")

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
        # Not a failure of the preview itself: the default upstream is a placeholder.
        print(
            f"live weather unavailable from {UPSTREAM}: {live.get('error') or 'feed had no temperature'}. "
            "Local checks passed. Set WEATHER_UPSTREAM=http://your-weather-host to check your own source."
        )


def main() -> None:
    parser = argparse.ArgumentParser(description="Run the panel previews (4.3in, 7in, 10.1in) on this computer.")
    parser.add_argument("--port", type=int, default=8765)
    parser.add_argument("--host", default="127.0.0.1", help="Address to listen on (default 127.0.0.1).")
    parser.add_argument("--no-open", action="store_true", help="Do not open a browser.")
    parser.add_argument("--check", action="store_true", help="Parse the samples and the live feeds, then exit.")
    args = parser.parse_args()
    if args.check:
        self_check()
        return
    try:
        server = ThreadingHTTPServer((args.host, args.port), Handler)
    except OSError as exc:
        if exc.errno in (errno.EADDRINUSE, 48, 98):
            raise SystemExit(f"Port {args.port} is already in use. Try: python3 preview/serve.py --port {args.port + 1}") from exc
        raise
    url = f"http://127.0.0.1:{args.port}/"
    print(f"Previews at {url}  (4.3in: {url}43in/  7in: {url}7in  10.1in: {url}10in)")
    print(f"Weather: {UPSTREAM}/display.json (rss.xml fallback) and {UPSTREAM}/forecast.json")
    print(f"Photos:  {GALAH_URL + ' (galah)' if GALAH_URL and GALAH_TOKEN else 'bundled samples in preview/panel10/samples/'}")
    if not args.no_open:
        threading.Timer(0.4, lambda: webbrowser.open(url)).start()
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        print("\nStopped.")
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
