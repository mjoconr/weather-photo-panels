# Browser previews

Run every panel in a browser on your computer, against real data, before (or
instead of) flashing anything. Python 3.9+ standard library only.

```sh
python3 preview/serve.py                 # opens http://127.0.0.1:8765/
python3 preview/serve.py --port 8766 --no-open
python3 preview/serve.py --check         # parse a sample + the live feeds, then exit
```

| Route | Panel | Files |
|---|---|---|
| `/` | launcher | built into `serve.py` |
| `/43in/` (also `/console`) | 4.3″ JC4827W543, 480×272 weather console | `console/` |
| `/7in` | 7″ JC1060P470C, 1024×600 weather console, Open Photo + Scrim | `panel7/` |
| `/10in` | 10.1″ JC8012P4A1C, 800×1280 photo frame + weather strip | `panel10/` |

API used by the pages (the browser only ever talks to `serve.py`):

| Route | What |
|---|---|
| `/api/weather` (alias `/api/conditions`) | `display.json` + `forecast.json` from `$WEATHER_UPSTREAM`, normalised; WeeWX `rss.xml` as a fallback |
| `/api/forecast` | `forecast.json` only |
| `/api/photos` | galah `/api/v1/photos.json` (ETag-aware) or the bundled samples, same shape; photo URLs rewritten to `/api/photo/<id>.jpg` |
| `/api/photo/<id>.jpg` | one 800×1280 JPEG, proxied from galah with the token, or a sample |

## Settings (environment)

| Variable | Default | Meaning |
|---|---|---|
| `WEATHER_UPSTREAM` | `http://weather.example.com` | base URL that serves `display.json` and `forecast.json`. **Set your own.** |
| `GALAH_URL` | unset | base URL of your galah server. Unset: `/10in` shows `panel10/samples/` |
| `GALAH_TOKEN` | unset | galah API token. Used only server-side; never sent to the browser |

```sh
WEATHER_UPSTREAM=http://weather.example.lan \
GALAH_URL=https://photos.example.com GALAH_TOKEN=... \
python3 preview/serve.py
```

If galah refuses the token or cannot be reached, `/10in` falls back to the
samples and says why in the side panel.

## 7″ preview (`/7in`)

- Four pages: Now, Today, Forecast, Pressure · Wind · Rain; auto-rotates every 12 s.
- Background picked from live readings + sunrise/sunset with the same rules as
  the firmware design (`classify()` in `panel7/app.js` ↔
  [DESIGN-7IN §6.2](../docs/DESIGN-7IN-JC1060P470.md#62-choosing-the-scene)).
- The bar forces a scene or page. URL options: `/7in?scene=storm&view=forecast`.
- `panel7/backgrounds/`: four 1280×720 sample scenes generated for this project
  (sunny outback, rainy bush, stormy coast, clear night).
- Each sample background has a JSON sidecar with the same base name
  (`backgrounds/stormy-coast.json` next to `stormy-coast.png`) holding its
  `credit`, `licence` and `location`. The preview shows them as a small caption
  at the bottom centre of the panel, which crossfades with the photo, the same
  way the firmware reads `/bg/<scene>/<name>.json` from the microSD card
  ([DESIGN-7IN §6.3](../docs/DESIGN-7IN-JC1060P470.md#63-photo-credit-and-location)).
  `serve.py --check` fails if a background has no sidecar.

## 10.1″ preview (`/10in`)

- Crossfading slideshow at `frame.slide_seconds`, captions, the weather strip
  (hidden automatically when there is no weather), night blackout from
  `frame.night_start/night_end` with a 30 s tap-to-wake clock.
- Side panel: strip on / photo-only, night (schedule / preview / force day),
  next photo, and what source each feed came from.
- URL options: `/10in?strip=off&night=on`.
- `panel10/samples/`: five 800×1280 JPEGs rendered the way galah renders them
  (two portrait-fill, three landscape on a blurred backdrop) plus
  `samples.json`. All are generated images; no real people.
