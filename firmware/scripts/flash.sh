#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
BOARD="jc4827w543"
PORT=""
BUNDLE=""
ERASE=0
DRY_RUN=0
TEST_BUILD="${WEATHER_TEST_BUILD:-0}"
ARTIFACT_DIR="${WEATHER_ARTIFACT_DIR:-$HOME/build/artifacts/weather}"

usage() {
  echo "usage: $0 --board <board> [--port /dev/cu.xxx] [--bundle PATH] [--erase] [--test-build] [--dry-run]" >&2
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --board) BOARD="${2:-}"; shift 2 ;;
    --port)  PORT="${2:-}"; shift 2 ;;
    --bundle) BUNDLE="${2:-}"; shift 2 ;;
    --erase) ERASE=1; shift ;;
    --test-build) TEST_BUILD=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "error: unknown argument '$1'" >&2; usage; exit 2 ;;
  esac
done

if [[ "$TEST_BUILD" != "0" && "$TEST_BUILD" != "1" ]]; then
  echo "error: WEATHER_TEST_BUILD must be 0 or 1" >&2
  exit 2
fi

case "$BOARD" in
  jc4827w543) CHIP="esp32s3" ;;
  jc1060p470|jc8012p4a1) CHIP="esp32p4" ;;
  *) echo "error: unknown board '$BOARD'" >&2; exit 2 ;;
esac

if [[ -z "$BUNDLE" ]]; then
  BUNDLE="$(ls -dt "$ARTIFACT_DIR/$BOARD"/*/ 2>/dev/null | head -1 || true)"
  BUNDLE="${BUNDLE%/}"
fi
if [[ -z "$BUNDLE" || ! -d "$BUNDLE" ]]; then
  echo "error: no flash bundle for '$BOARD' under $ARTIFACT_DIR/$BOARD" >&2
  exit 1
fi
if [[ ! -f "$BUNDLE/flash_args" || ! -f "$BUNDLE/manifest.json" ]]; then
  echo "error: bundle is incomplete: $BUNDLE" >&2
  exit 1
fi

PYTHON="${WEATHER_PYTHON:-$HOME/.local/bin/python3.12}"
if [[ ! -x "$PYTHON" ]]; then
  PYTHON="$(command -v python3)"
fi

"$PYTHON" - "$BUNDLE/manifest.json" "$BOARD" "$BUNDLE" <<'PY'
import hashlib
import json
import pathlib
import sys

manifest_path, board, bundle = sys.argv[1:4]
manifest = json.loads(pathlib.Path(manifest_path).read_text())
if manifest.get("board") != board:
    raise SystemExit(f"error: bundle is for {manifest.get('board')!r}, not {board!r}")
for item in manifest.get("files", []):
    path = pathlib.Path(bundle) / item["name"]
    if not path.is_file():
        raise SystemExit(f"error: missing {path}")
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    if digest != item["sha256"]:
        raise SystemExit(f"error: checksum mismatch for {path}")
print(f"verified {len(manifest.get('files', []))} files in {bundle}")
PY

DIRTY="$("$PYTHON" - "$BUNDLE/manifest.json" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
print("1" if m.get("dirty") else "0")
PY
)"
COMMIT="$("$PYTHON" - "$BUNDLE/manifest.json" <<'PY'
import json, sys
print(json.load(open(sys.argv[1])).get("commit", ""))
PY
)"
BRANCH="$("$PYTHON" - "$BUNDLE/manifest.json" <<'PY'
import json, sys
print(json.load(open(sys.argv[1])).get("branch", ""))
PY
)"
VERSION="$("$PYTHON" - "$BUNDLE/manifest.json" <<'PY'
import json, sys
print(json.load(open(sys.argv[1])).get("version", ""))
PY
)"
TEST_BUILD_FLAG="$("$PYTHON" - "$BUNDLE/manifest.json" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
if "test_build" in m:
    print("1" if m.get("test_build") else "0")
else:
    print("")
PY
)"
if [[ -z "$COMMIT" || "$COMMIT" == "unknown" ]]; then
  echo "error: refusing: bundle has no commit in manifest.json" >&2
  exit 1
fi
if [[ "$DIRTY" == "1" && "$TEST_BUILD" != "1" ]]; then
  echo "error: refusing: bundle was built from a dirty tree (use --test-build for USB testing)" >&2
  exit 1
fi
if [[ "$TEST_BUILD" == "1" ]]; then
  # Test mode may only flash a bundle that was actually built as a test build:
  # its version must end in -test, and test_build (when present) must be true.
  if [[ "$VERSION" != *-test || "$TEST_BUILD_FLAG" == "0" ]]; then
    echo "error: refusing: --test-build given but bundle is not a test build (rebuild with build.sh --test-build)" >&2
    exit 1
  fi
  echo "TEST BUILD mode: allowing unmerged/dirty bundle SHA=$COMMIT branch=${BRANCH:-unknown} version=${VERSION:-unknown} (USB only)" >&2
else
  "$ROOT/firmware/scripts/main-guard.sh" "$ROOT" "$COMMIT"
fi

if [[ "$DRY_RUN" == "1" ]]; then
  echo "dry-run: bundle and guard OK for $BOARD; would flash ${BUNDLE}"
  exit 0
fi

if [[ -z "$PORT" ]]; then
  echo "error: --port is required" >&2
  usage
  exit 2
fi
if [[ ! "$PORT" =~ ^/dev/cu\.[A-Za-z0-9._-]+$ ]]; then
  echo "error: unsafe port '$PORT' (expected /dev/cu.*)" >&2
  exit 2
fi
if [[ ! -e "$PORT" ]]; then
  echo "error: serial device '$PORT' does not exist" >&2
  exit 2
fi

if [[ "$CHIP" == "esp32p4" ]] && command -v esptool >/dev/null 2>&1; then
  # esptool 5 (ESP-IDF 6). Its resets are spelled with hyphens.
  ESPTOOL=(esptool)
elif command -v esptool.py >/dev/null 2>&1; then
  ESPTOOL=(esptool.py)
elif "$PYTHON" -c 'import esptool' >/dev/null 2>&1; then
  ESPTOOL=("$PYTHON" -m esptool)
else
  echo "error: esptool not found; source the ESP-IDF export.sh or install esptool" >&2
  exit 1
fi

cd "$BUNDLE"
if [[ "$ERASE" == "1" ]]; then
  "${ESPTOOL[@]}" --chip "$CHIP" -p "$PORT" -b 460800 erase_flash
fi
if [[ "$CHIP" == "esp32p4" ]]; then
  # The P4 board's USB reset (RTS) drops it into download mode, so reset it
  # with the watchdog instead.
  "${ESPTOOL[@]}" --chip "$CHIP" -p "$PORT" -b 460800 \
    --before default-reset --after watchdog-reset \
    write-flash @flash_args
else
  "${ESPTOOL[@]}" --chip "$CHIP" -p "$PORT" -b 460800 \
    --before default_reset --after hard_reset \
    write_flash @flash_args
fi
