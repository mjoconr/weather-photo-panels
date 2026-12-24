/* tcp_console.h: LAN-only TCP log and dev console for the P4 panels.
 * Compiled in only when WEATHER_DEV_CONSOLE is 1 (default); see tcp_console.c. */
#pragma once

/* Hooks the log output once (USB serial keeps working unchanged) and starts a
 * low-priority task that listens on TCP port 2323 only while galah serves the
 * test channel. Call after station_start(). Never fails the caller: it only
 * logs. A no-op when WEATHER_DEV_CONSOLE=0. */
void tcp_console_start(void);
