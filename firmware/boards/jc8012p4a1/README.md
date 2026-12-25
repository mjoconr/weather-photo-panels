# JC8012P4A1C: 10.1″ photo frame (ESP32-P4 + C6)

**First firmware builds; not yet flashed or tested on the panel.** It follows
the design and the browser preview; the server it talks to
([galah](../../../server/galah/README.md)) exists.

    ./firmware/scripts/build.sh jc8012p4a1

- **Design:** [docs/DESIGN-10IN-JC8012P4A1.md](../../../docs/DESIGN-10IN-JC8012P4A1.md):
  native 800×1280 portrait, galah HTTPS API (Bearer token, ETag/304), PSRAM
  hardware-JPEG decode with a microSD offline cache, blurred-backdrop framing for
  landscape photos, optional high-contrast weather strip, night blackout
  (default 21:00–06:00).
- **Browser preview:** `python3 preview/serve.py` then open `/10in` (bundled
  sample photos, or your galah with `GALAH_URL` + `GALAH_TOKEN`). See
  [preview/README.md](../../../preview/README.md).

| | |
|---|---|
| Guition model | JC8012P4A1C (the vendor pack is named JC8012P4A1C_I_W_Y) |
| MCU | ESP32-P4 with an ESP32-C6 for Wi-Fi/BLE |
| Display | 10.1″ IPS, 800×1280 native (portrait), JD9365 over 2-lane MIPI-DSI |
| Touch | GSL3680 capacitive over I²C |
| Memory | 16 MB flash, 32 MB PSRAM, microSD slot (4-bit SDMMC) |
| Role | portrait family photo frame fed by galah, with an optional weather strip using the same JSON as the other panels |
| ESP-IDF | 6.x |

The spec, pin map and demo findings are in
[../../../docs/JC8012P4A1C_I_W_Y-NOTES.md](../../../docs/JC8012P4A1C_I_W_Y-NOTES.md),
read from the vendor pack; nothing has been built or flashed on this board yet.
The design settles the orientation question that note left open: **portrait**,
matching galah's 800×1280 output. The picture and touch are turned **180
degrees** from the panel's native scan so the USB-C / power cable exits at the
bottom of the mounted frame.

What exists:

- Shared ESP32-P4 code in `main/` (p4_main.c, Wi-Fi via the C6, galah photos,
  pairing, OTA, microSD), with `ui_10in.c` for this panel.
- `jd9365_init.inc`: the "New Panel" JD9365 init table (see its header).
- Drivers: `esp_lcd_jd9365` (Apache-2.0) in `firmware/components/`, and the
  MIT-licensed `guition/esp_lcd_touch_gsl3680` touch driver from the ESP
  Component Registry (pinned in `main/idf_component.yml`).

## Touch driver and firmware table licensing

The GSL3680 driver and its bundled controller firmware table come from the
registry component `guition/esp_lcd_touch_gsl3680` 0.1.0, published by Guition
under **MIT**:
<https://components.espressif.com/components/guition/esp_lcd_touch_gsl3680>.
The old vendor-demo Silead algorithm (`gsl_point_id.c`, GPL-2.0-or-later) is
not in this firmware; it was removed in `72dff39`.

The component's own `NOTICE` (kept unchanged in the managed component) records
that the `GSLX680_FW` table originally arrived without a separate licence
document. On 2026-12-25 Guition confirmed in writing that the materials may be
used directly without additional authorization and referred to the MIT-licensed
component above. The email is saved at
[docs/licensing/guition-gsl3680-2026-12-25.md](../../../docs/licensing/guition-gsl3680-2026-12-25.md).
This is the owner's written permission for the table and driver materials; the
old GPL component is not used.
- `sdkconfig.defaults`: as the 7-inch (QIO 16 MB flash, 32 MB PSRAM, C6 on SDIO slot 1).
- `partitions.csv`: two 6 MB OTA app slots with rollback, nvs at 0x11000.
  The factory firmware's nvs was at 0xb000, so the first USB flash starts
  with empty settings.
