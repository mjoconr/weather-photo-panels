# esp_lcd_jd9365 (vendored)

JD9365 MIPI-DSI panel driver for the 10.1" JC8012P4A1C board.

- Source: Espressif's `esp_lcd_jd9365` 2.0.2 as shipped in the board supplier's
  ESP-IDF 6.0.2 "P4V3x" demo pack (`common_components/lcd/`). One change for ESP-IDF 6.1:
  `panel_dev_config->color_space` is now `rgb_ele_order`.
- Licence: Apache-2.0, Espressif Systems (see the SPDX headers).
- The board's init table is in `firmware/boards/jc8012p4a1/jd9365_init.inc`
  and is passed in through `jd9365_vendor_config_t.init_cmds`.

Vendored rather than fetched so the 10.1" build needs nothing from the vendor
pack, and so the other boards' dependencies do not change. Built only when
`WEATHER_BOARD=jc8012p4a1`.
