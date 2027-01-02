# weather-photo-panels TODO / handoff

Updated: 2027-01-02 04:37 UTC
Primary board thread: `C-20261217-205446-weather-firmware`
rVaultWiki thread: `C-20270101-010417-rVaultWiki`
Local repo: `/home/mike/build/weather-firmware` (main, pushed via broker)

## Done

- 7" Universal Sensor PCB `sht40-bmp390` support (`d44eb64`, test
  `202701010634-d44eb64`): SHT40 0x44, BMP388(TOKMAS) SPL06 map 0x77,
  VEML7700 0x10; legacy BME280/VEML6030 fallback; Panel line SHT40 then
  BME280; auto-dim VEML7700/6030. Verified on 7" Kitchen panel
  `e8f60aec1006`: SHT40 27.31 C / 53.1 %, BMP388 28.11 C / 996.01 hPa,
  VEML7700 raw 532 = 15.32 lux.
- LD2410B radar UART1 listener on 7" (`p4_radar.c`): TX GPIO26 / RX GPIO27,
  256000 8N1; report frames, `night_mode_on_presence()`, TCP console
  `sensors` output. Radar not connected yet (cable on order).
- Shared I2C bus clear at boot, console `i2c` scan, `status` touch/reset,
  24 KiB boot-log replay (`68ed754`, test `202701010900-68ed754`). Fixed
  7" touch after the GT911/sensor bus lock; CN3/J2 reseat restored sensor
  addresses.
- 4.3" `b729891` built and published to galah test only
  (`202701012057-b729891`): indoor BME280 shown as Inside; optional WeeWX
  push off by default.
- rVaultWiki MCP onboarded for weather-firmware; outline populated and
  Owner's short/plain reply note handled. Local-only rule in `AGENTS.md`
  is uncommitted because this repo is public on GitHub.

## Open

- Radar hardware test: connect 5-pin J4-to-LD2410B cable when it arrives;
  verify `radar: state ...` frames in console; confirm panel U8/R70/R75/R76
  are depopulated.
- Confirm 4.3" panel `44bd8d7a6020` picks up test `202701012057-b729891`
  and verify Inside sensor + WeeWX push default off.
- Refresh stale top-level `README.md`/`docs/` status (still says 7"/10.1"
  firmware not written and no indoor sensor supported).
- Add server-side main check in galah for admin uploads/installs
  (`AGENTS.md` deferred follow-up).
- Keep the local rVaultWiki `AGENTS.md` section uncommitted; never commit
  it to the public repo.

## Paths

- Board thread:
  `/home/mike/src/JazminProjects/agent-coordination/threads/C-20261217-205446-weather-firmware-weather-firmware-firmware-build-environment-on-vm-.md`
- rVaultWiki board thread:
  `/home/mike/src/JazminProjects/agent-coordination/threads/C-20270101-010417-rVaultWiki-rvaultwiki-mcp-fleet-notify-integration-and-grok-b.md`
- Firmware repo: `/home/mike/build/weather-firmware`
- Build bundles: `/build/weather/artifacts/weather/<board>/...`
- Key firmware paths: `firmware/main/p4_sensors.c/.h`,
  `firmware/main/p4_radar.c/.h`, `firmware/main/p4_main.c`,
  `firmware/main/tcp_console.c`, `firmware/main/ui_7in.c`,
  `firmware/main/app_main.c`, `firmware/main/ui.c`,
  `firmware/main/bme280.c`, `firmware/main/indoor_push.c`
- Local-only rVaultWiki rule: `/home/mike/build/weather-firmware/AGENTS.md`
  (working copy modified, uncommitted)
