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
  main/                 application: app_main.c, station.c (weather client), ui.c (LVGL pages),
                        wifi_setup.c / wifi_portal.c / ui_wifi.c (Wi-Fi and phone setup, shared)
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

- ESP-IDF **6.1.1** for all three boards, including the 4.3″ S3 (`~/esp/esp-idf-6.1.1`).
- ESP-IDF 6.1's own Python **3.13** environment (`~/.espressif/python_env/idf6.1_py3.13_env`).
- CMake, Ninja and the Xcode command-line tools (macOS). The scripts are
  written for a Mac host.
- `esptool.py` from the ESP-IDF environment, or `python3 -m esptool`.

## Configure

```sh
cp firmware/main/wifi_secret.example.h firmware/main/wifi_secret.h
# edit wifi_secret.h: your weather URLs, and optionally the Wi-Fi name and password
```

`wifi_secret.h` is gitignored. The Wi-Fi lines are optional: you can set Wi-Fi
from a phone instead (see [Wi-Fi setup from a phone](#wi-fi-setup-from-a-phone)). See [../weather-sources/README.md](../weather-sources/README.md)
for the URLs. The built-in defaults are `weather.example.com` placeholders, so set your own URLs.
The timezone is currently fixed in `start_clock()` in `main/station.c` (South Australia).
Change it for your location.

## Wi-Fi setup from a phone

The panel can be put on Wi-Fi without editing `wifi_secret.h`. The code is in
`main/wifi_setup.c` (credentials, joining, the hotspot), `main/wifi_portal.c`
(setup page and DNS) and `main/ui_wifi.c` (the on-screen view), shared by every board.

**When it starts**

- No saved network (a fresh panel with no Wi-Fi in `wifi_secret.h`): at once,
  and it stays up until a network works.
- The saved network has not connected 60 s after boot. The panel keeps
  retrying that network in the background, so after a router outage it
  rejoins by itself and the hotspot closes.
- On request: hold a finger on the screen for 5 s and choose **Set up** in the
  "Wi-Fi setup?" dialog. That setup closes after 10 minutes, with **Close**, or
  once a new network works. The same dialog has **Forget Wi-Fi**, which erases
  the saved network and starts setup.

**Using it**

1. The screen shows **Wi-Fi setup**, a hotspot name `WeatherPanel-XXXX` (the last
   MAC bytes), its password, and a QR code.
2. Scan the QR code with the phone camera, or join the hotspot by hand and type
   the password.
3. The phone opens the setup page by itself (captive portal). If it does not,
   browse to `http://192.168.4.1`.
4. Pick your network from the list (or type its name), enter the password and
   tap **Save and connect**. The panel tries it and reports on the page and on
   screen. A wrong password is reported and nothing is saved. On success the
   network is saved and the hotspot closes after a few seconds.

When the panel joins your router it moves to the router's channel, and the
phone may drop off the hotspot before the page shows the result. The panel's
screen always shows the result.

**Security**

- The hotspot is WPA2 with a random 8-character password, new for each setup
  and shown only on the panel's screen, so your home Wi-Fi password never
  crosses the air unencrypted and only someone who can see the screen can join.
- The setup page and its DNS answer only on the hotspot address. While setup is
  open on a panel that is also on your home network, the page is not reachable
  from the home network.
- Nothing runs when setup is closed.

**Where the credentials come from**

Saved credentials live in NVS (namespace `wxpanel`, keys `ssid`/`pass`; the namespace
used by earlier builds is migrated once). `wifi_secret.h` is optional. Its
`WEATHER_PANEL_WIFI_*` values are a **seed, not an override**: they are copied
into NVS only when this build's values differ from the ones seeded before (NVS
key `seed` keeps a hash). So:

- first boot with `wifi_secret.h` values: they are saved and used;
- reboot: the saved network is used, including one set from the phone;
- reflash with the **same** `wifi_secret.h`: the saved (phone) network is kept;
- reflash with **changed** `wifi_secret.h` values: they are seeded once again;
- **Forget Wi-Fi** stays forgotten across reboots. To start from scratch, use
  `flash.sh --erase`.

The weather URLs are still set at build time in `wifi_secret.h`; the phone page only sets Wi-Fi.

**Settings** (`idf.py menuconfig`, "Weather panel Wi-Fi setup"):
`CONFIG_WEATHER_WIFI_SETUP` (on; turn off for a station-only build),
`..._BOOT_TIMEOUT_S` (60), `..._IDLE_TIMEOUT_S` (600), `..._LONG_PRESS_MS` (5000).
The QR code needs `CONFIG_LV_USE_QRCODE`, which `sdkconfig.defaults` turns on.

**ESP32-P4 boards (7″, 10.1″)**: their Wi-Fi is the ESP32-C6 through
`esp_wifi_remote` + `esp_hosted`, which expose the same `esp_wifi` API including
SoftAP and STA+SoftAP (esp_hosted ships a SoftAP example for P4 hosts), so this
module should run there unchanged. It has not been built or tried on them yet,
because those boards have no application. If SoftAP turns out not to work over
the C6 link, build them with `CONFIG_WEATHER_WIFI_SETUP=n`.

**Manual test checklist**

1. First boot, no credentials: `flash.sh --erase` with an empty `wifi_secret.h`
   (or none). The setup screen appears; join with the QR code; the page lists
   networks; save the right password. Expect "Connected to ..." on the page and screen,
   the hotspot gone after about 8 s, then weather. Reboot: it rejoins with no setup.
2. Wrong password: in setup, enter a wrong password. Expect "Wrong password for
   ...?" on the page and screen, nothing saved, and the form ready to try again.
3. Router down: power the router off, reboot the panel. After about 60 s the
   setup screen appears and says it is still trying. Power the router on. The panel
   rejoins within about 20 s and the setup screen closes by itself.
4. Long-press: hold the screen for 5 s, choose **Set up**, then **Close**; the
   weather is back and Wi-Fi was never dropped. Repeat and choose **Forget Wi-Fi**:
   the setup screen appears with no **Close** button and survives a reboot.
5. iPhone: join the hotspot from the camera QR code. The sign-in sheet should pop up
   on its own. Android: the "Sign in to network" notification should open the
   same page.

## Build

From the repository root:

```sh
./firmware/scripts/build.sh jc4827w543
```

`build.sh` runs `firmware/scripts/main-guard.sh` first: it fetches `origin` and
refuses any commit not on `origin/main` (`refusing: <sha> is not on origin/main;
merge it first`). `flash.sh` applies the same check to the bundle manifest's
commit and refuses dirty bundles.

**Test mode:** `build.sh --test-build` (or `WEATHER_TEST_BUILD=1`) and
`flash.sh --test-build` allow an unmerged/dirty build only for USB testing and
galah test-channel OTA. The version gets a `-test` suffix and the actual SHA and
branch are logged; test mode is never allowed for stable, galah server builds
or `galah-deploy`. `flash.sh --dry-run` validates the bundle and guard without
touching a port.

| Variable | Default |
|---|---|
| `WEATHER_IDF_6` | `~/esp/esp-idf-6.1.1` |
| `WEATHER_IDF6_PYENV` | `~/.espressif/python_env/idf6.1_py3.13_env` |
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

All boards have two app slots for over-the-air updates (`ota_0`, `ota_1`),
`otadata`, and the bootloader's rollback on.

- `jc4827w543`: 4 MB flash, two 1.94 MiB slots (`0x1F0000`), no SPIFFS.
- `jc1060p470` and `jc8012p4a1`: 16 MB flash, two 6 MiB slots and a
  3.9 MB SPIFFS `storage` partition (unused for now).

Moving a panel from the older single-app layout needs one USB flash of the
bootloader, partition table, `otadata` and app (`flash.sh` does all of it).
`nvs` keeps its offset, so the saved Wi-Fi network survives. After that,
updates come over Wi-Fi.

## Over-the-air updates

The panel asks galah (`server/galah`) for new firmware 30 seconds after
boot and then every 4 hours:

```
GET {GALAH_URL}/api/v1/firmware/{board}/latest?channel=stable&current=<version>&slot=ota_0&state=valid&device=<mac>
Authorization: Bearer {GALAH_FRAME_TOKEN}
```

galah answers `204` when nothing is published, or with
`{"version","url","size","sha256"}`. The query doubles as the panel's report,
which galah shows under **/admin/firmware**. The check is off unless
`GALAH_URL` and `GALAH_FRAME_TOKEN` are set in `wifi_secret.h`;
`GALAH_OTA_CHANNEL` picks `stable` (default) or `test`.

- **Versions** are `<UTC build stamp>-<commit>` (set by `scripts/build.sh`).
  The panel installs only a version with a newer stamp, so uploading an older
  build does nothing.
- **Install**: the image streams into the inactive slot while the panel keeps
  running, with a small "Updating..." note at the bottom of the screen. Its
  SHA-256 must match the manifest, and ESP-IDF checks the image itself, before
  the boot slot is switched and the panel restarts.
- **Health check and rollback**: a new app starts on probation. It marks itself
  good once the UI is ticking, Wi-Fi has an address and the station data or
  galah has answered, within 4 minutes. Otherwise it restarts and the
  bootloader goes back to the previous app; a crash or watchdog reset on
  probation does the same. The version that failed is remembered in NVS and not
  installed again, so publish a fixed build with a newer stamp.
- **Publishing**: upload `build/<board>/weather_panel.bin` (the app image, not
  the bootloader) in galah's **/admin/firmware**, on the `test` channel first,
  then *Promote to stable*.
- **Testing rollback**: `WEATHER_OTA_FAIL_HEALTH=1 WEATHER_BUILD_DIR=... ./firmware/scripts/build.sh jc1060p470`
  builds an app that never passes its health check.
- Images are not signed yet: HTTPS to galah and the SHA-256 check guard the
  download.

## Pairing with galah (the panel's own token)

A panel can use its own revocable galah token instead of the frame's shared
`GALAH_FRAME_TOKEN`. The token used for photos and updates is the panel's own
(saved in NVS) when it has one, otherwise `GALAH_FRAME_TOKEN`, so panels
flashed before pairing keep working.

- **New panel:** set only `GALAH_URL` in `wifi_secret.h`. Once it is on Wi-Fi
  it shows **Pair with galah** with a QR code and a code like `ABCD-EFGH`.
- **Running panel:** hold the screen for 5 seconds and tap **Pair galah**
  (or **Re-pair galah**), or tap **Pair with galah** on the setup hotspot
  page (192.168.4.1). Wi-Fi settings are kept.
- **Revoked token:** when galah answers 401 the panel stops using that token
  and shows the pairing screen.

Scan the QR code with a phone on the home network: it opens galah's
*Panels* page, where you pick the frame and approve. The panel checks every
4 seconds, saves its token and loads photos. An expired or rejected code is
replaced by itself; **New code** gets one at once and **Close** hides the
screen until the next restart or request. The token is never logged.

## Optional: build from a VM agent

[../docs/BUILD-MCP-HANDOFF.md](../docs/BUILD-MCP-HANDOFF.md) describes how an
agent on another machine can ask the Mac to run these same scripts, so the USB
port stays on the Mac. Normal use is just the two commands above.
