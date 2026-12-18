# esp_lcd_touch_gsl3680 (vendored)

Silead GSL3680 capacitive touch driver for the 10.1" JC8012P4A1C board
(I2C address 0x40, reset GPIO22, interrupt GPIO21 on that board).

- Source: the board supplier's (Guition) ESP-IDF 6.0.2 "P4V3x" demo pack,
  `common_components/esp_lcd_touch_gsl3680/`.
- Change: `read_data` read 44 bytes into a 24-byte stack buffer; the buffer
  is now 44 bytes. Nothing else.
- `include/esp_lcd_touch_gsl3680.h` holds the controller firmware table
  (`GSLX680_FW`) that is written to the chip on every start. It carries no
  licence statement.
- `gsl_point_id.c` is Silead's finger-tracking code and is licensed
  **GPL-2.0-or-later** (see its header). The rest of this repository is MIT:
  check before publishing firmware images built with it.

Built only when `WEATHER_BOARD=jc8012p4a1`.
