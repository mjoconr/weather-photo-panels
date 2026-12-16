# 7" UI assets (ESP32-P4 board, `jc1060p470`)

Everything here is generated or embedded; nothing is downloaded at build time.
Regenerate with `firmware/tools/gen_assets.js` (instructions in its header).

| Folder | What | Source | Licence |
|---|---|---|---|
| `fonts/` | Inter Regular / SemiBold / Bold as LVGL bitmap fonts (`inter_r15`, `inter_s20`, `inter_b32`, `inter_bn150` = Bold digits only), 4 bpp | [rsms/inter](https://github.com/rsms/inter) v3.19 OTF, converted with `lv_font_conv` | SIL Open Font License 1.1, see `fonts/OFL.txt` |
| `icons/` | weather icons (sun, moon, partly, cloud, rain, storm), compass rose and arrow, location pin | rasterised from the SVG in `preview/panel7/app.js` (same drawings as the preview), PNG | this repository (MIT) |
| `photos/` | four 1024x600 baseline JPEGs (sunny, rain, storm, night) with a JSON sidecar each | the sample backgrounds in `preview/panel7/backgrounds/`, resized and re-encoded | generated for this project, MIT; credit and licence are in each sidecar and shown in the on-screen caption |

Notes

- The glyph set is Basic Latin plus `© ° · – • ← ↑ → ↓`. The big-number fonts hold digits and `+ - . / : % ° –` only.
- The fonts are bitmap conversions of Inter (a modified version in OFL terms) and keep the name "Inter"; the OFL text and the upstream copyright notice are kept in `fonts/OFL.txt`.
- The photos are embedded in flash so the board works without a microSD card. They are the offline fallback: galah (or microSD) will replace them through the `photo_source_t` interface in `main/ui_photos.h`, with no UI change.

