#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
FW="$ROOT/firmware"
BOARD="${1:-jc4827w543}"

case "$BOARD" in
  jc4827w543)
    TARGET="esp32s3"
    IDF="${WEATHER_IDF_55:-$HOME/esp/esp-idf-5.5.4}"
    IDF_MAJOR=5
    ;;
  jc1060p470)
    TARGET="esp32p4"
    IDF="${WEATHER_IDF_6:-$HOME/esp/esp-idf-6.1.1}"
    IDF_MAJOR=6
    ;;
  jc8012p4a1)
    echo "error: no firmware for jc8012p4a1 yet" >&2
    exit 2
    ;;
  *)
    echo "error: unknown board '$BOARD' (jc4827w543|jc1060p470)" >&2
    exit 2
    ;;
esac

BUILD_DIR="${WEATHER_BUILD_DIR:-$FW/build/$BOARD}"
ARTIFACT_DIR="${WEATHER_ARTIFACT_DIR:-$HOME/build/artifacts/weather}"

if [[ ! -f "$IDF/export.sh" ]]; then
  echo "error: ESP-IDF not found at $IDF" >&2
  echo "set WEATHER_IDF_55 / WEATHER_IDF_6 or install ESP-IDF." >&2
  exit 1
fi

PYTHON="${WEATHER_PYTHON:-$HOME/.local/bin/python3.12}"
if [[ ! -x "$PYTHON" ]]; then
  PYTHON="$(command -v python3)"
fi

if [[ "$IDF_MAJOR" == "5" ]]; then
  # ESP-IDF 5.5 wants Python 3.12 and the default python3 is newer.
  if ! "$PYTHON" -c 'import sys; raise SystemExit(0 if sys.version_info[:2] == (3, 12) else 1)'; then
    echo "error: ESP-IDF needs Python 3.12, found $("$PYTHON" --version 2>&1)" >&2
    echo "install python@3.12 and set WEATHER_PYTHON." >&2
    exit 1
  fi
  PY_BIN="$(mktemp -d "${TMPDIR:-/tmp}/weather-panel-py.XXXXXX")"
  trap 'rm -rf "$PY_BIN"' EXIT
  ln -s "$PYTHON" "$PY_BIN/python3"
  ln -s "$PYTHON" "$PY_BIN/python"
  export PATH="$PY_BIN:$PATH"
  # A leftover ESP-IDF 6 environment in this shell would break the 5.5 export.
  unset IDF_PYTHON_ENV_PATH
else
  # ESP-IDF 6.1 runs from its own Python 3.13 environment, which export.sh
  # picks up from IDF_PYTHON_ENV_PATH. The default python3 may be too new.
  export IDF_PYTHON_ENV_PATH="${WEATHER_IDF6_PYENV:-$HOME/.espressif/python_env/idf6.1_py3.13_env}"
  if [[ ! -d "$IDF_PYTHON_ENV_PATH" ]]; then
    echo "error: ESP-IDF 6 Python environment not found at $IDF_PYTHON_ENV_PATH" >&2
    echo "run $IDF/install.sh esp32p4 or set WEATHER_IDF6_PYENV." >&2
    exit 1
  fi
  # Keep this board's resolved components apart from the 4.3 inch build's.
  export DEPENDENCIES_LOCK="$BUILD_DIR/dependencies.lock"
fi
export IDF_PATH="$IDF"
# shellcheck disable=SC1090
source "$IDF/export.sh" >/dev/null

if ! command -v idf.py >/dev/null 2>&1; then
  echo "error: idf.py not on PATH after sourcing $IDF/export.sh" >&2
  exit 1
fi

mkdir -p "$BUILD_DIR"
export SDKCONFIG="$BUILD_DIR/sdkconfig"
export WEATHER_BOARD="$BOARD"
export SDKCONFIG_DEFAULTS="$FW/sdkconfig.defaults;$FW/boards/$BOARD/sdkconfig.defaults"

echo "board=$BOARD target=$TARGET idf=$IDF"
echo "build=$BUILD_DIR"
cd "$FW"
# Firmware version for OTA (see firmware/CMakeLists.txt): UTC build stamp and
# commit, plus "d" when firmware/ has uncommitted changes.
if [[ -z "${WEATHER_VERSION:-}" ]]; then
  commit="$(git -C "$ROOT" rev-parse --short=7 HEAD 2>/dev/null || echo nogit)"
  dirty=""
  if [[ -n "$(git -C "$ROOT" status --porcelain -- firmware 2>/dev/null)" ]]; then
    dirty="d"
  fi
  WEATHER_VERSION="$(date -u +%Y%m%d%H%M)-${commit}${dirty}"
fi
echo "version=$WEATHER_VERSION"
# set-target wipes the build directory. WEATHER_FAST=1 skips it when the
# directory is already configured for this target (incremental rebuilds); it
# does not re-apply edits to sdkconfig.defaults.
if [[ "${WEATHER_FAST:-0}" == "1" && -f "$BUILD_DIR/CMakeCache.txt" ]] \
   && grep -q "^IDF_TARGET:STRING=$TARGET" "$BUILD_DIR/CMakeCache.txt"; then
  echo "WEATHER_FAST=1: skipping set-target"
else
  idf.py -B "$BUILD_DIR" -D SDKCONFIG="$BUILD_DIR/sdkconfig" -D WEATHER_BOARD="$BOARD" set-target "$TARGET"
fi
idf.py -B "$BUILD_DIR" -D SDKCONFIG="$BUILD_DIR/sdkconfig" -D WEATHER_BOARD="$BOARD" -D WEATHER_VERSION="$WEATHER_VERSION" build

BUNDLE="$("$PYTHON" "$FW/tools/make_flash_bundle.py" \
  --build-dir "$BUILD_DIR" \
  --board "$BOARD" \
  --target "$TARGET" \
  --repo-root "$ROOT" \
  --artifact-dir "$ARTIFACT_DIR")"
echo "bundle=$BUNDLE"
