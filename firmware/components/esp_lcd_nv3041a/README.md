# esp_lcd_nv3041a

Board-local ESP-IDF `esp_lcd` driver for the Guition JC4827W543's
**NV3041A QSPI** panel.

- Adapted from the `78/xiaozhi-esp32` board support
  (`main/boards/guition/jc4827w543/esp_lcd_nv3041a.{c,h}`), MIT licensed.
- The init table and QSPI command framing come from the vendor Arduino_GFX
  `Arduino_NV3041A` driver.
- The panel expects **big-endian RGB565** pixel bytes over QSPI.
- `reset_gpio_num = -1`: the JC4827W543 does not wire the panel reset.

The driver is used by `firmware/main/app_main.c` with:

- QSPI: CS 45, SCLK 47, D0-D3 21/48/40/39
- 32 MHz
- Backlight: GPIO1, active high
- IPS colour inversion enabled
