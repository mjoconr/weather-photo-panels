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
| `/api/photos` | galah `/api/v1/photos.json` (ETag-aware) or the bundled samples, same shape; photo URLs rewritten to `/api/photo/<id>.jpg`. Each galah photo also gets a `background` object (`location`, `credit`, `licence`) for the 7″ caption |
| `/api/photo/<id>.jpg` | one 800×1280 JPEG, proxied from galah with the token, or a sample |
| `/galah/photos.json` | same as `/api/photos` |
| `/galah/photo/<id>` (`.jpg` optional) | same as `/api/photo/<id>.jpg` |
| `/galah/status` | galah status: not configured, reachable with N photos, or error. Never includes the token |
| `/7in/backgrounds.json` | the default 7″ background choice (`samples` or `galah`) and the sample sidecars |

## Settings (environment)

| Variable | Default | Meaning |
|---|---|---|
| `WEATHER_UPSTREAM` | `http://weather.example.com` | base URL that serves `display.json` and `forecast.json`. **Set your own.** |
| `GALAH_URL` | unset | base URL of your galah server. Unset: `/10in` shows `panel10/samples/` |
| `GALAH_FRAME_TOKEN` | unset | galah frame token. Used only server-side; never sent to the browser. `GALAH_TOKEN` is an older alias |
| `GALAH_TOKEN_FILE` | `~/.config/weather-photo-panels/galah.token` if it exists | file that holds the frame token |
| `GALAH_CACHE_DIR` | `preview/.galah-cache/` | disk cache for galah photos (gitignored) |
| `GALAH_TIMEOUT` | `8` | seconds to wait for galah before falling back |
| `PANEL7_BACKGROUNDS` | `samples` | `galah` to use the frame's photos as the 7″ weather backgrounds by default |

Command-line equivalents: `--galah-url URL`, `--galah-token TOKEN_OR_FILE`,
`--galah-token-file FILE`, `--panel7-backgrounds samples|galah`.

## Pointing the preview at a galah frame

1. In galah's **/admin → Frames**, open the frame you want to preview and copy
   its token.
2. Save the token in a file outside the repo, readable only by you:

   ```sh
   mkdir -p ~/.config/weather-photo-panels
   pbpaste > ~/.config/weather-photo-panels/galah.token   # or paste it with an editor
   chmod 600 ~/.config/weather-photo-panels/galah.token
   ```

3. Start the preview with the galah address:

   ```sh
   GALAH_URL=https://galah.example.com python3 preview/serve.py
   # or: python3 preview/serve.py --galah-url https://galah.example.com --galah-token-file ~/path/to/frame.token
   python3 preview/serve.py --check      # prints: galah: reachable with N photos
   ```

The token is looked up in this order: `--galah-token` (the token itself, or a
path to a file holding it), `GALAH_FRAME_TOKEN`, `GALAH_TOKEN`,
`--galah-token-file`, `GALAH_TOKEN_FILE`, then
`~/.config/weather-photo-panels/galah.token`. Prefer a file: a token typed on
the command line can show up in the process list. A token file kept inside the
repo folder is ignored by git if it ends in `.token`.

**Keeping the token safe.** Only `serve.py` talks to galah, sending
`Authorization: Bearer <frame token>` to `/api/v1/photos.json` and
`/api/v1/photos/<id>.jpg`. The browser only asks this server
(`/api/photos`, `/galah/...`), so the token never reaches the page, its URLs or
its network log. Log lines and `--check` show at most the first 4 characters
and the length, e.g. `a1b2…(64 chars)`.

**Caching and refresh.** The photo list is refreshed from galah every 3 minutes
(galah sends an `ETag`, so an unchanged list is a cheap `304`). Each photo is
downloaded once and kept in `preview/.galah-cache/<frame>/`; galah photo ids
never change. Photos that disappear from the frame's list (hidden or removed)
are deleted from the cache at the next refresh.

**When galah fails.** Requests time out after `GALAH_TIMEOUT` seconds. If galah
refuses the token, is unreachable or returns something unexpected, the preview
keeps showing the last list it got from galah; if it never got one, it shows
the bundled samples. Either way the reason is shown: in the `/10in` side panel,
and in the `/7in` status line when galah backgrounds are on.

`/admin` is limited by IP address on the real server, but the frame API only
needs the frame token, so the preview works from anywhere the frame API is
reachable.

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
- **galah photos as backgrounds:** open `/7in?bg=galah`, press the
  **galah photos** button in the bar, or start with `PANEL7_BACKGROUNDS=galah`
  (or `--panel7-backgrounds galah`). `/7in?bg=samples` switches back. The
  sample scenes stay the default. With galah backgrounds the photos change
  every 60 s, newest first, and are centre-cropped to 1024×600.
  galah's photo list has no place name, so the caption uses the chat (group)
  name in the location slot, and the sender as the credit:
  `📍 Family Chat · © Sam Example`. If there is no chat name (for example a
  manual upload), only the credit is shown, unless the sender is unknown, in
  which case the sender's first name fills the location slot. A sender that is
  only a phone number is never shown. No licence is shown: family photos are
  not published under a licence, and a made-up label such as "Family" would
  read as one. If galah is not configured or cannot be reached, the sample
  scenes are shown and the status line says why.

## 10.1″ preview (`/10in`)

- Crossfading slideshow at `frame.slide_seconds`, captions, the weather strip
  (hidden automatically when there is no weather), night blackout from
  `frame.night_start/night_end` with a 30 s tap-to-wake clock.
- Side panel: strip on / photo-only, night (schedule / preview / force day),
  next photo, and what source each feed came from.
- URL options: `/10in?strip=off&night=on`.
- Photos come from the configured galah frame (see above), otherwise from the
  bundled samples.
- `panel10/samples/`: five 800×1280 JPEGs rendered the way galah renders them
  (two portrait-fill, three landscape on a blurred backdrop) plus
  `samples.json`. All are generated images; no real people.
