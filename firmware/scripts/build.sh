#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
FW="$ROOT/firmware"
BOARD=""
TEST_BUILD="${WEATHER_TEST_BUILD:-0}"

for arg in "$@"; do
  case "$arg" in
    --test-build) TEST_BUILD=1 ;;
    -h|--help)
      echo "usage: $0 [--test-build] [board]" >&2
      exit 0
      ;;
    -*) echo "error: unknown option '$arg'" >&2; exit 2 ;;
    *)
      if [[ -n "$BOARD" ]]; then
        echo "error: more than one board given ('$BOARD', '$arg')" >&2
        exit 2
      fi
      BOARD="$arg"
      ;;
  esac
done
BOARD="${BOARD:-jc4827w543}"
if [[ "$TEST_BUILD" != "0" && "$TEST_BUILD" != "1" ]]; then
  echo "error: WEATHER_TEST_BUILD must be 0 or 1" >&2
  exit 2
fi
export WEATHER_TEST_BUILD="$TEST_BUILD"

TEST_SHA=""
TEST_BRANCH=""
if [[ "$TEST_BUILD" == "1" ]]; then
  TEST_SHA="$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || echo unknown)"
  TEST_BRANCH="$(git -C "$ROOT" rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)"
  echo "TEST BUILD mode: SHA=$TEST_SHA branch=$TEST_BRANCH (unmerged/dirty allowed; USB or galah test OTA only)" >&2
  if [[ -n "$(git -C "$ROOT" status --porcelain -- firmware 2>/dev/null)" ]]; then
    echo "TEST BUILD mode: firmware/ has uncommitted changes" >&2
  fi
else
  # Main-only guard: fetch origin and refuse any commit not on origin/main.
  "$FW/scripts/main-guard.sh" "$ROOT" HEAD
fi

# All three boards build with ESP-IDF 6.1.1 (the 4.3" ESP32-S3 moved from 5.5.4).
IDF="${WEATHER_IDF_6:-$HOME/esp/esp-idf-6.1.1}"

case "$BOARD" in
  jc4827w543)
    TARGET="esp32s3"
    ;;
  jc1060p470|jc8012p4a1)
    TARGET="esp32p4"
    ;;
  *)
    echo "error: unknown board '$BOARD' (jc4827w543|jc1060p470|jc8012p4a1)" >&2
    exit 2
    ;;
esac

BUILD_DIR="${WEATHER_BUILD_DIR:-$FW/build/$BOARD}"
ARTIFACT_DIR="${WEATHER_ARTIFACT_DIR:-$HOME/build/artifacts/weather}"

if [[ ! -f "$IDF/export.sh" ]]; then
  echo "error: ESP-IDF not found at $IDF" >&2
  echo "set WEATHER_IDF_6 or install ESP-IDF 6.1.1." >&2
  exit 1
fi

# ESP-IDF 6.1 runs from its own Python 3.13 environment, which export.sh
# picks up from IDF_PYTHON_ENV_PATH. The default python3 may be too new.
export IDF_PYTHON_ENV_PATH="${WEATHER_IDF6_PYENV:-$HOME/.espressif/python_env/idf6.1_py3.13_env}"
if [[ ! -d "$IDF_PYTHON_ENV_PATH" ]]; then
  echo "error: ESP-IDF 6 Python environment not found at $IDF_PYTHON_ENV_PATH" >&2
  echo "run $IDF/install.sh $TARGET or set WEATHER_IDF6_PYENV." >&2
  exit 1
fi
# Keep each board's resolved components in its own build directory.
export DEPENDENCIES_LOCK="$BUILD_DIR/dependencies.lock"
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
if [[ "$TEST_BUILD" == "1" && "$WEATHER_VERSION" != *-test ]]; then
  WEATHER_VERSION="${WEATHER_VERSION}-test"
fi
export WEATHER_VERSION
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

BUNDLE="$(python3 "$FW/tools/make_flash_bundle.py" \
  --build-dir "$BUILD_DIR" \
  --board "$BOARD" \
  --target "$TARGET" \
  --repo-root "$ROOT" \
  --artifact-dir "$ARTIFACT_DIR")"
echo "bundle=$BUNDLE"
