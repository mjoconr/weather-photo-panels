#!/usr/bin/env python3
"""LAN receiver for indoor readings POSTed by a weather panel.

A 4.3" panel with CONFIG_WEATHER_INDOOR_PUSH enabled POSTs JSON such as

    {"sensor": "panel43", "inTemp": 21.50, "inHumidity": 45.0, "pressure": 1008.20}

(degrees C, %RH, station pressure in hPa; humidity or pressure may be absent).
Each accepted reading is written, one JSON file per sensor, into a spool
directory. The WeeWX service in indoor_weewx.py reads those files and puts the
values into WeeWX's LOOP packets. Python 3 standard library only.

    INDOOR_PUSH_TOKEN   optional bearer token; when set, requests must send
                        "Authorization: Bearer <token>"
    INDOOR_SPOOL_DIR    where readings are written (default ./indoor-spool)
    INDOOR_BIND         listen address (default 0.0.0.0, the LAN)
    INDOOR_PORT         listen port (default 8086)
"""
import hmac
import json
import math
import os
import re
import sys
import tempfile
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MAX_BODY = 1024
SENSOR_RE = re.compile(r"^[A-Za-z0-9_.-]{1,32}$")
RANGES = {"inTemp": (-60.0, 80.0), "inHumidity": (0.0, 100.0), "pressure": (300.0, 1100.0)}


class ReadingError(ValueError):
    pass


def parse_reading(raw, now=None):
    """Validate a POST body and return the record to store."""
    try:
        doc = json.loads(raw.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError):
        raise ReadingError("body is not JSON")
    if not isinstance(doc, dict):
        raise ReadingError("body is not a JSON object")
    sensor = doc.get("sensor", "panel")
    if not isinstance(sensor, str) or not SENSOR_RE.match(sensor):
        raise ReadingError("sensor must be 1-32 letters, digits, '_', '.' or '-'")
    if "inTemp" not in doc:
        raise ReadingError("inTemp is required")
    rec = {"sensor": sensor, "received": int(time.time() if now is None else now)}
    for key, (lo, hi) in RANGES.items():
        if key not in doc or doc[key] is None:
            continue
        val = doc[key]
        if isinstance(val, bool) or not isinstance(val, (int, float)) or not math.isfinite(val):
            raise ReadingError(f"{key} must be a number")
        if not lo <= val <= hi:
            raise ReadingError(f"{key} out of range")
        rec[key] = float(val)
    return rec


def store_reading(spool_dir, rec):
    os.makedirs(spool_dir, exist_ok=True)
    path = os.path.join(spool_dir, rec["sensor"] + ".json")
    fd, tmp = tempfile.mkstemp(dir=spool_dir, prefix=".tmp-")
    try:
        with os.fdopen(fd, "w") as f:
            json.dump(rec, f)
        os.chmod(tmp, 0o644)
        os.replace(tmp, path)
    except BaseException:
        if os.path.exists(tmp):
            os.unlink(tmp)
        raise
    return path


def make_handler(spool_dir, token):
    class Handler(BaseHTTPRequestHandler):
        server_version = "indoor-push/1"

        def _reply(self, code, msg):
            body = (msg + "\n").encode()
            self.send_response(code)
            self.send_header("Content-Type", "text/plain")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            if self.path == "/healthz":
                self._reply(200, "ok")
            else:
                self._reply(404, "not found")

        def do_POST(self):
            if self.path.split("?", 1)[0] != "/indoor":
                return self._reply(404, "not found")
            if token:
                got = self.headers.get("Authorization", "")
                if not hmac.compare_digest(got.encode(), ("Bearer " + token).encode()):
                    return self._reply(401, "unauthorized")
            try:
                length = int(self.headers.get("Content-Length", "0"))
            except ValueError:
                return self._reply(400, "bad content length")
            if length <= 0 or length > MAX_BODY:
                return self._reply(413 if length > MAX_BODY else 400, "bad body size")
            try:
                rec = parse_reading(self.rfile.read(length))
            except ReadingError as e:
                return self._reply(400, str(e))
            try:
                store_reading(spool_dir, rec)
            except OSError as e:
                self.log_error("cannot store reading: %s", e)
                return self._reply(500, "cannot store reading")
            self.log_message("stored %s: inTemp=%s inHumidity=%s pressure=%s", rec["sensor"],
                             rec.get("inTemp"), rec.get("inHumidity"), rec.get("pressure"))
            return self._reply(200, "ok")

        def log_message(self, fmt, *args):
            sys.stderr.write("%s %s\n" % (time.strftime("%Y-%m-%d %H:%M:%S"), fmt % args))

    return Handler


def main():
    spool = os.environ.get("INDOOR_SPOOL_DIR", os.path.join(os.getcwd(), "indoor-spool"))
    token = os.environ.get("INDOOR_PUSH_TOKEN", "")
    bind = os.environ.get("INDOOR_BIND", "0.0.0.0")
    port = int(os.environ.get("INDOOR_PORT", "8086"))
    httpd = ThreadingHTTPServer((bind, port), make_handler(spool, token))
    print(f"indoor receiver on {bind}:{port}, spool {spool}, token {'set' if token else 'not set'}",
          file=sys.stderr)
    httpd.serve_forever()


if __name__ == "__main__":
    main()
