# JC4827W543 display bring-up notes

State of the 4.3″ weather console display. The UI, layout, orientation and touch
all work. The panel's black level is wrong: black renders as magenta.

## Board and panel identity

The vendor specification for this board (`Docs/JC4827W543 Specifications-EN.pdf`,
"Driver chip") names the controller as **ST3401A** — as do Guition's own product
pages, Surenoo and Aptus. It is not an NV3041A.

Every vendor demo for this board ships an **NV3041A** driver:

- `JC4827W543.zip` → `Arduino_GFX-1.4.4/src/display/Arduino_NV3041A.*`
- the xiaozhi-esp32 board → a forked `esp_lcd_nv3041a.c`

That mismatch is the root of the problem. The two controllers share the
addressing commands, which is why geometry, row order and 16-bit pixel size all
work, but they do not share the analogue, gamma or pixel-format registers.

No vendor pack contains an ST3401A driver or init sequence. That includes
`JC8048F543C_I_W_Y` and `JC1060P470C_I_W_Y`, whose schematics also mention
ST3401A.

## What is confirmed working

- Panel, bus, pins: QSPI, CS 45 / SCLK 47 / D0–D3 21,48,40,39, backlight GPIO1.
- 480×272 landscape, correct geometry, no shearing or scaling.
- Text renders crisply and legibly; white is white.
- Touch: GT911 at 0x5D, taps register.
- Orientation: the panel's native orientation is 180° from the vendor demo's.
  `MADCTL` base is now **0x00**; the vendor's `MX|MY` (0xC0) gave an upside-down
  UI on the bench unit.
- Byte order: LVGL output **must** be byte-swapped to big-endian. Confirmed from
  the vendor's own `lv_conf.h` (`LV_COLOR_16_SWAP 1`) and Arduino_GFX's QSPI
  `writePixels`, which writes each pixel high byte first. `LCD_FLUSH_SWAP_BYTES`
  is 1.

## The remaining fault

Black renders as a saturated blue/cyan instead of black. Measured on the bench
camera, normalised against the neutral paper in the same frame:

| build | background (intended `#000000`) |
| --- | --- |
| MADCTL 0x00, little-endian | 163, 87, 186 (magenta) |
| MADCTL 0xC8, big-endian | 88, 169, 255 (blue, blue channel clipped) |
| MADCTL 0x08, big-endian (current) | 88, 169, 255 |

White text renders correctly in every case. Only the black level is wrong.

## What has been ruled out

Each was tested and changed nothing:

- **Byte order**: swapped and unswapped. Black and white are byte-order
  invariant, so this could never have affected the background; it is now set to
  big-endian because both ESPHome and Arduino_GFX use big-endian buffers.
- **Inversion**: `INVON` gives the lift described above, `INVOFF` gives a bright
  cyan screen (worse).
- **QSPI clock**: 8, 20 and 32 MHz all produce the same picture.
- **Transfer shape**: whole-frame 261 KB PSRAM bursts and 40-line internal DMA
  chunks produce identical colours.
- **Init table**: vendor Arduino_GFX 1.4.4 values and the Arduino_GFX-master /
  ESPHome values both tried. Current table is the ESPHome one, byte for byte.
- **MADCTL**: 0x00, 0xC0, 0xC8 and 0x08. Only affects orientation, as expected.
- **`0x3A` / `0x41`**: swept at runtime over six and three values with and
  without the `0xFF 0xA5` unlock. Output byte-identical in every phase.
- **`0x51`**: swept over its entire range on a black screen for 140 s. Output
  byte-identical (`R 0.408, G 0.708, B 1.000`). No effect at all.
- **Pixel burst opcode**: `0x32`+`0x2C00` (ESPHome) versus `RAMWR` + `0x3C`
  (Arduino_GFX). No difference.
- **Bit alignment**: all 16 bit rotations x both polarities cycled on the device.
  No phase produced red.

## Independent control: the vendor's own demo

Building and flashing the vendor's `PDQgraphicstest` (Arduino_GFX 1.4.4,
`ESP32_4827A043_QSPI`, `IPS=true`) works but **also renders black as dark blue**.
So a lifted black is not unique to this port; Guition's own Arduino path does it
too on this unit.

The reference ESPHome config for this board (devices.esphome.io,
`guition-jc4827543c`) supplies a complete init sequence, `invert_colors: true`,
`rotation: 180` and 20 MHz. Its init values match Arduino_GFX master exactly and
are what the firmware now uses. Its BGR default means `MADCTL` bit 3 is set.

## Where this leaves it

The digital path is correct: geometry, row order, orientation, text, touch. The
panel cannot reach black with any combination of the settings above. Since the
factory demo on this unit *was* clean, its firmware must differ in a way not
present in Arduino_GFX 1.4.4 or ESPHome.

Next options, in order of value:

1. Flash ESPHome's published config for this board as an independent
   known-good test. If it is clean, the exact difference can be found by
   comparing bytes on the wire. If it is also blue, the factory firmware is the
   only reference left.
2. Obtain the factory demo binary and dump its init sequence.
3. Accept the current state (upright, correct layout, readable white text,
   blue background) and proceed with Wi-Fi and data.

## Diagnostic tooling in the tree

- `DISPLAY_SELFTEST` in `firmware/main/app_main.c` switches to a self-test that
  writes reference patterns straight through the panel driver, bypassing LVGL.
- `LCD_FLUSH_SWAP_BYTES` and `DISPLAY_SELFTEST` are the two knobs at the top.
- Bench camera capture:
  `ffmpeg -f avfoundation -video_size 1920x1080 -i 0 -frames:v 1 out.png`

## Build and flash

```
./firmware/scripts/build.sh jc4827w543
WEATHER_PYTHON=~/.espressif/python_env/idf5.5_py3.12_env/bin/python \
  ./firmware/scripts/flash.sh --board jc4827w543 --port /dev/cu.usbmodem14401
```

## Factory firmware recovered (major)

The factory images are published at `morfirk/JC4827W543_ESP32`,
`Stock firmware/Burn files/`:

- `JC4827W543C_I.bin` (capacitive, 2,158,000 bytes) — this board
- `JC4827W543N_I.bin`, `JC4827W543R_I.bin`

It is a merged image (bootloader 0x0, partition table 0x8000, app 0x10000), so it
flashes directly:

```
esptool --chip esp32s3 -p /dev/cu.usbmodem14401 write_flash 0x0 JC4827W543C_I.bin
```

### What the factory firmware proves

Flashed to this unit, it renders a dark status bar with correctly saturated
blue / gold / green / red icons. **So the panel, the flex and the backlight are
all good, and black is achievable.** It is a touch-test app: it only paints the
top bar and leaves the rest of the frame stale, and its text is upside down,
which suggests it expects a different mounting orientation.

### The factory init table

Recovered verbatim from the app image at file offset **0x1746cd**: 94
`{cmd, param}` pairs, each preceded by a `0x07` record tag, then `0x29`
(DISPLAY_ON), `0xE7` and `0x35` (TEON). Differences from both public drivers:

- `MADCTL (0x36) = 0x00` (Arduino uses 0xC0, ESPHome 0xC8)
- **`0x40 = 0x01` and `0x55 = 0x01`** — absent from both public drivers
- `0x51 = 0x20` (brightness), not `0x0A` or `0xD0`
- gamma/power values follow the vendor 1.4.4 set (`0xc1 0xab`, `0xc2 0x17`,
  `0xc6 0x3a`, `0x6f 0x2f`, `0x78 0x4b`, `0x7a 0x49`)

The firmware now uses this table exactly. With it, `MADCTL 0xC0` is the upright
orientation, and the UI renders correctly laid out with white text — but the
background is still magenta, not black.

So the init table alone is not the last difference; what remains is how it is
applied or the pixel path. The next step is to identify the factory app's QSPI
setup and pixel framing from the same binary (search for the `esp_lcd` panel IO
configuration and pixel-format constants) rather than trying more combinations.

## Correction and current position (latest)

Two things must be recorded correctly:

1. An earlier claim that an Arduino_GFX control build rendered a correct dark
   black was **wrong**. That sketch never enabled the backlight (GPIO1), so the
   unlit panel was measured and the "dark" reading was meaningless. Any colour
   judgement must assert the backlight first.
2. The panel path in `firmware/main/app_main.c` no longer uses esp_lcd. It now
   drives QSPI directly with 8-bit opcode + 24-bit address framing, `0x02` for
   register writes, `0x32`/`0x003C00` quad bursts in 2 KB chunks, and the vendor
   Arduino_GFX 1.4.4 init table.

Measured with that driver, against a neutral paper reference in the same frame:

| inversion | background (should be black) | note |
| --- | --- | --- |
| `0x21` on | white field, faint cyan text | inverted, washed out |
| `0x20` off | 163, 95, 175 magenta | not dark |

So the transfer is still wrong in a way that no setting tried has corrected.

## The one thing not yet done

The factory firmware renders a correct dark bar. Nothing in the register sets,
init tables, byte order, polarity, clock, chunking, framing or command line-mode
distinguishes it from ours any more. The remaining gap can only be closed by
**observing the actual QSPI traffic** of the working firmware — a cheap USB
logic analyser on CS/SCLK/D0-D3 while the factory image runs — and diffing that
against ours.

Alternative if no analyser is available: rebuild the display layer on the exact
stack the factory uses (Arduino framework + Arduino_GFX master + LVGL 8), which
is a bigger change than a driver port.

## Recommendation

The 7" JC1060P470C and 10.1" JC8012P4A1C are ESP32-P4 boards with RGB/MIPI
panels, which avoid this QSPI pixel-format class of problem entirely. Given the
effort already spent here, the pragmatic path is to target the 7" for the
product and treat the 4.3 as a bring-up board, keeping this record.

## Architecture matrix (latest builds)

The vendor's benchmark source revealed their architecture: LVGL 8.3.3 with
`LV_COLOR_16_SWAP 1`, flushed into an `Arduino_Canvas` (full-frame PSRAM buffer)
and sent once per frame with `gfx->flush()`. They never write partial windows.

That was tested against our custom QSPI driver, so both render modes and both
polarities are now covered:

| render mode | inversion | background (neutral paper reference) |
| --- | --- | --- |
| 40-line partial windows | `0x21` on | white, faint cyan text |
| 40-line partial windows | `0x20` off | 163, 95, 175 magenta |
| full-frame PSRAM burst | `0x21` on | 230, 255, 251 white |
| full-frame PSRAM burst | `0x20` off | 228, 173, 206 pink (paper overexposed) |

Neither mode nor polarity produces a dark background, so the render/flush
architecture is not the remaining variable either.

## Summary of everything eliminated

Register/init: two vendor init tables (1.4.4 and the factory's 94-entry one) plus
ESPHome's, byte for byte. `MADCTL` 0x00 / 0x08 / 0xC0 / 0xC8. Inversion on and
off. `0x3A`/`0x41` swept. `0x51` swept over its full range with no effect at all.

Transport: esp_lcd panel IO and a hand-written SPI driver using the vendor's exact
framing (8-bit opcode, 24-bit address, `0x02` registers, `0x32`/`0x003C00` quad
bursts). Command/address on 1 line and on 4 lines. Pixel opcode `0x3C` and `0x2C`.
2 KB chunks and 38 KB / 261 KB bursts. 8, 20 and 32 MHz.

Render path: LVGL 9 partial buffers and full-frame buffers, internal DMA RAM and
PSRAM, custom QSPI driver and esp_lcd. All 16 bit rotations x 2 polarities of the
pixel stream.

None of it renders dark. The factory firmware on this same panel does.

## Where it stands

`firmware/main/app_main.c` drives QSPI itself (no esp_lcd for the panel), renders
one full frame in PSRAM, and replays the factory batch from
`JC4827W543C_I.bin`. The UI is upright and stable. The background is still pink.
See the 2026-12-10 section below. The earlier "currently the 1.4.4 table" line
is out of date.

## Factory batch replay (2026-12-10)

The stock capacitive image `JC4827W543C_I.bin` (2,158,000 bytes, from
profi-max/JC4827W543_4.3inch_ESP32S3_board) contains an Arduino_GFX
`batchOperation` stream at file offset `0x1746cc`. Strings beside it name
`Arduino_ESP32QSPI.cpp` from Arduino_GFX-master and LVGL 8.3.7. The `0x07` byte
is the opcode `WRITE_C8_D8`, not a length and not part of the panel command.

Arduino_GFX opcodes in that stream:

| opcode | meaning |
| --- | --- |
| `0x00` | beginWrite |
| `0x07` | writeC8D8, then command, then one data byte |
| `0x0b` | endWrite |
| `0x0c` | delay, then one byte of milliseconds |

The tail `0b 0c 28 00 07 29 00 …` is endWrite, delay 40 ms, beginWrite, then
`0x29` / `0xE7` / `0x35`. It is not panel command `0x0C` with payload
`{0x28, 0x00}`. `firmware/components/esp_lcd_nv3041a` still sends that misread
command and is not on the running path. The batch never sends `0x20` or `0x21`.

`app_main.c` now runs software reset `0x01` and waits 120 ms (no reset pin is
wired; `Arduino_NV3041A::tftInit` does this), plays those 299 bytes with the
opcodes above, then sets `MADCTL` to `0xC0` so the UI stays upright. Pixel
continuations use a zeroed `spi_transaction_ext_t`, so the command, address and
dummy lengths are 0. `SPI_TRANS_CS_KEEP_ACTIVE` requires
`spi_device_acquire_bus` first.

Two flashes on 2026-12-10, USB camera (avfoundation device 0):

1. First image aborted in `lcd_pixels` (`ESP_ERR_INVALID_ARG`, "polling can't
   get buslock") because chip-select was held without acquiring the bus. The
   photo was a torn previous frame, green garbage along the bottom. Not a
   colour result.
2. After acquiring the bus, the app was rebuilt without `set-target` (that
   target step fullcleans; `firmware/scripts/build.sh` does it on every run)
   and flashed at `0x10000`. Serial had previously logged
   `NV3041A + GT911 + LVGL ready`. The camera then showed a stable frame:
   upright layout, white "Pineview" / "22.4°" text, pink background, and the
   "20 FPS, 25% CPU" counter on that same pink. Paper-referenced RGB was not
   remeasured; the field matches the earlier magenta/pink, not the factory
   firmware's dark bar.

The FPS corner used to look black while the rest looked pink. It does not now,
because full-frame mode blends that 50% black label on top of the screen fill.
That is not a second pixel value. A direct read of the full-frame buffer, before
the byte swap, at (2,2), (200,8), (8,180) and (8,250) logged
`bg before swap 0000 0000 0000 0000`. An earlier sample of `0x8430` was the
antialiased "22.4" glyph at the centre, not the background. The bytes we send
for black are zero. The pink is what this panel does with those zeros. The log
itself overflowed the 3584-byte main task stack and was removed; the measurement
stands.

Replaying the factory batch with the opcodes interpreted correctly did not turn
the background dark. `build.sh` calling `idf.py set-target` before every build
wipes `firmware/build/jc4827w543`; an incremental compile is
`idf.py -B firmware/build/jc4827w543 build`.

## Vendor package JC4827W543.zip (2026-12-10)

The package at `pan.jczn1688.com` (`HMI display/JC4827W543.zip`, 121,280,467
bytes) is the vendor's own bundle. Two things in it are easy to mix up.

`8-Burn operation/Burn files/JC4827W543C_I.bin` is byte-identical to the
profi-max copy already analysed (2,158,000 bytes, sha256
`41f1b26b3da14004a82e46594a3e94440012c220f46d7a3feaf20b02817b6a41`). That image
is not a new firmware.

`1-Demo/Demo_Arduino/2_1_LVGL_widgets/` is not this board. Its README names
JC4880P443C, and `esp_panel_board_custom_conf.h` selects a JD9165 on MIPI DSI
with the ESP32-P4 board photo. It does not initialise the 480×272 QSPI panel.

The init that is labeled for this IPS glass is
`latest initialization_4031A-01配IPS.docx` (same file as
`4-Driver_IC_Data_Sheet/4031A-01配IPS.docx`). It is not the table inside the
burn image. Differences that matter:

| | burn image `JC4827W543C_I.bin` | 4031A IPS document |
| --- | --- | --- |
| early | `0x3A`, `0x40`, `0x41`, `0x55=0x01`, `0x36=0x00` | `0xE7=0x10`, `0x35=0x01`, then `0x3A`, `0x40`, `0x41`. No `0x55`, no `0x36` |
| gamma | `0x80=0x03`, and `0xA2` / `0x85` written twice | `0xE5=0x05`, `0xE6=0x00`, `0x6E=0x14`, `0x80=0x04`, each gamma pair once |
| end | `0x11` with a `0x00` byte, delay 40 ms, `0x29`/`0xE7`/`0x35` each with `0x00` | `0xFF=0x00`, `0x11` with no data, delay 120 ms, `0x29` with no data |

`firmware/main/app_main.c` now sends the document, then `MADCTL 0xC0` so the UI
stays upright. That build is compiled and not flashed: the board was not on
USB when it finished.

## What the working screen actually is

Photos of the original firmware on this panel (2026-12-10) are the LVGL widgets
demo, not the burn image's touch-test bar. The screens are the icon menu
(Image, Button, Animation, Slider, Switch, Text, Progress bar, Chart), the
chart page, a city photo, and a keyboard reading "Happy New Year". The
background is dark. Red, green, yellow, blue and purple icons are saturated.
The corner reads `50 FPS` and `3% CPU`, on a dark patch.

That UI is `1-Demo/Demo_Arduino/3_3-3_TFT-LVGL-Widgets/LvglWidgets/LvglWidgets.ino`
in the vendor zip. It constructs:

- `Arduino_ESP32QSPI(45, 47, 21, 48, 40, 39)`
- `Arduino_NV3041A(..., rotation 0, IPS true)`, so the 1.4.4 init table, then
  `INVON`
- `Arduino_Canvas(480, 272, ...)` and `fillScreen(BLACK)` before LVGL starts
- backlight on GPIO 1
- LVGL draw buffer of 40 lines in internal RAM, flushed with
  `draw16bitBeRGBBitmap` when `LV_COLOR_16_SWAP` is set, then `gfx->flush()`
  because the canvas is on

That sketch was compiled unchanged from the supplier zip (Arduino_GFX 1.4.4,
LVGL 8.3.3, their `lv_conf.h` with `LV_COLOR_16_SWAP 1`, TouchLib for the GT911)
and flashed on 2026-12-12. Board options matched this module: ESP32-S3, 4 MB
flash, DIO 80 MHz, octal PSRAM, huge app partition. The weather app was
flashed over it after that check.

Looked at directly, the background is black and the text and images are clear.
The bench photo of the same frame looks olive because the LED is reflecting off
the white card and the glass. An earlier `0x21` test that went white was our
SPI driver, not this sketch.

The weather app now uses that 1.4.4 table and the same QSPI framing (GPIO chip
select, `writeC8D8`, split window, `0x32` pixel bursts). The first build
rebooted in a loop: the main task is 3584 bytes and the flush overflowed it,
which flashed the panel white. LVGL now runs on a 16 KB `ui` task.

With invert left off, the glass is white. A bare length-0 `0x21` and
`writeC8D8(0x21, 0x00)` both left a white background while the picture
updated. The first flush logged `px corner=0000 mid=8430`: the corner LVGL
sends is black, and `0x8430` is the antialiased temperature glyph. Byte
order cannot turn `0x0000` into white. `writeC8D8(0x21, 0x00)` is the wrong
shape for INVON, which takes no parameter. Sending `02 00 21 00` as a real
data phase also left the glass white, with the FPS counter still updating.
Framebuffer `0x0000` is what this panel paints white while it stays powered
across a USB reset. Inverting each RGB565 pixel (`^ 0xFFFF`) in `lcd_pixels`
made that image black, confirmed by eye on 2026-12-12, including after the
diagnostic log was removed.

A later full power cycle of the same firmware went white again. The supplier
sketch does not XOR pixels. It sends every no-parameter command, including
INVON and the window commands, as a length-0 command phase, and the glass is
black from a real power-on. The pixel XOR is removed and `lcd_write_command`
is that length-0 phase again. Confirm the background by eye after a power
cycle, not only after a USB reset. The UI
colour in `ui_init` is black (`0x000000`) with white text.

## Camera white balance (2026-12-12)

A still that looks like a solid white panel is the USB camera, not the glass.
With auto white balance on and exposure at the default 156 (15.6 ms) the
backlight clips. The camera is UVC `32e4:9422`. Lock it before judging colour:

- processing unit, white-balance auto off
- white-balance temperature 6500 K (`0x1964`)
- auto-exposure manual, exposure around 90 (9 ms), backlight compensation 0

At that setting the running weather UI is readable and the panel interior
measures about RGB 213, 155, 175. The same exposure at 2800 K measures about
181, 156, 244, so the white-balance control does move the recorded colour.
The firmware on the board for that photo was the previous stable build
(Pineview, 22.4°, about 26 FPS). It has since been replaced by the supplier
`LvglWidgets` sketch above.
