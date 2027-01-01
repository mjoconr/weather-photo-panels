"""WeeWX service: use indoor readings pushed by a weather panel.

Reads the newest file written by indoor_receiver.py and, while it is fresh,
puts its temperature and humidity into each LOOP packet as inTemp and
inHumidity, in WeeWX's own unit system. Optionally it also fills a spare
field (for example extraTemp1) with the sensor's station pressure.

Install (see README.md): copy this file to the WeeWX user folder, add it to
[Engine] [[Services]] data_services, and add an [IndoorPush] section.
"""
import glob
import json
import logging
import os
import time

import weewx
from weewx.engine import StdService
from weewx.units import CtoF, hPaToInHg, hPaToKPa

log = logging.getLogger(__name__)

DEFAULT_SPOOL = "/var/lib/indoor-push"


def _temp_from_c(value, unit_system):
    if unit_system == weewx.US:
        return CtoF(value)
    return value


def _pressure_from_hpa(value, unit_system):
    if unit_system == weewx.US:
        return hPaToInHg(value)
    if unit_system == weewx.METRICWX:
        return hPaToKPa(value)
    return value


def newest_reading(spool_dir, sensor=""):
    """Return the newest stored reading (optionally only for one sensor)."""
    best = None
    pattern = os.path.join(spool_dir, (sensor or "*") + ".json")
    for path in glob.glob(pattern):
        if os.path.basename(path).startswith("."):
            continue
        try:
            with open(path) as f:
                rec = json.load(f)
        except (OSError, ValueError):
            continue
        if not isinstance(rec, dict) or "received" not in rec:
            continue
        if best is None or rec["received"] > best["received"]:
            best = rec
    return best


class IndoorPush(StdService):
    def __init__(self, engine, config_dict):
        super().__init__(engine, config_dict)
        cfg = config_dict.get("IndoorPush", {})
        self.spool_dir = cfg.get("spool_dir", DEFAULT_SPOOL)
        self.sensor = cfg.get("sensor", "")
        self.max_age_s = int(cfg.get("max_age_s", 180))
        self.override = cfg.get("override", "always").strip().lower()
        self.pressure_field = cfg.get("pressure_field", "").strip()
        self._last_state = None
        self.bind(weewx.NEW_LOOP_PACKET, self.new_loop_packet)
        log.info("IndoorPush: spool %s, sensor %s, max age %d s, override %s",
                 self.spool_dir, self.sensor or "(newest)", self.max_age_s, self.override)

    def _note(self, state):
        if state != self._last_state:
            log.info("IndoorPush: %s", state)
            self._last_state = state

    def new_loop_packet(self, event):
        rec = newest_reading(self.spool_dir, self.sensor)
        if rec is None:
            return self._note("no pushed indoor reading yet")
        age = time.time() - float(rec["received"])
        if age > self.max_age_s:
            return self._note("pushed indoor reading is stale; leaving the station values")
        packet = event.packet
        units = packet.get("usUnits", weewx.METRIC)
        if "inTemp" in rec and (self.override == "always" or packet.get("inTemp") is None):
            packet["inTemp"] = _temp_from_c(float(rec["inTemp"]), units)
        if "inHumidity" in rec and (self.override == "always" or packet.get("inHumidity") is None):
            packet["inHumidity"] = float(rec["inHumidity"])
        if self.pressure_field and "pressure" in rec:
            packet[self.pressure_field] = _pressure_from_hpa(float(rec["pressure"]), units)
        self._note("using pushed indoor readings from %s" % rec.get("sensor", "?"))
