# 7″ weather console: design (JC1060P470C)

Status: **design, not yet built.** Hardware arrives before firmware. Everything
here can be tried today in the browser preview (`python3 preview/serve.py`, then
open `/7in`), which draws this design against your live `display.json` and
`forecast.json`. Where the preview and this document disagree, fix one of them.

## 1. Hardware

| | |
|---|---|
| Board | Guition **JC1060P470C** (sold as JC1060P470C_I_W_Y) |
| MCU | **ESP32-P4** (dual RISC-V, 400 MHz) + **ESP32-C6** for Wi-Fi 6 / BLE 5 over SDIO (ESP-Hosted) |
| Display | 7″ IPS, **1024×600**, landscape, **JD9165** controller over MIPI-DSI |
| Touch | capacitive, I²C (GT911 per the listing; confirm on the board) |
| Memory | **16 MB flash, 32 MB PSRAM** |
| Storage | **microSD (TF) slot**, FAT32 |
| Toolchain | **ESP-IDF 6.x** (the release line that supports P4 silicon v3.x), **LVGL 9**, `esp_lvgl_port`, C17 |
| Build | `firmware/scripts/build.sh jc1060p470` (target `esp32p4`) |

Pin numbers (backlight PWM, touch I²C, SDMMC) are to be read from the vendor
pack and recorded in [`firmware/boards/jc1060p470/README.md`](../firmware/boards/jc1060p470/README.md)
when the board is brought up. Do not guess them from the 10.1″ board.

## 2. What it is for

A wall or bench **weather console**: colourful, readable across a room, with the
same data as the 4.3″ console at a size that can carry a full-screen photograph.
The photograph is not decoration. It tells you the weather at a glance: a sunny
outback scene, a rainy bush track, a storm on the coast, a clear night sky.

Design goals, in order:

1. **Legible from 3 m** in daylight and at night. The key numbers are at least
   38 px tall, the outside temperature 150 px.
2. **The photo stays open.** No heavy opaque tiles over the middle of the picture.
3. **Honest data.** Missing readings show `--`, never an invented value. An old
   reading says how old it is, in red after 20 minutes.
4. **Works without touching it.** Pages rotate on their own; touch is optional.

## 3. Overlay style: Open Photo + Scrim (default)

Three overlay styles were mocked up (dark glass cards, high-contrast cards,
open photo). **Open Photo + Scrim** is the default and the only one the firmware
needs to ship:

- The background image fills all 1024×600 pixels (cover-crop, centred).
- One full-screen **vertical gradient scrim** sits over it, darkest where text is:

  | Position (from top) | Black alpha |
  |---|---|
  | 0 % | 0.58 |
  | 20 % | 0.20 |
  | 45 % | 0.10 |
  | 74 % | 0.45 |
  | 100 % | 0.76 |

- Text is white with a soft dark shadow (LVGL: `lv_obj_set_style_text_color`
  white, plus a 1–2 px offset shadow label or a pre-blurred glyph shadow if the
  frame rate allows). Divider lines are 1 px white at 22–25 % opacity.
- No boxes, no rounded panels behind numbers. The only filled shapes are the page
  tabs in the header (selected tab: 93 % white with dark text).

LVGL implementation: draw the scrim once into a 1×600 ARGB8888 gradient image
and stretch it horizontally, or use `lv_obj_set_style_bg_grad` on a transparent
full-screen object with stops at the positions above (LVGL 9 supports more than
two gradient stops through `lv_grad_dsc_t`).

## 4. Screen layout (1024×600)

```text
┌──────────────────────────────────────────────────────────────────────────┐ 0
│ Town  Region        [Now][Today][Forecast][Baro·Wind]     Sun 13 Dec 3:42 pm │ header 14–68
│                                                                          │
│  ☀  35.9°                       Humidity                     31 %        │
│                                  Wind SSW                 6 km/h · gust 20│ main 84–536
│  Sunny                           Pressure                  1014 hPa ↑    │
│  Feels like 36.4° · Dew 16.3°    Rain today                 0.0 mm       │
│                                                                          │
│  High 39° 10:56 am   Low 20° 5:24 am   Tomorrow Sunny 15–35°  ☀ 5:55–8:21 │
│  Updated 11:55 am · 3 min ago                        Forecast: Town      │ footer 548–584
└──────────────────────────────────────────────────────────────────────────┘ 600
```

- Margins: 24 px left and right.
- **Header** (y 14–68): place name (text before the first comma of
  `station.location`, 30 px bold) and the second part (19 px), four page tabs
  (17 px, 16 px radius), date (19 px) and clock (32 px bold), 12-hour with am/pm.
- **Main** (y 84–536): the page content.
- **Footer** (y 548–584): "Updated <time.iso clock> · <age>" (age in red after
  20 minutes) and the forecast location name.

### 4.1 Photo credit and location caption

Each background photo carries a **credit** (copyright holder) and a
**location** (§6.3). They are shown as one small caption in the **footer band,
centred horizontally**, in the gap between "Updated …" on the left and
"Forecast: …" on the right. That gap is empty on all four pages, and the tabs
are in the header, so the caption collides with nothing.

| Property | Value |
|---|---|
| Position | Horizontally centred on x = 512; vertically centred in the footer band y 548–584 (same line as the footer text) |
| Size | **15 px**, regular weight, single line |
| Max width | **460 px** (x 282–742). Longer text is cut with an ellipsis (`LV_LABEL_LONG_DOT` in LVGL; `text-overflow: ellipsis` in the preview) |
| Colour | White at **82 %** (`rgba(255,255,255,0.82)`) |
| Shadow | Subtle: 1 px down, 3 px blur, black at 90 %, plus a soft 10 px halo at 60 % (preview `text-shadow`; LVGL: a second label offset by 1 px in black at ~70 %, or the glyph shadow used for the other text) |
| Format | `📍 Location · © Credit (Licence)`, e.g. `📍 Flinders Ranges, SA · © Jane Smith (CC BY 4.0)` |
| Pin | A small map-pin glyph, 11×14 px, same colour. The text fonts have no emoji, so draw it as a tiny image or add one symbol to the 15 px font; if neither is done, leave the pin out and show the text only |
| Parts left out | No location: no pin, just `© Credit (Licence)`. No licence: no brackets. No credit (and no default credit): location only. Nothing known: no caption |
| © sign | If the credit already starts with `©`, `(c)` or `Copyright`, it is not prefixed again |
| Change | The caption belongs to the photo: it **crossfades with the image** (same 1.2 s), on the same two layers |

The caption is not touchable and never changes the footer layout.

### Typography

One family throughout (Inter or the closest LVGL font you build; Montserrat is
LVGL's built-in fallback). Sizes used: 150 / 64 / 54 / 48 / 38 / 32 / 30 / 24 /
22 / 20 / 19 / 17 / 15 px (15 px for the photo caption, §4.1). Build only these sizes into the font converter
(`lv_font_conv`), digits and the symbols ° % · – ↑ ↓ → for the large sizes.

### Barometer: whole hectopascals

Pressure is always shown as a **whole number of hPa** (`1014 hPa`, never
`1013.6`), and the number and unit never wrap (`white-space: nowrap` in the
preview; in LVGL use `LV_LABEL_LONG_CLIP` on a label wide enough for
`1050 hPa ↑`). A `units.pressure` of `mbar` is displayed as `hPa` (same value).
The 3-hour trend shows as an arrow: ↑ rising (> +0.5), ↓ falling (< −0.5),
→ steady. The Pressure page may show the 3-hour change with one decimal.

If `current.barometer` is `null` the console shows `-- hPa`. It does **not**
invent a value (the 4.3″ firmware's "simulated" placeholders are not carried over).

### Units

Values are displayed in the units the source sends, with these conversions for
readability: rain in `cm` or `in` is shown in **mm**; rain rate likewise in mm/h.
Wind thresholds are evaluated in km/h after converting from `mph`, `m/s` or `kt`.

## 5. Pages

Four pages, in this order. Auto-rotation shows each for **12 s**. A touch on a
tab, a swipe, or a tap on the left/right third of the screen changes page and
pauses rotation; it resumes on **Now** after **2 minutes** without a touch.

### 5.1 Now

- Left (470 px): weather icon (120 px) + outside temperature, whole part 150 px
  and the decimal 64 px (`35` `.9°`). Under it the condition (32 px), then
  "Feels like X° · Dew point Y°" (22 px). Feels-like is the heat index when it is
  more than 0.5° above the temperature, otherwise wind chill.
- Right: four rows with 1 px dividers: Humidity %, Wind <compass> speed · gust,
  Pressure (whole hPa + trend arrow), Rain today (mm). Values 38 px bold, labels 20 px.
- Bottom band (21 px): today's high and low with times, tomorrow's précis and
  min–max, sunrise–sunset.

Condition text: "Raining" when `rainRate > 0`, otherwise today's forecast précis
without the full stop ("Mostly sunny"), otherwise the scene name.

### 5.2 Today

A 3×2 grid of open cells (top rule only): High (with time), Low (with time),
Strongest gust (speed, direction, time), Rain since midnight (with max rate),
Humidity range (min–max), Sun (sunrise, sunset, today's rain chance). Values
54 px bold.

### 5.3 Forecast

Five columns from `forecast.json` `days[0..4]`: day name ("Today" for the first),
icon from the précis, max (48 px), min (24 px), précis (two lines, 17 px), rain
chance (highlighted blue at 30 % or more) and the rain range. Today's missing
min/max falls back to `display.json` `today.outTempMin/Max`. With no forecast the page
says "No forecast available."

### 5.4 Pressure · Wind · Rain

Three columns:

- **Pressure:** whole hPa (64 px), trend word and arrow, change over 3 hours.
  Later: a 24-hour sparkline from a RAM ring buffer of the last 288 readings
  (5-minute samples), drawn as an `lv_chart` line with no axes.
- **Wind:** a 170 px compass rose with an arrow pointing where the wind is
  blowing **to** (`windDir + 180°`; `windDir` is where it comes from), speed and
  compass point, gust and today's maximum gust with its time.
- **Rain:** mm today (64 px), current and maximum rate, today's chance and range.

## 6. Weather-driven backgrounds (microSD)

### 6.1 Card layout

```text
/sdcard/
  bg/
    sunny/     *.jpg   clear or partly cloudy daytime
    cloudy/    *.jpg   overcast, fog, mostly cloudy
    rain/      *.jpg   raining now, or rain likely today
    storm/     *.jpg   thunder/storm forecast, or strong gusts
    night/     *.jpg   between sunset and sunrise
               *.json  credit + location for the image with the same name (§6.3)
  bg.json             optional: settings, e.g. a default credit (§6.3)
```

- Images: baseline JPEG, **1024×600** exactly (pre-scale on a computer; the
  firmware does no resizing), under ~300 KB each. Any number per folder.
- The firmware scans the five folders at boot and after the card is reinserted,
  and keeps the file names in PSRAM.
- Within a folder the next image is picked at random, never the same one twice
  in a row. A scene keeps its image for at least **20 minutes** so the screen is
  calm; a scene change switches immediately with a 1.2 s crossfade.
- **Fallbacks:** an empty folder falls back down the chain
  `storm → rain → cloudy → sunny`, and `night` falls back to a built-in dark
  gradient. A missing card means the built-in gradient for every scene; the
  console still works.
- Images are decoded with the P4 **hardware JPEG decoder** into a PSRAM buffer
  (1024×600×2 bytes RGB565 = 1.2 MB; keep two for the crossfade) and shown with
  `lv_image` from that buffer.

The repository ships no photographs for the card. The four sample scenes in
`preview/panel7/backgrounds/` (1280×720, generated for this project) are for the
preview; resize them to 1024×600 if you want to use them on a card.

### 6.2 Choosing the scene

Evaluated after every `display.json` poll (60 s) and every minute for the clock.
`precis` is today's `forecast.json` `days[0].precis`, lower-cased.

1. **storm** if the précis contains `thunder` or `storm`, or the gust
   (`current.windGust`, else `today.windGustMax`) is **≥ 50 km/h**.
2. **rain** if `current.rainRate > 0`, or the précis mentions `rain`, `shower` or
   `drizzle` and `rainChance ≥ 60`.
3. **cloudy** if the précis starts with `cloudy` or mentions `overcast`, `fog` or
   `mostly cloudy`.
4. otherwise **sunny**.
5. **Night override:** between `sun.set` and `sun.rise` (station local time; 20:00
   and 06:00 if the source gives no sun times) the scene is **night**, unless it
   is **storm** or it is **raining right now**.

Station local time comes from the SNTP clock and the POSIX `TZ` string set at
build time (for example `ACST-9:30ACDT,M10.1.0,M4.1.0/3`), not from the browser.

### 6.3 Photo credit and location

Every photo can carry a credit (who holds the copyright) and a location (where
it was taken). Both are shown in the small caption in §4.1.

**Primary: a JSON sidecar next to the image**, with the same base name:

```text
/sdcard/bg/storm/coast.jpg
/sdcard/bg/storm/coast.json
```

```json
{
  "credit": "© Jane Smith",
  "licence": "CC BY 4.0",
  "location": "Flinders Ranges, SA",
  "source_url": "https://example.com/photos/coast"
}
```

| Key | Required | Meaning |
|---|---|---|
| `credit` | yes, to show a credit | Copyright holder or photographer, with or without a leading `©` |
| `licence` | no | Licence name, shown in brackets after the credit, e.g. `CC BY 4.0`, `CC0`, `MIT` |
| `location` | no | Place name as you want it shown, e.g. `Flinders Ranges, SA` |
| `source_url` | no | Where the photo came from. Stored for reference only; not shown on the panel |

Unknown keys are ignored. Keep each sidecar under 1 KB; the firmware reads at
most 2 KB.

**Fallback: metadata inside the image**, used only for fields the sidecar does
not give (a missing or unreadable sidecar counts as giving nothing):

- Credit: EXIF `Copyright`, else EXIF `Artist`, else XMP `dc:rights`, else XMP `dc:creator`.
- Location: EXIF `ImageDescription`, else XMP `photoshop:City` and
  `photoshop:State` joined with ", ", else XMP `Iptc4xmpCore:Location`.
- **GPS is not reverse-geocoded on the device.** Coordinates are ignored.

**If no credit is found:** show nothing for the credit. Optionally set a default
in `/sdcard/bg.json`:

```json
{ "default_credit": "Your Name or Organisation" }
```

**Order of lookup** when an image is loaded: sidecar → EXIF/XMP for missing
fields → `default_credit`. The result is kept with the image, so it is read once
per image change, not on every redraw.

**Alternative: one manifest.** Instead of sidecars, a single
`/sdcard/bg/credits.json` could list every image:

```json
{
  "storm/coast.jpg": { "credit": "© Jane Smith", "licence": "CC BY 4.0", "location": "Flinders Ranges, SA" },
  "sunny/outback.jpg": { "credit": "Generated for weather-photo-panels", "licence": "MIT", "location": "Outback South Australia (sample)" }
}
```

This is one file to edit, but it is easy for the list and the files to drift
apart when photos are renamed, added or removed, and the whole file must be
parsed. **Sidecars are the chosen method**: each photo carries its own credit,
and copying a photo with its `.json` keeps them together.

**Rights and accuracy.** Only put photos on the card that you have the right to
use: your own photos, photos you have permission for, or photos under a licence
that allows it (for example CC BY, which requires the credit). Keep the credit
and location accurate and as the licence or photographer asks. Do not remove a
credit that a licence requires.

## 7. Data and networking

Same contract as the other panels: [`weather-sources/README.md`](../weather-sources/README.md).

| Document | Poll | On failure |
|---|---|---|
| `display.json` | 60 s | keep the last good reading; age turns red after 20 min |
| `forecast.json` | 30 min | keep the last good forecast |

- URLs come from `WEATHER_DISPLAY_URL` / `WEATHER_FORECAST_URL` in the gitignored
  `wifi_secret.h`. The 16 KB body limit of the 4.3″ firmware is raised to **32 KB**
  on the P4 (PSRAM is plentiful), so an 8-day forecast with extra keys fits.
- Wi-Fi goes through the C6 with ESP-Hosted / `esp_wifi_remote`; application code
  uses the normal `esp_wifi` and `esp_http_client` APIs.
- SNTP for the clock; the clock keeps running from the RTC between syncs.

## 8. Firmware structure

```text
firmware/
  main/                 shared: app_main, weather client, JSON parse, app model
  boards/jc1060p470/    sdkconfig.defaults, partitions.csv, board_jc1060p470.c (display, touch, backlight, SD)
  components/ui_landscape_1024/   (planned) the four pages, scrim, icons, fonts
  components/scene_bg/            (planned) SD scan, scene rules, JPEG decode, crossfade,
                                            photo credit + location (sidecar / EXIF / XMP)
```

- The scene rules in §6.2 are a pure function `scene_t scene_pick(const weather_t*, int minutes_local)`
  so they can be unit-tested on the host and kept in step with `preview/panel7/app.js`
  (`classify()`).
- LVGL draw buffers in PSRAM, double-buffered, full-frame DSI refresh; the
  background is a single `lv_image` so page changes only redraw the text layer.
- **Photo metadata (§6.3):** `scene_bg` loads the metadata when it loads an image,
  before the crossfade starts, and passes it to the UI with the new image. The
  sidecar is parsed with **cJSON** (ESP-IDF `json` component). Each image slot
  (two, for the crossfade) keeps:

  ```c
  typedef struct {
      char file[96];        /* e.g. "/sdcard/bg/storm/coast.jpg" */
      char credit[64];      /* "" if unknown */
      char licence[32];     /* "" if none */
      char location[64];    /* "" if unknown */
      char source_url[128]; /* kept for reference, not displayed */
      enum { META_NONE, META_SIDECAR, META_EXIF, META_DEFAULT } credit_from, location_from;
  } scene_bg_image_t;
  ```

  `esp_err_t scene_bg_load_meta(const char *jpg_path, scene_bg_image_t *out)`
  tries `<base>.json`, then EXIF/XMP (a small parser for the APP1 segments; no
  GPS lookup), then `default_credit` from `/sdcard/bg.json`. Strings are UTF-8
  and cut at a character boundary to fit. The UI builds the caption text (§4.1)
  into one label with `LV_LABEL_LONG_DOT`, max width 460 px, and fades its
  opacity with the image.
- Backlight: LEDC PWM. Optional dim level from 22:00 to 06:00 (default off for
  the console; the 10.1″ frame has a full blackout).

## 9. Bring-up checklist

- [ ] Flash the vendor demo once to confirm panel, touch and C6 firmware.
- [ ] Record pins (backlight, touch I²C + INT/RST, SDMMC) in the board README.
- [ ] `build.sh jc1060p470` produces an image with ESP-IDF 6.x.
- [ ] Solid colour → gradient scrim → one JPEG from SD at 1024×600.
- [ ] Wi-Fi via C6, `display.json` poll, Now page with live data.
- [ ] Remaining pages, rotation, touch navigation.
- [ ] Scene selection from live data; compare with the preview's "Auto" scene.
- [ ] Photo caption: sidecar credit + location shown bottom centre, ellipsis on
      long text, crossfades with the image; EXIF/XMP fallback; no caption (or the
      `default_credit`) when a photo has no credit; barometer still whole hPa.

## 10. Trying it in the browser

```sh
python3 preview/serve.py                                   # http://127.0.0.1:8765/7in
WEATHER_UPSTREAM=http://your-host python3 preview/serve.py # your own display.json
```

The bar above the panel forces a scene (Auto / Sunny / Cloudy / Rain / Storm /
Night) or a page. URL options: `/7in?scene=storm&view=forecast`
(`view` is `now`, `today`, `forecast` or `pwr`).

The preview's sample backgrounds each have a sidecar in
`preview/panel7/backgrounds/` (e.g. `stormy-coast.json`), and the caption is
drawn bottom centre, as in §4.1.

In the preview a page you pick stays until you choose Auto-rotate again; the
device returns to rotation after 2 minutes without a touch.
