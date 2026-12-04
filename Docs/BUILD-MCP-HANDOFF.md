# Hand-off: add a weather firmware build/flash surface to `build-mcp`

**Audience:** the agent that owns `~/src/PersonalProjects/build-mcp`.

**Status:** optional. The primary firmware workflow is local on the Mac, where
the board is connected. This hand-off is for VM-based agents that need the Mac
to build/flash on their behalf.

**Context:** `build-mcp` already runs on the operator's Mac and is reached from
the VM over ZeroTier. This repository is an ESP-IDF/LVGL weather console; it
currently has a Mac preview, and firmware is being added under `firmware/`.

**Goal:** let the VM ask the Mac to **build** the firmware and, when a board is
connected, **flash** it. Keep the build and the USB port on the Mac; do not add
a VM USB passthrough or a bin-transfer channel.

```
VM ──► build-mcp (Mac) ──► weather_build  ──► idf.py build ──► artifacts on Mac
                        └─► weather_flash  ──► esptool.py   ──► /dev/cu.*
```

---

## 1. Add one dedicated checkout

Add the weather repository as a third fixed checkout, alongside `baleCapture`
and `LaserCutQuote`:

| Name | Default checkout | Remote |
|---|---|---|
| `weather` | `~/build/WeatherESP32-43in-IPS-480x272` | `https://github.com/mjoconr/WeatherESP32-43in-IPS-480x272.git` |

New environment variables:

| Variable | Default | Purpose |
|---|---|---|
| `BUILD_MCP_WEATHER_CHECKOUT` | `~/build/WeatherESP32-43in-IPS-480x272` | dedicated build checkout |
| `BUILD_MCP_WEATHER_REMOTE` | GitHub URL above | clone/fetch URL |
| `BUILD_MCP_WEATHER_ARTIFACT_DIR` | `~/build/artifacts/weather` | flash bundles |
| `BUILD_MCP_WEATHER_IDF_55` | `~/esp/esp-idf-5.5.4` | ESP-IDF for ESP32-S3 |
| `BUILD_MCP_WEATHER_IDF_6` | `~/esp/esp-idf-6.1.0` | ESP-IDF for P4 v3.x |
| `BUILD_MCP_WEATHER_PYTHON` | `~/.local/bin/python3.12` | Python used by the IDF environment |
| `BUILD_MCP_ALLOW_FLASH` | `0` | must be `1` for `weather_flash` to run |

`weather` should participate in `repo_status`, `repo_sync` and `repo_reclone`
with the same fixed-name, no-path rules as the existing repos. `weather_build`
should synchronise the checkout before building, exactly as the script builds do
(`git fetch --prune origin`, hard reset to upstream/`origin/main`).

---

## 2. Add tools

### `weather_build { board? }`

Asynchronous job; returns a job id. Runs the fixed script:

```sh
"$BUILD_MCP_WEATHER_CHECKOUT/firmware/scripts/build.sh" <board>
```

- `board` defaults to `jc4827w543`.
- Accepted values: `jc4827w543`, `jc1060p470`, `jc8012p4a1`.
- The script sources the matching ESP-IDF profile, builds, and writes a flash
  bundle under `$BUILD_MCP_WEATHER_ARTIFACT_DIR/<board>/<git>-<utc>/`.
- The job header should include the artifact directory and the `manifest.json`
  path, so `build_status` is enough to find the output.
- Logs use the existing `BUILD_MCP_LOG_DIR` mechanism.

### `weather_ports`

Read-only, fast. Returns the usable macOS serial devices:

```text
/dev/cu.usbmodemXXXX
/dev/cu.usbserial-XXXX
```

Only `/dev/cu.*`; no arbitrary paths.

### `weather_flash { board?, port, erase? }`

Asynchronous job; returns a job id. Runs:

```sh
"$BUILD_MCP_WEATHER_CHECKOUT/firmware/scripts/flash.sh" \
  --board <board> --port <port> [--erase]
```

- `board` defaults to `jc4827w543`.
- `port` must match `^/dev/cu\.[A-Za-z0-9._-]+$`; reject anything else.
- If `BUILD_MCP_ALLOW_FLASH` is not `1`, refuse with a clear message. A TUI
  confirmation is also acceptable; the point is that flashing hardware is
  deliberate, not incidental.
- Use the newest bundle for that board unless a `bundle` argument is added
  later. Return the bundle path and manifest in the job header/log.
- No arbitrary shell arguments, no `sh -c` with caller input.

### Optional `weather_artifacts { board? }`

Read-only. Lists the newest few bundles with path, git commit, IDF version,
size and `built_at`. Not required if the build header already names the path.

---

## 3. Firmware scripts (in this repository)

The tools call these fixed scripts; the scripts own board details.

### `firmware/scripts/build.sh <board>`

- `board` is one of the three names above.
- Uses `WEATHER_PYTHON` and the matching IDF checkout; sources
  `export.sh`, then:
  - `SDKCONFIG=<build-dir>/sdkconfig idf.py -B <build-dir> set-target <target>`
  - `SDKCONFIG=<build-dir>/sdkconfig idf.py -B <build-dir> build`
- Calls `firmware/tools/make_flash_bundle.py` to create the bundle.
- Fails non-zero if the board/IDF path is missing; prints the exact path.
- Does **not** modify the operator's working copy (build-mcp syncs the
  dedicated checkout before calling).

### `firmware/scripts/flash.sh --board <board> --port <port> [--erase]`

- Finds the newest bundle for the board, or accepts `--bundle PATH`.
- Validates the port and the bundle manifest.
- Runs `esptool.py --chip <target> -p <port> -b 460800 write_flash @flash_args`.
- `--erase` runs `erase_flash` first.
- Never runs `write_flash` if the bundle checksum/manifest is invalid.

### Bundle shape

```text
<artifact-dir>/<board>/<git-short>-<utc>/
  bootloader.bin
  partition-table.bin
  <app>.bin
  flash_args
  flasher_args.json
  flash.sh
  manifest.json
```

`manifest.json` includes: schema, board, target, IDF version, git commit and
dirty flag, built_at, file sizes and SHA-256. `flash.sh` is a convenience for
the operator; `weather_flash` should call `firmware/scripts/flash.sh` instead.

---

## 4. Board profiles

| Board | Target | IDF | Notes |
|---|---|---|---|
| `jc4827w543` | `esp32s3` | 5.5.4 | 4.3″, 4 MB flash, 8 MB PSRAM |
| `jc1060p470` | `esp32p4` | 6.1.0 for P4 v3.x | 7″, 16 MB flash, 32 MB PSRAM |
| `jc8012p4a1` | `esp32p4` | 6.0.2/6.1.0 for P4 v3.x | 10.1″, 16 MB flash, 32 MB PSRAM |

The scripts select the IDF profile; `build-mcp` should not guess it.

---

## 5. Security and acceptance

Security:

- Fixed checkout, fixed scripts, fixed board enum; no arbitrary commands.
- Port constrained to `/dev/cu.*`; no `/dev/tty.*`, no network endpoints.
- `weather_flash` disabled unless `BUILD_MCP_ALLOW_FLASH=1` (or TUI-confirmed).
- Token protection, ZeroTier bind and the existing log/TUI surface stay.
- No secrets or Wi-Fi credentials in logs or artifacts.

Acceptance:

1. From the VM, `weather_build { board: "jc4827w543" }` returns a job id and
   succeeds; the log names the artifact directory; `manifest.json` is valid.
2. `weather_ports` lists a connected board; with no board it returns an empty
   list, not an error.
3. `weather_flash` refuses when `BUILD_MCP_ALLOW_FLASH=0`; with it enabled and a
   valid port, a bundle flashes and the job log shows the command.
4. A missing IDF path fails the build with the path in the log; it does not run
   an unrelated toolchain.
5. `repo_status { repo: "weather" }` works; `repo_sync`/`repo_reclone` follow the
   existing fixed-name rules.
6. The operator can still run `firmware/scripts/build.sh` and `flash.sh`
   manually on the Mac, independent of `build-mcp`.

---

## 6. Notes for the build-mcp agent

- Do not add an SSH/scp artifact courier. The Mac already owns both the build
  output and the USB port; keeping them together is the point.
- Do not make `weather_build` call a script outside the weather checkout.
- Keep the build asynchronous and the flash job asynchronous; both fit the
  existing job/log/TUI model.
- The weather repo may add more boards; keep the board enum and profile mapping
  in the scripts, not duplicated in Rust.
