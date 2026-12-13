# JC8012P4A1C_I_W_Y — 10.1″ ESP32-P4 board: findings, fit, and needs

Recorded 2026-12-02. This is a working note for the **10.1″ ESP32-P4 + ESP32-C6**
board, intended as the **photo frame**. The existing 480×272 JC4827W543 console
in this repository is the **weather** device; the 10.1″ does not need to replace
it. A small weather overlay on the photo frame is optional, not the primary job.
Live weather for either device stays at `http://weather.example.com/display.json`
(schema 1, RSS fallback). The one missing piece is **forecast** data.

**Provenance:** all hardware and demo facts below were read from the vendor pack
that was downloaded and extracted into this repository:

- `docs/JC8012P4A1C_I_W_Y.zip` (416 MB)
- `docs/JC8012P4A1C_I_W_Y/` (1.1 GB, 16,698 files)
- Source link: `https://pan.jczn1688.com/directlink/1/HM1%20display/JC8012P4A1C_I_W_Y.zip`
  (that URL serves a JS download page; the zip was reassembled from its
  `/api/manifest/HMI%20display/JC8012P4A1C_I_W_Y.zip` shard list — 9 shards,
  421,427,604 bytes, verified against the manifest)
- Model string: **JC8012P4A1C_I_W_Y** (capacitive touch, no battery).
  `JC8012P4A1C_I_W_Y1` is the variant with battery.

Nothing here has been built, flashed, or measured on hardware. It is a reading of
the vendor spec, schematic, and source examples.

---

## 1. Confirmed hardware

| Item | Value | Source in pack |
|---|---|---|
| MCU | ESP32-P4, dual-core RISC-V, up to **400 MHz**, AI extensions, 768 KB HP L2MEM, 32 KB LP SRAM, 128 KB HP ROM | `2-Specification/…v1.1(2).pdf`, P4 datasheet |
| Memory | **32 MB PSRAM**, **16 MB flash**; 200 MHz PSRAM, XIP from PSRAM | spec PDF, `sdkconfig.defaults` |
| Display | **10.1″ IPS, 800×1280 native, JD9365, 2-lane MIPI-DSI**, 16.7 M colours | spec PDF, `esp_lcd_jd9365`, BSP |
| Panel orientation | Native portrait 800×1280; vendor demo rotates **90° to 1280×800 landscape** | `lvgl_sw_rotation/main/main.c` |
| Physical size | Module **242.8 × 158.7 mm**, active area **216.58 × 135.36 mm**, ~**550 g**, ~150 PPI | spec PDF |
| Touch | **GSL3680 capacitive**, I²C, RST GPIO22, INT GPIO21 | `pins_config.h`, BSP, `esp_lcd_touch_gsl3680` |
| Wireless | **ESP32-C6** over SDIO using **ESP-Hosted 2.11.7 + esp_wifi_remote 1.2.x**; Wi-Fi 6 2.4 GHz, BLE 5 | `main/idf_component.yml`, sdkconfig (`CONFIG_SLAVE_IDF_TARGET_ESP32C6=y`) |
| Storage | microSD, **4-bit SDMMC**, FATFS long filenames | BSP header, `sdkconfig.defaults` |
| Audio | **ES8311** codec, mic, speaker amp on GPIO20; I²S on GPIO9–13 | BSP, Xiaozhi board config |
| Camera | **OV02C10**, 1080p30 RAW10, 2-lane MIPI-CSI, SCCB on I²C 7/8 | `video_lcd_display` config, OV02C10 datasheet |
| Power | **5 V, ~700 mA**; **IP5306** charger/boost + Li-ion connector | spec PDF, schematic |
| RTC | RTC-domain/backup circuit in schematic; no separate RTC IC confirmed | `5-Schematic/JC8012P4A1.pdf` |
| Colour depth | RGB565 default; **RGB888 supported** (Xiaozhi board config) | BSP, Xiaozhi `config.h` |
| Expansion | Reserved IO header; TF slot; USB-C UART + high-speed USB | spec PDF, schematic, demos |

### Pin / bus map

| Function | GPIO |
|---|---|
| LCD reset | 27 |
| LCD backlight (PWM) | 23 |
| Touch I²C SDA / SCL | 7 / 8 |
| Touch reset / interrupt | 22 / 21 |
| SDMMC D0–D3 | 39, 40, 41, 42 |
| SDMMC CMD / CLK | 44 / 43 |
| Audio MCLK / BCLK / WS / DIN / DOUT | 13 / 12 / 10 / 11 / 9 |
| Speaker PA enable | 20 |
| Camera SCCB SDA / SCL | 7 / 8 (shared) |
| Camera reset / power-down | not used (`-1`) in the video demo |

I²C bus 7/8 is shared by touch, ES8311, camera SCCB, and (per schematic labels)
the RTC nets. A BME280 at 0x76/0x77 can share it if the addresses are free.

### Variants and revisions to confirm on arrival

- **Chip revision:** pack has an `IDF_5.5.4` tree and a separate
  `P4V3X_demo/IDF_6.0.2` tree. Boards with P4 **rev v3.x** must use the latter.
  Check the boot log (`chip revision`) or `esptool` before choosing a tree.
- **Panel revision:** separate `New_Panel` and `Old_Panel` demo trees. Use the
  one matching the delivered panel; wrong choice affects init/colours.
- **Camera sensor:** the video demo config is **OV02C10**; the Brookesia phone
  `sdkconfig.defaults` references **SC2336**. Confirm the fitted sensor.
- **SKU:** `_I_W_Y` = no battery; `_Y1` = with battery. The pack is `_I_W_Y`, but
  the board has the battery connector and IP5306 circuit.

---

## 2. What the vendor pack contains

Main tree: `1-Demo/IDF_5.5.4/JC8012P4A1C_I_W_Y_New_Panel/`

- `lvgl_demo_v8`, `lvgl_demo_v9` — LVGL demos over MIPI-DSI.
- `lvgl_sw_rotation` — **800×1280 → 1280×800 landscape** via
  `lv_disp_set_rotation(disp, LV_DISP_ROTATION_90)`, with touch mirror fix.
  Uses PSRAM/DMA buffers and `sw_rotate = true`.
- `esp_draw_bit` — touch-draw test.
- `esp_brookesia_phone` — phone-style app framework with working apps:
  **image display**, **video player**, camera, music, settings, calculator, 2048.
- `video_lcd_display` — OV02C10 camera → PPA scale → LCD preview.
- `usb_extend_screen` — board as a USB secondary display. Vendor notes it does
  not support portrait and will not full-screen on this product; it is not a
  standalone frame.
- `xiaozhi-esp32-main` — Xiaozhi AI **v2.2.6**, with board folders
  `guition-jc8012p4a1`, `guition-jc8012p4a1-new`, `guition-jc1060p470*`.
- `common_components/` — `esp_lcd_jd9365`, `esp_lcd_touch_gsl3680`,
  `esp_cam_sensor`, `esp32_p4_function_ev_board`, Espressif Brookesia.

Other top-level items:

- `1-Demo/P4V3X_demo/` — Arduino and **IDF 6.0.2** examples for P4 rev v3.x.
- `1-Demo/arduino-examples/` — LVGL v8/v9 and software-rotation sketches for
  Arduino IDE (manual says IDE 2.3.4+, board **ESP32P4 Dev Module**).
- `1-Demo/MJPEG/video1.mjpeg` + `video1.wav` — sample media for the Brookesia
  video player (`.mjpeg` from SD root).
- `2-Specification/`, `3-Structure_Diagram/`, `4-Driver_IC_Data_Sheet/`,
  `5-Schematic/`, `6-User_Manual/`, `7-Character&Picture_Molding_Tool/`,
  `8-Burn operation/` (factory bins + Flash Download Tool).
- Build flow for IDF demos: `idf.py set-target esp32p4`, `idf.py menuconfig`,
  `idf.py build flash monitor`.

### Photo-frame evidence in the vendor code

- `esp_brookesia_phone/components/apps/image_display/ImageDisplay.cpp`:
  - hardware **JPEG decoder** (`jpeg_new_decoder_engine`,
    `jpeg_decoder_process` → RGB565, BGR order);
  - full-screen `800×1280` LVGL canvas;
  - reads **`.jpg` from SPIFFS** at `BSP_SPIFFS_MOUNT_POINT "/image"`;
  - auto-advances every **2 s**; swipe left/right; **no scaling/cropping**.
- `video_player` + `esp_lvgl_simple_player.c`: hardware JPEG decode for
  **`.mjpeg` from the SD card root**, with WAV audio.
- This proves the display/decode path works, but the image app needs adapting for
  SD storage, landscape, large photos, and a sane slideshow interval.

---

## 3. Fit for a photo frame (optional weather overlay)

**Verdict: good fit.** The board supplies the expensive parts — big IPS panel,
32 MB PSRAM, hardware JPEG decode, PPA scale/rotate, SD, Wi-Fi via C6, audio,
camera, RTC backup, battery charger. The 4.3″ console remains the weather
device, so the 10.1″ can be judged mainly on photo-frame quality, storage, and
always-on behaviour.

### Reusable from this repository (only if a weather overlay is wanted)

- `weather-sources/weewx/display.json.tmpl` and `weather-sources/weewx/skin.conf` — same `schema: 1` contract:
  `station`, `time`, `units`, `current`, `today`, `sun`.
- Data behaviour in `preview/console/app.js`:
  - wind joins rotation at ≥30 km/h sustained or ≥40 km/h gust;
  - rain joins at any falling rain or ≥0.01 cm today;
  - 8 s page rotation, 20 s manual hold, 60 s poll;
  - heat index / wind chill shown when ≥1° different;
  - barometer trend thresholds (steady <0.7 hPa, fast ≥2.5);
  - unit conversions (km/h, mph, m/s, kt; cm, mm, in; hPa/inHg; °C/°F);
  - simulated indoor values and “simulated” labels.
- `preview/serve.py` `/api/conditions` normalisation and display.json → rss.xml fallback.
- README’s indoor-sensor plan: BME280, sea-level reduction (~26 hPa at 220 m).

### New work required

1. **Photo engine** — SD scan, JPEG decode, PPA scale/crop to 1280×800,
   double-buffered draw, slideshow timing, optional cross-fade. This is the
   core of the product and should be built first.
2. **Photo-frame UI at the chosen orientation** — start with landscape
   1280×800; gallery/slideshow shell, time, controls, settings. Base the display
   bring-up on `lvgl_sw_rotation` (proven rotation + touch mirror).
3. **Weather overlay (optional)** — time, outside/inside temperature, humidity,
   short status over a dark scrim. Do not port the full 4.3″ dashboard unless
   wanted; the 4.3″ already covers weather detail.
4. **Backlight control** — LEDC PWM on GPIO23, scheduled dimming/night mode.
5. **BME280 (only if the overlay shows inside readings)** — indoor temperature/
   humidity/pressure on I²C 7/8; sea-level pressure correction.
6. **Forecast feed (open issue)** — `display.json` has no forecast. Recommended:
   a separate `forecast.json` on `weather.example.com` generated from Open-Meteo,
   consumed by both devices. See “Forecast gap” below for the tested source and
   proposed shape.
7. **UI shell** — custom appliance UI (recommended) or a Brookesia app.

### Proposed modes

- **Ambient photo frame** (default): full-bleed photo, minimal time/temperature
  strip, slow cross-fade. This is the primary product.
- **Slideshow / gallery**: swipe/tap for next/previous, pause, folder selection,
  optional shuffle.
- **Weather detail (optional)**: lightweight Now/today overlay or a single
  weather page; the full multi-page console stays on the 4.3″.

### Orientation (deferred)

- **Landscape 1280×800** matches the module's physical shape (242.8 × 158.7 mm)
  and camera/scenery photos, and leaves room for a weather strip. It costs a
  90° software rotation, which the vendor `lvgl_sw_rotation` demo already proves.
- **Portrait 800×1280** matches phone photos and many family portraits, uses the
  panel's native orientation with no rotation, and makes the object a tall
  158.7 × 242.8 mm frame. The UI must be re-authored for it.

Recommendation: keep the photo engine orientation-agnostic and bring up in
landscape first, then decide from the actual photo library (count portrait vs
landscape) and the wall space. One build-time orientation constant is enough;
don't maintain two full UIs.

### Forecast gap (the real open issue)

**Hand-off spec for the Docker/WeeWX agent:** `docs/BOM-FORECAST-HANDOFF.md`.

Checked live on 2026-12-02:

- `http://weather.example.com/display.json` returns schema 1 and contains
  `station`, `time`, `units`, `current`, `today`, `sun` only — **no forecast**.
- `http://weather.example.com/rss.xml` has current plus daily/monthly/yearly
  summaries — **no forecast**.
- The home page links only `rss.xml`, `celestial.html`, `statistics.html`; there
  is no forecast page.

So forecast data has to be added somewhere. Options, cheapest first:

1. **`forecast.json` next to `display.json`** (recommended). A cron/systemd
   timer on the WeeWX host fetches Open-Meteo every 30–60 minutes and writes the
   file atomically into `HTML_ROOT`. WeeWX keeps writing `display.json`
   untouched. Both the 4.3″ and the 10.1″ fetch the same two small files. No
   WeeWX extension and no template risk.
2. **Fold into `display.json`** (single-file purist). Either post-process after
   each WeeWX report (race-prone) or use a Cheetah `#include` of a generated
   fragment (fails if the fragment is missing). More moving parts; `preview/serve.py`
   would need updating if the schema version changes.
3. **Panel-side** — the 10.1″ fetches Open-Meteo directly (HTTPS + certificate
   bundle, SNTP). No server work, but a second source and duplicate logic if the
   4.3″ ever wants the forecast.
4. **WeeWX extension** — yes, WeeWX can fetch forecasts, but only via an
   extension; the core has no forecast. See the options below.

#### Can WeeWX fetch forecasts itself?

- **`weewx-forecast` 5.4** (maintained, WeeWX 4/5) is the closest thing to a
  standard answer. It runs a forecast engine on its own thread, stores all
  sources in one normalized database, adds `$forecast` template tags, and ships
  four ready-made Cheetah layouts. Sources: NWS (US only), Zambretti (no
  network, pressure trend), XTide, Weather Underground, OpenWeatherMap, UK Met
  Office, Aeris, World Weather Online, and Pirate Weather. **It does not
  support Open-Meteo or BOM**, so for Lyndoch you would use **OpenWeatherMap** or
  **Pirate Weather** (free API key), or Zambretti as a no-key fallback.
  Install on WeeWX 5 with `weectl extension install weewx-forecast.zip`, then
  restart and edit the generated `[Forecast]` section. Template usage looks like
  `$forecast.weather_periods('OWM')` or `$forecast.weather_summary('OWM')`.
- **`weewx-DWD`** supports Open-Meteo (free, no key) and can write
  `forecast.json`; install on WeeWX 5 with `weectl extension install`. It is
  heavier and German-oriented, but global coordinates and Open-Meteo models are
  supported.
- **BOM official data** is available through BOM FTP XML and the older
  `aussearch` / `ausservices` / responsive-skin ecosystem. It gives official
  Australian town forecasts, but the ecosystem is older and BOM has been
  changing its open-data delivery; verify the current feed before relying on it.
- **A small custom script** (the separate `forecast.json` option above) is the
  simplest and most controllable, but it does not give you `$forecast` tags in
  WeeWX templates.

Recommendation for this station: if the forecast should live in WeeWX and be
available to `display.json.tmpl`, install **`weewx-forecast`** and use **Pirate
Weather** or **OpenWeatherMap**. If an API key is unwanted, use
**`weewx-DWD` + Open-Meteo** or the separate `forecast.json` script.

#### BOM official data — tested

BOM does publish non-HTML products on anonymous FTP:
`ftp://ftp.bom.gov.au/anon/gen/fwo/`. Both `.txt` and `.xml` exist. Tested on
2026-12-03:

- **`IDS10044.xml`** — South Australia public forecast, XML v1.7. Issued
  09:40 CDT, next routine issue 15:30. It contains
  `<area aac="SA_PT037" description="Nuriootpa" type="location">` — the Barossa
  town nearest Lyndoch — with **7 daily `<forecast-period>` entries**.
- Each period carries `forecast_icon_code`, `air_temperature_minimum`,
  `air_temperature_maximum`, `precis` text, `probability_of_precipitation`, and
  sometimes `precipitation_range`.
- The `.txt` products are fixed-width and brittle: `IDS10033.txt` is the SA
  state forecast, `IDS10034.txt` is Adelaide, `IDS10035/10036` are marine,
  `IDS10070` is fire weather. Prefer the XML.
- Tested sample: Nuriootpa 3 Dec max 29° “Sunny” PoP 0%; 4 Dec min 11 max 26
  “Cloud clearing” PoP 5%; 6 Dec max 39° “Mostly sunny” PoP 20%.
- **No API key.** The catch: BOM's HTTP(S) paths block automated clients
  (`www.bom.gov.au/fwo/...` returns 403; `ftp.bom.gov.au` over HTTP times out).
  The fetcher must use **FTP** (`ftplib` / `urllib` FTP). Cache 30–60 minutes,
  attribute the Bureau, and check BOM's copyright terms for personal vs
  commercial use.

This makes BOM a strong option for an Australian station, but it needs a small
dedicated parser: `weewx-forecast` does not support BOM, the BOM app API is
undocumented, and the older `aussearch`/`ausservices` ecosystem is not a good
fit for a minimal `display.json`. The practical route is the same separate
`forecast.json` script described above, sourcing `IDS10044.xml` instead of
Open-Meteo.

**Proposed flow (BOM route):**

```
BOM FTP IDS10044.xml
        |
        v
fetch_bom_forecast.py  (WeeWX host, systemd timer every 30-60 min)
        |
        v
HTML_ROOT/forecast.json   (atomic write)
        |
        +--> 4.3" console: GET display.json + forecast.json
        +--> 10.1" frame:  GET display.json + forecast.json
```

`forecast.json` is the transport. Making it *visible* is separate UI work:
`preview/console/app.js` has no forecast page yet, and the 10.1″ LVGL app would need a
forecast strip/page. Keeping it out of `display.json` avoids racing WeeWX's
5-minute report generator; if a single file is ever required, the WeeWX skin can
include the forecast later via a search-list extension.

Tested source: `https://api.open-meteo.com/v1/forecast` for the station
coordinates returned 7 daily values for max/min temperature, WMO weather code,
rain (mm), rain chance, max gust (km/h), sunrise/sunset, timezone
`Australia/Adelaide`, with no API key. The `/v1/bom` (BOM ACCESS-G) endpoint
returned the daily keys but **all null** in the test: Open-Meteo now documents
that BOM suspended open-data delivery and **ACCESS-G has had no updates since
2025-06-26**, so `/v1/bom` is not a live source. The standard endpoint still
works, but it is not BOM's ACCESS-G model.

Proposed optional block (keeps schema 1; additive field):

```json
"forecast": {
  "source": "open-meteo",
  "generated": "2026-12-02T21:35:00+10:30",
  "timezone": "Australia/Adelaide",
  "attribution": "Weather data by Open-Meteo.com (CC BY 4.0)",
  "units": {"temp": "°C", "rain": "cm", "wind": "km/h"},
  "days": [
    {
      "date": "2026-12-03",
      "code": 2,
      "summary": "Partly cloudy",
      "tempMax": 25.3,
      "tempMin": 13.8,
      "rain": 0.0,
      "rainChance": 0,
      "gustMax": 42.8,
      "sunrise": "05:54",
      "sunset": "20:14"
    }
  ]
}
```

Notes: Open-Meteo rain is **mm**; `display.json` rain is **cm**, so divide by 10.
Map WMO codes to text/icons (0 clear, 1–3 cloud, 45 fog, 51–67 drizzle/rain,
71–77 snow, 80–82 showers, 95–99 thunder). Include the Open-Meteo attribution
(CC BY 4.0) on the frame or in the JSON.

### What not to expect

- **Weeks of battery runtime** — ~3.5 W panel; mains-powered frame.
- **Xiaozhi and a custom photo frame at the same time** without integration
  work; Xiaozhi is a complete product UI.
- **USB extend screen as a standalone frame** — it needs a host and does not
  support portrait/full-screen here.
- **A weather replacement** — the 4.3″ console keeps that role; this device
  should not need the full weather page set.

---

## 4. Needs / decisions before building

### Decisions

- [x] **Device roles:** the 4.3″ JC4827W543 is the **weather** console; the
      10.1″ P4 board is the **photo frame**. A small weather overlay on the
      10.1″ is optional.
- [x] **Weather source:** `http://weather.example.com/display.json` (schema 1), with
      `rss.xml` fallback. Live check confirms neither contains a forecast.
- [ ] **Weather overlay on the 10.1″:** none, time/temperature strip, or a
      lightweight weather page?
- [ ] **Orientation:** deferred. Bring up landscape 1280×800 first; decide from
      portrait-vs-landscape photo counts and wall space.
- [ ] **Photo source:** SD card only, network sync (Mac/NAS/HTTP), or camera?
- [ ] **Forecast:** choose the route — BOM `IDS10044.xml` (official, FTP,
      Nuriootpa), `weewx-forecast` + OWM/Pirate Weather (WeeWX-native tags),
      `weewx-DWD` + Open-Meteo, or omit. See the forecast gap section.
- [ ] **UI base:** custom LVGL app (recommended) vs Brookesia app framework?
- [ ] **Voice/AI:** include Xiaozhi, or keep it out of v1?

### Hardware / parts

- [ ] BME280 (or equivalent) **only if** the overlay shows inside T/H/P; wire to
      I²C 7/8, 3V3.
- [ ] microSD card sized for the photo library; FAT32 (as supported by the
      pack's FATFS configuration).
- [ ] 5 V mains supply capable of ≥1 A (board draws ~700 mA).
- [ ] Optional Li-ion cell + enclosure; confirm `_Y` vs `_Y1` variant.
- [ ] Enclosure/bezel and wall mount; confirm panel brightness in the intended
      room before committing.

### Verification on arrival

- [ ] Read the boot log: **P4 chip revision** (v1.3 vs v3.x) and pick the
      matching IDF tree.
- [ ] Confirm **New vs Old panel**; flash `lvgl_sw_rotation` and check colours,
      orientation, and touch direction.
- [ ] Confirm **touch controller is GSL3680** and multi-touch behaviour.
- [ ] Confirm **camera sensor** (OV02C10 vs SC2336).
- [ ] Measure slideshow latency and photo quality using `ImageDisplay`/video
      player before writing the custom engine.
- [ ] Measure real power draw and backlight brightness.

### Repository hygiene

- [ ] The 416 MB zip + 1.1 GB extracted tree are **untracked**. Do not commit
      them. Add `docs/JC8012P4A1C_I_W_Y/` and `docs/JC8012P4A1C_I_W_Y.zip` to
      `.gitignore`, or move the pack outside the repo.
- [ ] `README.md` has pre-existing uncommitted changes; leave them alone.
- [ ] Keep this note at `docs/JC8012P4A1C_I_W_Y-NOTES.md` (outside the extracted
      tree) so it survives if the vendor pack is moved.

---

## 5. Suggested build order

1. **Bring-up (hours)** — flash `lvgl_sw_rotation`, then Brookesia image/video
   demos; verify landscape, touch, photo quality, slideshow latency.
2. **Photo engine (days)** — SD scan → JPEG decode → PPA scale/crop → LVGL
   canvas → slideshow. Use `ImageDisplay.cpp` and `esp_lvgl_simple_player.c` as
   references, not as-is; add SD storage and proper scaling.
3. **Frame UI (days)** — full-screen slideshow, cross-fade, swipe/pause,
   folder/shuffle settings, clock and backlight schedule.
4. **Forecast feed (hours–days, if wanted)** — timer script writes
   `forecast.json` next to `display.json`; source **BOM `IDS10044.xml`**
   (official, Nuriootpa) or Open-Meteo; validate units (BOM gives °C and often
   no rain amount, only probability) and attribution; add it to `preview/serve.py` for
   Mac preview.
5. **Optional weather overlay (days)** — C6 Wi-Fi, GET
   `http://weather.example.com/display.json` and `forecast.json`, draw a compact
   time/temperature strip; add BME280 only if inside readings are wanted.
6. **Productise** — enclosure, power, boot behaviour, watchdog/reconnect,
   update strategy, optional voice.

Rough effort, part-time: bring-up a few days; photo engine + frame UI
**1–2 weeks**; forecast feed **~1 day**; optional weather overlay **2–4 days**;
polish/enclosure **1–2 weeks**. These are estimates, not commitments.

---

## 6. Open questions for Mike

1. Is the board already ordered, and which SKU/variant (battery, speaker)?
2. Wall location and viewing distance? (Sets photo crop, font sizes, and
   brightness target.)
3. Where will photos live: SD card, the Mac, or a NAS/share?
4. Does the 10.1″ frame need **any** weather at all — time/temperature strip,
   a weather page, or none? (The 4.3″ covers the full weather role.)
5. Roughly what mix of **portrait vs landscape photos** will it show? That
   decides orientation better than any hardware argument.
6. Is a **forecast** wanted on the 10.1″? If yes, approve the separate
   `forecast.json` + Open-Meteo approach, or choose panel-side.
7. Custom LVGL appliance vs Brookesia app shell — any preference?
8. Is voice/Xiaozhi interesting for v1, or defer?

---

## 7. Quick reference paths

- Spec: `docs/JC8012P4A1C_I_W_Y/2-Specification/JC8012P4A1C_I_W Specifications-EN-v1.1(2).pdf`
- Schematic: `docs/JC8012P4A1C_I_W_Y/5-Schematic/JC8012P4A1.pdf`
- Pin map: `docs/JC8012P4A1C_I_W_Y/1-Demo/IDF_5.5.4/JC8012P4A1C_I_W_Y_New_Panel/common_components/esp32_p4_function_ev_board/include/bsp/esp32_p4_function_ev_board.h`
- Rotation demo: `docs/JC8012P4A1C_I_W_Y/1-Demo/IDF_5.5.4/JC8012P4A1C_I_W_Y_New_Panel/lvgl_sw_rotation/main/main.c`
- Photo app: `docs/JC8012P4A1C_I_W_Y/1-Demo/IDF_5.5.4/JC8012P4A1C_I_W_Y_New_Panel/esp_brookesia_phone/components/apps/image_display/ImageDisplay.cpp`
- Video app: `docs/JC8012P4A1C_I_W_Y/1-Demo/IDF_5.5.4/JC8012P4A1C_I_W_Y_New_Panel/esp_brookesia_phone/components/apps/video_player/`
- Camera demo: `docs/JC8012P4A1C_I_W_Y/1-Demo/IDF_5.5.4/JC8012P4A1C_I_W_Y_New_Panel/video_lcd_display/`
- Xiaozhi board config: `docs/JC8012P4A1C_I_W_Y/1-Demo/IDF_5.5.4/JC8012P4A1C_I_W_Y_New_Panel/xiaozhi-esp32-main/main/boards/guition-jc8012p4a1/config.h`
- Existing console data contract: `weather-sources/weewx/display.json.tmpl`, `preview/serve.py`, `preview/console/app.js`
