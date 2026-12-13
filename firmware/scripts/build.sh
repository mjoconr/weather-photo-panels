#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
FW="$ROOT/firmware"
BOARD="${1:-jc4827w543}"

case "$BOARD" in
  jc4827w543)
    TARGET="esp32s3"
    IDF="${WEATHER_IDF_55:-$HOME/esp/esp-idf-5.5.4}"
    ;;
  jc1060p470)
    TARGET="esp32p4"
    IDF="${WEATHER_IDF_6:-$HOME/esp/esp-idf-6.1.0}"
    ;;
  jc8012p4a1)
    TARGET="esp32p4"
    IDF="${WEATHER_IDF_6:-$HOME/esp/esp-idf-6.1.0}"
    ;;
  *)
    echo "error: unknown board '$BOARD' (jc4827w543|jc1060p470|jc8012p4a1)" >&2
    exit 2
    ;;
esac

PYTHON="${WEATHER_PYTHON:-$HOME/.local/bin/python3.12}"
if [[ ! -x "$PYTHON" ]]; then
  PYTHON="$(command -v python3)"
fi
if ! "$PYTHON" -c 'import sys; raise SystemExit(0 if sys.version_info[:2] == (3, 12) else 1)'; then
  echo "error: ESP-IDF needs Python 3.12, found $("$PYTHON" --version 2>&1)" >&2
  echo "install python@3.12 and set WEATHER_PYTHON." >&2
  exit 1
fi

BUILD_DIR="${WEATHER_BUILD_DIR:-$FW/build/$BOARD}"
ARTIFACT_DIR="${WEATHER_ARTIFACT_DIR:-$HOME/build/artifacts/weather}"

if [[ ! -f "$IDF/export.sh" ]]; then
  echo "error: ESP-IDF not found at $IDF" >&2
  echo "set WEATHER_IDF_55 / WEATHER_IDF_6 or install ESP-IDF." >&2
  exit 1
fi

PY_BIN="$(mktemp -d "${TMPDIR:-/tmp}/weather-panel-py.XXXXXX")"
trap 'rm -rf "$PY_BIN"' EXIT
ln -s "$PYTHON" "$PY_BIN/python3"
ln -s "$PYTHON" "$PY_BIN/python"
export PATH="$PY_BIN:$PATH"
export IDF_PATH="$IDF"
# shellcheck disable=SC1090
source "$IDF/export.sh" >/dev/null

if ! command -v idf.py >/dev/null 2>&1; then
  echo "error: idf.py not on PATH after sourcing $IDF/export.sh" >&2
  exit 1
fi

mkdir -p "$BUILD_DIR"
export SDKCONFIG="$BUILD_DIR/sdkconfig"
export SDKCONFIG_DEFAULTS="$FW/sdkconfig.defaults;$FW/boards/$BOARD/sdkconfig.defaults"

echo "board=$BOARD target=$TARGET idf=$IDF"
echo "build=$BUILD_DIR"
cd "$FW"
idf.py -B "$BUILD_DIR" -D SDKCONFIG="$BUILD_DIR/sdkconfig" set-target "$TARGET"
idf.py -B "$BUILD_DIR" -D SDKCONFIG="$BUILD_DIR/sdkconfig" build

BUNDLE="$("$PYTHON" "$FW/tools/make_flash_bundle.py" \
  --build-dir "$BUILD_DIR" \
  --board "$BOARD" \
  --target "$TARGET" \
  --repo-root "$ROOT" \
  --artifact-dir "$ARTIFACT_DIR")"
echo "bundle=$BUNDLE"
