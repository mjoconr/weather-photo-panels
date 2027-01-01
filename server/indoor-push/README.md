# Indoor readings from a panel to WeeWX

Optional path for the indoor sensor on a 4.3" panel (JC4827W543, sensor plug
P5). The panel can POST each indoor reading to a small receiver on your LAN.
The receiver saves the latest reading, and a WeeWX service copies it into
WeeWX as `inTemp` and `inHumidity`, so the station's `display.json` and the
panels then show it as "Inside".

Nothing here is installed or deployed by the repository. Setting it up on a
server is a separate step.

```
4.3" panel --POST /indoor JSON--> indoor_receiver.py --writes--> spool/<sensor>.json
                                                                      |
                                              indoor_weewx.py (WeeWX service) reads it
                                                                      |
                                                   LOOP packet inTemp / inHumidity
```

## Panel side

The push is off by default (`CONFIG_WEATHER_INDOOR_PUSH`). To use it, enable
that option in the 4.3" build and set these in the gitignored
`firmware/main/wifi_secret.h`:

```c
#define WEATHER_INDOOR_PUSH_URL    "http://receiver.example.lan:8086/indoor"
#define WEATHER_INDOOR_PUSH_TOKEN  "change-me"   /* optional */
#define WEATHER_INDOOR_PUSH_SENSOR "panel43"     /* optional, default "panel" */
```

Each reading (every 30 s by default) is sent as
`{"sensor":"panel43","inTemp":21.50,"inHumidity":45.0,"pressure":1008.20}`.
Values are degrees C, %RH and station pressure in hPa. Humidity or pressure is
left out when the sensor does not give it. With an empty URL nothing is sent.

## Receiver

Python 3 standard library only.

| Setting | Default | Meaning |
|---|---|---|
| `INDOOR_BIND` | `0.0.0.0` | listen address |
| `INDOOR_PORT` | `8086` | listen port |
| `INDOOR_SPOOL_DIR` | `./indoor-spool` | where `<sensor>.json` files are written |
| `INDOOR_PUSH_TOKEN` | unset | when set, requests need `Authorization: Bearer <token>` |

```sh
INDOOR_SPOOL_DIR=/var/lib/indoor-push INDOOR_PUSH_TOKEN=change-me python3 indoor_receiver.py
```

It accepts `POST /indoor` and answers `GET /healthz`. It rejects bodies over
1 KB, bad JSON, a missing or out-of-range `inTemp`, humidity outside 0-100,
pressure outside 300-1100 hPa, and sensor names other than 1-32 letters,
digits, `_`, `.` or `-`. Each file is replaced atomically and holds the
reading plus `received` (Unix seconds). Keep it on the LAN only; it has no TLS.

The spool directory must be writable by the receiver and readable by WeeWX.
For example, run the receiver as the `weewx` user, or make the directory
group-readable.

Tests: `python3 -m unittest -v test_indoor_receiver`

## WeeWX service

1. Copy `indoor_weewx.py` into the WeeWX user folder (`/usr/share/weewx/user`
   for a package install, `~/weewx-data/bin/user` for a pip install).
2. In `weewx.conf`:

   ```ini
   [Engine]
       [[Services]]
           data_services = ..., user.indoor_weewx.IndoorPush

   [IndoorPush]
       spool_dir = /var/lib/indoor-push
       sensor = panel43        # optional; default: whichever sensor reported last
       max_age_s = 180         # older readings are ignored
       override = always       # or "missing": only fill inTemp/inHumidity when the station has none
       pressure_field =        # optional spare field, e.g. extraTemp1, for the sensor pressure
   ```

   Keep the other services already listed in `data_services`.
3. Restart WeeWX and look for `IndoorPush:` lines in its log.

The service converts the temperature to the WeeWX unit system (US, METRIC or
METRICWX). The sensor pressure is station pressure, not sea-level pressure, so
it never replaces `barometer` or `pressure`. If readings stop, WeeWX goes back
to its own indoor values once the last reading is older than `max_age_s`.

The archive records then hold the panel's indoor values, the same as LOOP.
