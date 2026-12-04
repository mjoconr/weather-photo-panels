# Pineview weather firmware

ESP-IDF + LVGL firmware for the Weather consoles. The Mac preview in
`console/` and `serve.py` remains the visual/behaviour reference; this tree is
the device implementation.

The framework and development decisions are recorded in
`Docs/FIRMWARE-DECISIONS.md`. The build/flash hand-off for the Mac build host is
`Docs/BUILD-MCP-HANDOFF.md`.

## Boards

| Board | Target | Display | Memory | Role |
|---|---|---|---|---|
| `jc4827w543` | ESP32-S3 | 480×272 | 4 MB flash / 8 MB PSRAM | 4.3″ weather console |
| `jc1060p470` | ESP32-P4 + C6 | 1024×600 | 16 MB flash / 32 MB PSRAM | 7″ weather console |
| `jc8012p4a1` | ESP32-P4 + C6 | 1280×800 | 16 MB flash / 32 MB PSRAM | 10.1″ photo frame |

The 4.3″ tree is the first target. Its panel/touch configuration must be
confirmed on hardware; the current `main/app_main.c` is only a boot/log
skeleton. Do not assume GT911 vs XPT2046 or a particular RGB panel until the
unit is in hand.

## Prerequisites

- ESP-IDF **5.5.4** for the 4.3″ S3 (`~/esp/esp-idf-5.5.4`).
- ESP-IDF **6.x** for the P4 v3.x boards (`~/esp/esp-idf-6.1.0`).
- Python **3.12** (`~/.local/bin/python3.12`); ESP-IDF is not tested on 3.15.
- CMake, Ninja and Xcode command-line tools.
- `esptool.py` from the ESP-IDF environment, or `python3 -m esptool`.

## Build

```sh
./firmware/scripts/build.sh jc4827w543
```

Environment overrides:

| Variable | Default |
|---|---|
| `WEATHER_IDF_55` | `~/esp/esp-idf-5.5.4` |
| `WEATHER_IDF_6` | `~/esp/esp-idf-6.1.0` |
| `WEATHER_PYTHON` | `~/.local/bin/python3.12` |
| `WEATHER_BUILD_DIR` | `firmware/build/<board>` |
| `WEATHER_ARTIFACT_DIR` | `~/build/artifacts/weather` |

The script uses a per-board `SDKCONFIG` and `SDKCONFIG_DEFAULTS` from
`firmware/boards/<board>/`.

## Flash

Connect the board to the Mac with a data cable, then find the port:

```sh
ls /dev/cu.*
```

Flash the newest bundle for the board:

```sh
./firmware/scripts/flash.sh --board jc4827w543 --port /dev/cu.usbmodemXXXX
```

Add `--erase` for a full erase first. Use `--bundle PATH` to flash a specific
bundle. The script validates the manifest and checksums before running
`esptool.py`.

If the board does not enter download mode, hold **BOOT**, tap **RESET**, release
**BOOT**. If 460800 baud is unreliable, lower it in `scripts/flash.sh` (or use
`idf.py monitor` after flashing).

## Flash bundles

`make_flash_bundle.py` turns an IDF build into:

```text
~/build/artifacts/weather/<board>/<git>-<utc>/
  bootloader.bin
  partition-table.bin
  <app>.bin
  flash_args
  flasher_args.json
  flash.sh
  manifest.json
```

`manifest.json` records board, target, IDF version, git commit, dirty flag,
build time, sizes and SHA-256. The bundle is self-contained; the build
directory is not needed to flash it.

## Partitioning

- `jc4827w543`: 4 MB flash, one factory app (~3 MB) + SPIFFS; **no OTA**.
- `jc1060p470` / `jc8012p4a1`: 16 MB flash, 6 MB factory app + SPIFFS; OTA can be
  added later, but is not configured yet.

Do not add OTA to the 4 MB board without confirming the app fits two slots.

## Build host

The **primary workflow is local on the Mac**, because the operator is at the
Mac when the board is connected:

```text
build.sh ──► artifacts on the Mac ──► flash.sh ──► /dev/cu.*
```

`Docs/BUILD-MCP-HANDOFF.md` is **optional** for VM-based agents that need to ask
the Mac to build/flash. It reuses the same scripts and keeps the USB port on the
Mac; no VM USB passthrough and no bin-transfer service.
