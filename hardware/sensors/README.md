# Sensors

The Guition panels have a display, Wi-Fi and touch, but **no thermometer or
barometer**. The firmware wants inside temperature, inside humidity and
pressure. If your weather source does not provide them, the panel shows
labelled placeholder values (see [../../weather-sources/README.md](../../weather-sources/README.md)).

| File | What it is |
|---|---|
| `XC3702_datasheetMain_81990.pdf` | Bosch **BMP180** digital pressure sensor datasheet |
| `XC3702_manualMain_111913.pdf` | Manual for the XC3702 module (Jaycar part number; BMP085/BMP180 style I²C board, address 0x77) |

Not done yet: the sensor is not wired and the firmware has no sensor driver.
Planned cable order, the same on every board: **1 GND, 2 3.3V, 3 SCL, 4 SDA**
(4.3" P5: SCL IO17, SDA IO18; 7" CN3 and 10.1" CN4: SCL GPIO8, SDA GPIO7).
A BME280
(temperature, humidity and pressure) is the plan on paper, because the BMP180
measures only temperature and pressure. Which I²C pins are free depends on the
board. The 4.3″ firmware already uses GPIO 8 and 4 for the touch controller.
Pressure from a station-level sensor must be reduced to sea level before display.
