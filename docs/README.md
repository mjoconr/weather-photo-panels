# Project notes

Working notes written while the project was built. They are kept as a record,
not as a manual. Start with the top-level [README](../README.md),
[firmware/README.md](../firmware/README.md) and
[weather-sources/README.md](../weather-sources/README.md).

| File | What it is |
|---|---|
| [FIRMWARE-DECISIONS.md](FIRMWARE-DECISIONS.md) | Why ESP-IDF + LVGL 9, versions per board, delivery plan |
| [DISPLAY-BRINGUP-NOTES.md](DISPLAY-BRINGUP-NOTES.md) | Getting the 4.3″ NV3041A panel and GT911 touch working |
| [BUILD-MCP-HANDOFF.md](BUILD-MCP-HANDOFF.md) | Optional: letting an agent on another machine build and flash via the Mac |
| [BOM-FORECAST-HANDOFF.md](BOM-FORECAST-HANDOFF.md) | Spec for a `forecast.json` producer using the Australian Bureau of Meteorology feed |
| [DESIGN-7IN-JC1060P470.md](DESIGN-7IN-JC1060P470.md) | Design spec for the 7″ weather console: Open Photo + Scrim, four pages, weather-driven microSD backgrounds |
| [DESIGN-10IN-JC8012P4A1.md](DESIGN-10IN-JC8012P4A1.md) | Design spec for the 10.1″ photo frame: galah API, SD cache, weather strip, night blackout |
| [JC8012P4A1C_I_W_Y-NOTES.md](JC8012P4A1C_I_W_Y-NOTES.md) | Findings on the 10.1″ ESP32-P4 board, read from the vendor pack |
| `JC4827W543 Specifications-EN.pdf`, `User Manual?.pdf`, `model.txt`, `website` | Supplier material for the 4.3″ board |

These notes describe the author's own weather station (WeeWX at
`weather.example.com`, Lyndoch, South Australia) as the worked example. Substitute your
own source. The JSON they mention is specified in
[weather-sources/README.md](../weather-sources/README.md).

Supplier packs for other panels and zip archives are large, so they are listed
in `.gitignore`. If you download them, put them in this folder under the names
in `.gitignore` and they stay out of git.
