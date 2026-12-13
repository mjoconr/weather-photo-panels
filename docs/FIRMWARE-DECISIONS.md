# Firmware development decisions

Recorded 2026-12-05. This is the working ADR for the device firmware that
follows the Mac preview in `preview/console/` and the `display.json` / `forecast.json`
contract.

## Decision

Use **ESP-IDF + LVGL 9 + `esp_lvgl_port`**, in C, with a **board-abstraction
layer** and **vertical-slice delivery**.

```text
              ┌─ board_jc4827w543 (ESP32-S3)
main ─ board_api ─ board_jc1060p470 (ESP32-P4 + C6)
              └─ board_jc8012p4a1 (ESP32-P4 + C6)

weather_client ─► app_model ─► ui (LVGL)
```

- **ESP-IDF** is the runtime/build framework.
- **LVGL 9.x** is the UI toolkit; pin the version in `idf_component.yml`.
- **`esp_lvgl_port`** owns display/touch integration, tick and the LVGL lock.
- **C17**; no Arduino product code, no MicroPython.
- **Arduino vendor demos** are for one-time bring-up verification only.
- **Brookesia** is optional later on the photo frame; it is not the weather
  console base.
- **No visual UI designer as source of truth**; generated code ages badly for a
  data-driven six-page UI.

## Versions

| Board | ESP-IDF | LVGL | Notes |
|---|---|---|---|
| `jc4827w543` (4.3″ S3) | 5.5.4 | 9.x | 4 MB flash, 8 MB PSRAM, 480×272 |
| `jc1060p470` (7″ P4) | 6.x for P4 v3.x | 9.x | 16 MB flash, 32 MB PSRAM, 1024×600 |
| `jc8012p4a1` (10.1″ P4) | 6.x for P4 v3.x | 9.x | 16 MB flash, 32 MB PSRAM, 1280×800 |

Python **3.12** for the IDF environment. Python 3.15 is ahead of the tested
range and should not be used for IDF.

## Why not the alternatives

| Alternative | Why not |
|---|---|
| Arduino + LVGL | Fast first flash, poor fit for P4, multi-board builds, OTA and tests. |
| MicroPython | UI performance, memory control and P4 support. |
| ESP-Brookesia as base | Phone-style app framework, heavy for a fixed weather console. |
| SquareLine Studio | Useful for exploration, but generated code should not own a data-driven UI. |
| Separate stack per panel | Duplicated logic; the data contract and pages should be shared. |

## Repository shape

```text
firmware/
  CMakeLists.txt
  partitions.csv                # common/default; board dirs override
  sdkconfig.defaults
  main/
    app_main.c
  boards/<board>/               # sdkconfig.defaults + partitions.csv
  components/                   # added as the slices land
    app_model/
    weather_client/
    ui/
    board_api/
    board_<board>/
  scripts/
    build.sh
    flash.sh
  tools/
    make_flash_bundle.py
  test/
```

Keep the Mac preview at the repository root. Do not couple `app_model` or
`weather_client` to a board header.

## Data flow

```text
weather.example.com/display.json ─┐
weather.example.com/forecast.json ─┼─► weather_client ─► app_model ─► ui
BME280 (local I²C) ────────────┘
```

- Conditions every 60 s; forecast every 30 min; retry with backoff.
- Keep the last good snapshot; show a stale badge.
- Units follow the station: °C, km/h, cm; forecast rain is mm, convert to cm.
- SNTP + Australia/Adelaide time zone; test DST.
- Wi-Fi credentials via `menuconfig`/NVS for v1; no secrets in git.
- No HTML/JS on the device; JSON is the contract.

## UI and memory

- 4.3″: 480×272, RGB565, two PSRAM draw buffers (~510 KB total), `esp_lvgl_port`.
- 7″/10.1″: MIPI-DSI; two PSRAM buffers; same app/model, different UI module.
- Use a small subset of Montserrat and a compact icon set; 4 MB flash is tight.
- Keep page layout modules per resolution; share widgets/styles/model.
- UI updates only under the LVGL lock; network work never blocks the UI task.

## Build and flash

- **Primary path: local on the Mac.** The operator is at the Mac when the
  board is connected; this session builds and flashes there.
- `firmware/scripts/build.sh <board>` sources the matching IDF and writes a
  self-contained flash bundle under `~/build/artifacts/weather/<board>/`.
- `firmware/scripts/flash.sh --board <board> --port /dev/cu.*` verifies the
  manifest/checksums and flashes with `esptool.py`.
- `docs/BUILD-MCP-HANDOFF.md` is **optional** for VM-based agents that need to
  ask the Mac-side `build-mcp` to expose `weather_build` / `weather_flash`.
- No VM USB passthrough; no bin courier.
- 4.3″: one factory app, **no OTA**. P4 boards: OTA later.

## Development method

1. **Contract-first:** freeze `display.json`/`forecast.json`; test live and
   malformed fixtures.
2. **Vertical slices:** one screen end-to-end at a time.
3. **Hardware-in-the-loop:** vendor demo first, then the board backend.
4. **Mac preview is the visual spec**; port behavior, not HTML.
5. **Optional LVGL SDL simulator** in `sim/` sharing `app_model`/`ui` with mock
   JSON, for layout work before hardware.
6. **CI:** GitHub Actions with ESP-IDF Docker, build matrix for S3/P4,
   `idf.py size`; no hardware.
7. **Tests:** Unity on target for parse/model; `pytest` for the JSON contract;
   hardware checklist for touch, rotation, offline, BME280-absent.
8. **Small commits:** commit `sdkconfig.defaults` and board defaults; ignore
   `build/`, `sdkconfig`, `managed_components/`, `dependencies.lock`.

## First 4.3 bring-up order

1. Identify panel/touch; flash a vendor demo only to prove display, touch and
   PSRAM; record the actual chip.
2. Build the skeleton (`firmware/`); verify boot/log, flash and serial monitor.
3. Add the board backend and a “Hello” LVGL screen.
4. Wi-Fi + SNTP + GET `display.json` → parse → draw **Now**.
5. Add Today, Forecast, Pressure, Wind/Rain, touch/drag/rotation.
6. BME280 + sea-level pressure; offline and simulated fallback.
7. CI/host tests, then the 7″/10.1″ ports.

## Open items

- 4.3 panel/touch chip and RGB timing; confirm on delivery.
- Whether to use the LVGL SDL simulator from day one or after the first board
  slice. Default: scaffold it, use it for layout only.
- P4 v3.x IDF profile per board; confirm chip revision.
- OTA policy for the 16 MB boards; not before the photo-frame work.
