# Firmware

ESP-IDF + LVGL 9 firmware for the Guition weather consoles and photo frame. This
is **one ESP-IDF project** (`firmware/`) with a per-board configuration folder, not
one project per board. Today only the 4.3″ board has an application.

```text
firmware/
  CMakeLists.txt        ESP-IDF project (project name: weather_panel)
  sdkconfig.defaults    settings shared by every board
  boards/
    jc4827w543/         4.3″ ESP32-S3: partition table + sdkconfig.defaults   (implemented)
    jc1060p470/         7″ ESP32-P4: partition table + sdkconfig.defaults     (placeholder)
    jc8012p4a1/         10.1″ ESP32-P4: partition table + sdkconfig.defaults  (placeholder)
  main/                 application: app_main.c, station.c (weather client), ui.c (LVGL pages)
  components/           esp_lcd_nv3041a, the 4.3″ panel's QSPI LCD driver
  scripts/              build.sh and flash.sh
  tools/                make_flash_bundle.py
```

`main/` is currently written for the 4.3″ panel (NV3041A QSPI display, GT911 touch).
When the P4 boards get applications, display and board code is expected to move
into per-board components and the weather client (`station.c`) and page logic
into shared ones. Nothing has been split yet, so the layout above is honest about
what exists.

## Boards

| Board folder | Guition model | Chip | Display | Memory | Role | Status |
|---|---|---|---|---|---|---|
| [`jc4827w543`](boards/jc4827w543/README.md) | JC4827W543 (listed as JC4827W543C/R_I) | ESP32-S3 | 4.3″ 480×272 | 4 MB flash / 8 MB PSRAM | weather console | firmware runs |
| [`jc1060p470`](boards/jc1060p470/README.md) | JC1060P470C | ESP32-P4 + C6 | 7″ 1024×600 | 16 MB flash / 32 MB PSRAM | weather console | planned |
| [`jc8012p4a1`](boards/jc8012p4a1/README.md) | JC8012P4A1C | ESP32-P4 + C6 | 10.1″ 800×1280 native | 16 MB flash / 32 MB PSRAM | photo frame + weather strip | planned |

Panel and touch details are in [../docs/DISPLAY-BRINGUP-NOTES.md](../docs/DISPLAY-BRINGUP-NOTES.md).
Design decisions are in [../docs/FIRMWARE-DECISIONS.md](../docs/FIRMWARE-DECISIONS.md).

## Prerequisites

- ESP-IDF **5.5.4** for the 4.3″ S3 (`~/esp/esp-idf-5.5.4`).
- ESP-IDF **6.x** for the P4 boards, when they get firmware (`~/esp/esp-idf-6.1.0`).
- Python **3.12** (`~/.local/bin/python3.12`). ESP-IDF is not tested on 3.15.
- CMake, Ninja and the Xcode command-line tools (macOS). The scripts are
  written for a Mac host.
- `esptool.py` from the ESP-IDF environment, or `python3 -m esptool`.

## Configure

```sh
cp firmware/main/wifi_secret.example.h firmware/main/wifi_secret.h
# edit wifi_secret.h: Wi-Fi name and password, and your weather URLs
```

`wifi_secret.h` is gitignored. See [../weather-sources/README.md](../weather-sources/README.md)
for the URLs. The built-in defaults are `weather.example.com` placeholders, so set your own URLs.
The timezone is currently fixed in `start_clock()` in `main/station.c` (South Australia).
Change it for your location.

## Build

From the repository root:

```sh
./firmware/scripts/build.sh jc4827w543
```

| Variable | Default |
|---|---|
| `WEATHER_IDF_55` | `~/esp/esp-idf-5.5.4` |
| `WEATHER_IDF_6` | `~/esp/esp-idf-6.1.0` |
| `WEATHER_PYTHON` | `~/.local/bin/python3.12` |
| `WEATHER_BUILD_DIR` | `firmware/build/<board>` |
| `WEATHER_ARTIFACT_DIR` | `~/build/artifacts/weather` |

The script passes a per-board `SDKCONFIG` and `SDKCONFIG_DEFAULTS`
(`sdkconfig.defaults` plus `boards/<board>/sdkconfig.defaults`).

## Flash

Connect the board with a data cable, find the port (`ls /dev/cu.*`), then:

```sh
./firmware/scripts/flash.sh --board jc4827w543 --port /dev/cu.usbmodemXXXX
```

Add `--erase` for a full erase first, or `--bundle PATH` to flash a specific
bundle. The script verifies the bundle manifest and checksums before running
`esptool.py`. If the board does not enter download mode, hold **BOOT**, tap
**RESET**, release **BOOT**.

`make_flash_bundle.py` turns each build into a self-contained folder under
`~/build/artifacts/weather/<board>/<git>-<utc>/` with the bootloader,
partition table, app, `flash_args` and a `manifest.json` (board, target, IDF
version, git commit, dirty flag, sizes, SHA-256).

## Partitioning

- `jc4827w543`: 4 MB flash, one factory app (about 3 MB) and SPIFFS. **No OTA.**
- `jc1060p470` and `jc8012p4a1`: 16 MB flash, 6 MB factory app and SPIFFS.
  OTA is not configured yet.

Do not add OTA to the 4 MB board without confirming the app fits two slots.

## Optional: build from a VM agent

[../docs/BUILD-MCP-HANDOFF.md](../docs/BUILD-MCP-HANDOFF.md) describes how an
agent on another machine can ask the Mac to run these same scripts, so the USB
port stays on the Mac. Normal use is just the two commands above.
