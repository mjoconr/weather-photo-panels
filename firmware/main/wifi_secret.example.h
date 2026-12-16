#pragma once

/* Copy this file to wifi_secret.h in the same directory. wifi_secret.h is
 * gitignored. Everything in it is optional.
 *
 * Wi-Fi: you can leave these empty and set the Wi-Fi from your phone instead
 * (the panel starts a "WeatherPanel-XXXX" hotspot; see firmware/README.md).
 * If you fill them in, they are only a first-boot seed: the firmware copies
 * them into flash (NVS) the first time it boots with these values, and after
 * that the saved network wins. A network chosen on the phone therefore
 * survives reboots. Changing these values and reflashing seeds them again
 * once. Older copies of this file used different names for these two
 * settings; those old names still work. */
#define WEATHER_PANEL_WIFI_SSID ""
#define WEATHER_PANEL_WIFI_PASSWORD ""

/* Optional: point the panel at your own weather JSON (see
 * weather-sources/README.md). Uncomment and edit. Leave all three unset to
 * keep the built-in defaults. An empty RSS URL disables the RSS fallback. */
/* #define WEATHER_DISPLAY_URL  "http://weather.example.lan/display.json" */
/* #define WEATHER_FORECAST_URL "http://weather.example.lan/forecast.json" */
/* #define WEATHER_RSS_URL      "" */

/* Optional, 7" board: galah photos as backgrounds, served landscape
 * (1024x600). Leave unset to use the microSD card or the embedded samples. */
/* #define GALAH_URL          "https://galah.example.com" */
/* #define GALAH_FRAME_TOKEN  "your-frame-token" */
/* GALAH_FRAME_TOKEN is optional: without it the panel shows a QR code to
 * pair with galah and keeps its own token in flash (firmware/README.md,
 * "Pairing with galah"). A paired token wins over GALAH_FRAME_TOKEN. */

/* Optional: over-the-air updates from galah. With GALAH_URL and
 * GALAH_FRAME_TOKEN set, the panel asks galah for new firmware after Wi-Fi
 * joins and every 4 hours (firmware/README.md, "Over-the-air updates").
 * The channel is "stable" (default) or "test". */
/* #define GALAH_OTA_CHANNEL  "stable" */

/* Optional: where to POST indoor BME280 readings, only when
 * CONFIG_WEATHER_INDOOR_PUSH is enabled (off by default). */
/* #define WEATHER_INDOOR_PUSH_URL    "http://weather.example.lan/indoor" */
/* #define WEATHER_INDOOR_PUSH_TOKEN  "change-me" */
/* #define WEATHER_INDOOR_PUSH_SENSOR "panel43" */
