# 10.1″ photo frame: design (JC8012P4A1C)

Status: **design, not yet built.** The server half, [`galah`](../server/galah/README.md),
exists and is tested. This document specifies the frame firmware that consumes it.
The browser preview (`python3 preview/serve.py`, then `/10in`) draws the frame
against real photos (from your galah, or bundled samples) and your live weather.

## 1. Hardware

| | |
|---|---|
| Board | Guition **JC8012P4A1C** (vendor pack: JC8012P4A1C_I_W_Y) |
| MCU | **ESP32-P4** + **ESP32-C6** (Wi-Fi 6 / BLE 5 over SDIO, ESP-Hosted) |
| Display | 10.1″ IPS, **800×1280 native portrait**, **JD9365** over 2-lane **MIPI-DSI** |
| Touch | **GSL3680** capacitive, I²C SDA 7 / SCL 8, RST 22, INT 21 |
| Memory | 16 MB flash, **32 MB PSRAM** |
| Storage | **microSD, 4-bit SDMMC** (D0–D3 = 39–42, CMD 44, CLK 43), FAT32, long file names |
| Backlight | LEDC PWM on **GPIO23** |
| Media | **hardware JPEG decoder** (`jpeg_new_decoder_engine`), PPA scale/rotate |
| Toolchain | ESP-IDF 6.x, LVGL 9, `esp_lvgl_port`, C17 |

Pins are from the vendor pack, summarised in
[JC8012P4A1C_I_W_Y-NOTES.md](JC8012P4A1C_I_W_Y-NOTES.md). Confirm on hardware.

## 2. What it is for

A **family photo frame** for someone who should never have to touch it. Photos
arrive from family members (through galah); the frame shows them one at a time,
full screen, in **portrait** (the panel's native orientation, so no rotation
cost). An optional strip at the bottom shows a big clock, the date and the
weather. At night the screen goes completely dark.

Design goals, in order:

1. **Zero interaction.** Power on and it works; recovers by itself from Wi-Fi or
   server outages.
2. **Readable by an older person** at 2–3 m: large, high-contrast, no small print.
3. **Nobody gets cropped out** of a group photo.
4. **Dark at night**, so it can live in a bedroom or lounge.
5. **Works without weather.** The strip is optional; photo-only is a first-class mode.

## 3. Orientation and frame size

The frame runs at the panel's native **800×1280 portrait**. galah renders every
photo to exactly **800×1280** (`photos.FrameW/FrameH`), so the firmware never
scales or crops: it decodes and blits. (The vendor demo rotates to 1280×800
landscape in software; this design does not.)

## 4. galah API contract

Base URL and token are build-time settings in the gitignored `wifi_secret.h`:

```c
#define GALAH_URL    "https://photos.example.com"
#define GALAH_TOKEN  "…from the galah admin page…"
```

### 4.1 Photo list

```http
GET /api/v1/photos.json?limit=1000
Authorization: Bearer <token>
If-None-Match: "<etag from last time>"
```

- `200` with `ETag`, or **`304 Not Modified`** when nothing changed (cheap; poll
  every **10 minutes**).
- `401`: wrong token. Keep showing the cache and show nothing alarming on screen;
  log it.

```json
{
  "schema": 1,
  "frame": {
    "width": 800, "height": 1280,
    "slide_seconds": 30,
    "night_start": "21:00", "night_end": "06:00",
    "timezone": "Australia/Adelaide"
  },
  "photos": [
    {
      "id": "138a5c90e8b8d74a",
      "url": "/api/v1/photos/138a5c90e8b8d74a.jpg",
      "sender": "Kate", "caption": "At the beach", "group": "Family",
      "taken_at": "2026-12-13T01:00:00Z",
      "sha256": "…", "bytes": 183422
    }
  ]
}
```

- `photos` lists only visible photos (hidden ones are left out). Ask for
  `limit=1000` (galah's maximum; default 200) so the list covers the whole cache.
- `frame` carries the settings that the galah admin page controls, so the frame
  needs no settings UI: slide time, the blackout window and its time zone.
- Photo ids are immutable. A changed picture always gets a new id.

### 4.2 One photo

```http
GET /api/v1/photos/{id}.jpg
Authorization: Bearer <token>
```

Returns `image/jpeg`, **baseline, exactly 800×1280**, with `ETag: "<sha256>"` and
`Cache-Control: public, max-age=86400`. Typically 120–300 KB.

### 4.3 How galah frames photos

The frame shows what galah sends. galah decides the layout per photo:

| Source photo | Layout | Result |
|---|---|---|
| Portrait, aspect close to 10:16 (phone portraits) | **cover** | scaled and centre-cropped to fill 800×1280 |
| Landscape, square, or very tall | **blur** | the **whole** photo, scaled to fit the width, centred over a soft blurred copy of itself darkened to 55 %, with a faint shadow around the photo |

The blurred-backdrop layout is why nobody at the edge of a landscape group photo
is cut off. EXIF orientation is applied before either layout.

## 5. Photo engine (firmware)

```text
 galah ──HTTPS──► download task ──► microSD /photos/<id>.jpg (+ index.json)
                                       │
                 slideshow task ◄──────┘  pick next id
                       │ read file (≤ 400 KB) into PSRAM
                       │ hardware JPEG decode → RGB565 800×1280 (2 MB) in PSRAM
                       ▼
                 LVGL image object (double buffer, 1.5 s crossfade)
```

- **Sync (every 10 min, and at boot):** fetch `photos.json` with `If-None-Match`.
  On `200`, write the list to `/sdcard/photos/index.json` (temp file + rename),
  then download any id not on the card, newest first, one at a time, writing to
  `<id>.jpg.part` and renaming when the length (and optionally SHA-256) matches.
  Delete files whose id is no longer in the list (hidden on the admin page).
- **Cache size:** keep up to **1000 photos** or until the card has 500 MB free,
  whichever comes first, oldest deleted first. A 32 GB card holds about 100 000.
- **Slideshow:** shuffle the list into a play order so every photo is shown once
  before any repeats; newly arrived photos are shown next (once). Each photo
  stays `frame.slide_seconds` (default 30 s).
- **Decode ahead:** the next photo is decoded into the spare PSRAM buffer while
  the current one is on screen, so changes are instant. Two 800×1280 RGB565
  buffers = 4 MB of the 32 MB PSRAM.
- **TLS:** `esp_http_client` with the ESP-IDF certificate bundle (Let's Encrypt
  roots). Bearer token in the `Authorization` header only; it is never logged.

### 5.1 Offline behaviour

| Situation | Behaviour |
|---|---|
| Wi-Fi or galah down at boot | read `index.json` from the card and start the slideshow from cached files immediately |
| Down later | keep cycling the card; retry sync with back-off (1, 2, 5, 10 min) |
| No card | stream: download the next photo straight into PSRAM each time (no offline fallback) |
| Card and server both empty | a calm full-screen clock (and the strip, if weather is configured) |
| A cached file fails to decode | delete it and move on |

The frame **never shows an error dialog**. Problems go to the serial log and,
optionally, to a small status dot in the strip.

## 6. Screen layout (800×1280)

```text
┌──────────────────────────────┐ 0
│ Caption (34 px)               │  top caption over a 160 px soft gradient,
│ from Kate (24 px)             │  only when the photo has a caption/sender
│                              │
│          PHOTO                │
│        800×1280               │
│                              │
├──────────────────────────────┤ 950  ← weather strip (330 px), optional
│ 3:42 pm            Sunday     │  clock 118 px, am/pm 48 px; weekday 46 px
│                  13 December  │  date 38 px
│ ☀ 29°     24 %      1014 hPa  │  temp 76 px; figures 52 px, labels 26 px
│ Tomorrow: Sunny 15–35°  ● Live │  forecast 34 px; status 22 px
└──────────────────────────────┘ 1280
```

### 6.1 Weather strip (optional)

- **Solid** dark panel (rgba 6,9,14 at 88 %) with a 2 px light top rule. Not a
  translucent scrim: contrast must not depend on the photo.
- 40 px side padding. **No text smaller than 22 px**; everything important is
  34 px or larger. White on near-black, secondary text #C9D1DC.
- Row 1: clock (12-hour, 118 px bold) and am/pm; weekday and date right-aligned.
- Row 2: weather icon + outside temperature as a **whole number** (76 px),
  humidity %, and **pressure as whole hPa** (never wraps). If the source has no
  barometer, the third figure becomes **today's high** instead of showing `--`.
- Row 3: one forecast line. Before 15:00 "Today: <précis>, up to <max>°"; from
  15:00 "Tomorrow: <précis> <min>–<max>°". Then a status: green dot "Live" when
  the reading is under 20 minutes old, otherwise an amber dot and the time of
  the last good reading.
- Data: the same `display.json` / `forecast.json` as the other panels
  ([contract](../weather-sources/README.md)), polled every 60 s / 30 min.

### 6.2 Photo-only mode

If no weather URL is configured, or `display.json` has never loaded, the strip
is not drawn and the photo uses all 1280 rows. galah has no weather code; a
photo-frame-only install needs nothing else. (Build flag `FRAME_WEATHER_STRIP 0`
removes the strip completely.)

### 6.3 Caption

When a photo has a caption or sender, a 160 px top gradient (black 55 % → 0)
carries the caption (34 px) and "from <sender>" (24 px). Keep captions to one
line (truncate with an ellipsis at 36 characters).

## 7. Night blackout

- Default **21:00–06:00**, taken from `frame.night_start` / `night_end` in
  `photos.json` and evaluated in `frame.timezone` (converted to a POSIX `TZ`
  string at build time for the handful of zones in use; fall back to the
  build-time `TZ`). A window that crosses midnight is handled
  (`start > end` means "from start until end the next day").
- At the start of the window the backlight fades to **0** over 3 s (LEDC duty 0)
  and LVGL rendering is paused, so the panel is truly black.
- **Touch at night** shows a dim clock (backlight about 15 %) for **30 s**, then
  dark again. No photos at night.
- At the end of the window the backlight fades up over 10 s with a fresh photo.
- Downloads continue at night (quiet time for the network).
- If the clock has never synced (no SNTP since boot) the frame stays on rather
  than risk going dark in the daytime.

## 8. Firmware structure

```text
firmware/
  main/                       shared: app_main, weather client, JSON parse
  boards/jc8012p4a1/          sdkconfig.defaults, partitions.csv, board_jc8012p4a1.c
                              (JD9365 DSI, GSL3680 touch, LEDC GPIO23, SDMMC 4-bit)
  components/galah_client/    (planned) photos.json sync, ETag, downloads, SD cache
  components/photo_frame/     (planned) slideshow, JPEG decode, crossfade, captions
  components/weather_strip/   (planned) the bottom strip, optional
  components/night_mode/      (planned) schedule, backlight fades, touch wake
```

Components from the vendor pack worth reusing: `esp_lcd_jd9365`,
`esp_lcd_touch_gsl3680` and the hardware JPEG pattern in
`ImageDisplay.cpp` (decode to RGB565; note the BGR order).

## 9. Bring-up checklist

- [ ] Vendor demo flashed once: panel, touch, C6 firmware version recorded.
- [ ] `build.sh jc8012p4a1` builds with ESP-IDF 6.x; panel lights in portrait.
- [ ] One 800×1280 JPEG from the SD card through the hardware decoder.
- [ ] Wi-Fi via C6; HTTPS to galah with the certificate bundle; ETag/304 seen.
- [ ] Cache + offline start (pull the network cable on galah's host and reboot the frame).
- [ ] Weather strip with live data; photo-only when the URL is empty.
- [ ] Night window from `photos.json`; backlight measured at 0; touch wake.
- [ ] Soak test: 72 hours, no reboots, PSRAM steady.

## 10. Trying it in the browser

```sh
python3 preview/serve.py                                       # samples + live weather
GALAH_URL=https://photos.example.com GALAH_TOKEN=… python3 preview/serve.py   # your photos
```

The preview server proxies galah, so the token stays on your computer and never
reaches the browser. Controls beside the frame: weather strip on / photo-only,
night blackout (schedule / preview night / force day), next photo. URL options:
`/10in?strip=off&night=on`.
