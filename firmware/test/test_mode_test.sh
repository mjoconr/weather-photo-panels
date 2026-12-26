#!/usr/bin/env bash
# Hermetic checks for test-mode/retired-path policy in the weather repo:
# - flash.sh --test-build accepts an unmerged/dirty bundle; --dry-run only.
# - flash.sh refuses the same bundle without test mode.
# - make refuses WEATHER_TEST_BUILD=1 for the galah server build.
# - install.sh refuses direct use and test mode.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Fake bundle with a manifest naming an unmerged commit and dirty tree.
mkdir -p "$TMP/bundle"
cat > "$TMP/bundle/manifest.json" <<'EOF'
{
  "schema": 1,
  "board": "jc1060p470",
  "target": "esp32p4",
  "app": "weather_panel.bin",
  "commit": "deadbeef1234",
  "branch": "agent/test",
  "version": "202612261200-deadbee-test",
  "dirty": true,
  "files": []
}
EOF
: > "$TMP/bundle/flash_args"

if ! "$ROOT/firmware/scripts/flash.sh" --board jc1060p470 --bundle "$TMP/bundle" --test-build --dry-run >"$TMP/f-t" 2>&1; then
  echo "FAIL  flash.sh --test-build --dry-run rejected a test bundle" >&2
  cat "$TMP/f-t" >&2
  exit 1
fi
grep -q "TEST BUILD mode" "$TMP/f-t" || { echo "FAIL  flash.sh did not log test mode" >&2; exit 1; }
echo "PASS  flash.sh --test-build accepts dirty/unmerged bundle (dry-run)"

if "$ROOT/firmware/scripts/flash.sh" --board jc1060p470 --bundle "$TMP/bundle" --dry-run >"$TMP/f-n" 2>&1; then
  echo "FAIL  flash.sh accepted a dirty bundle without test mode" >&2
  exit 1
fi
grep -q "refusing" "$TMP/f-n" || { echo "FAIL  flash.sh refusal message missing" >&2; exit 1; }
echo "PASS  flash.sh refuses dirty/unmerged bundle without test mode"

# A dirty bundle built WITHOUT test mode must not be accepted by --test-build.
mkdir -p "$TMP/bundle-nontest"
cat > "$TMP/bundle-nontest/manifest.json" <<'EOF'
{
  "schema": 1,
  "board": "jc1060p470",
  "target": "esp32p4",
  "app": "weather_panel.bin",
  "commit": "48246394c338",
  "branch": "main",
  "version": "202612261121-4824639d",
  "dirty": true,
  "files": []
}
EOF
: > "$TMP/bundle-nontest/flash_args"

if "$ROOT/firmware/scripts/flash.sh" --board jc1060p470 --bundle "$TMP/bundle-nontest" --test-build --dry-run >"$TMP/f-nt" 2>&1; then
  echo "FAIL  flash.sh --test-build accepted a dirty non-test bundle" >&2
  exit 1
fi
grep -q "refusing: --test-build given but bundle is not a test build" "$TMP/f-nt" || {
  echo "FAIL  non-test bundle refusal message missing" >&2
  cat "$TMP/f-nt" >&2
  exit 1
}
echo "PASS  flash.sh --test-build refuses dirty non-test bundle"

# test_build:false with a -test version must also be refused.
mkdir -p "$TMP/bundle-false"
sed 's/"version": "202612261200-deadbee-test"/"version": "202612261200-deadbee-test", "test_build": false/' \
  "$TMP/bundle/manifest.json" > "$TMP/bundle-false/manifest.json"
: > "$TMP/bundle-false/flash_args"
if "$ROOT/firmware/scripts/flash.sh" --board jc1060p470 --bundle "$TMP/bundle-false" --test-build --dry-run >"$TMP/f-false" 2>&1; then
  echo "FAIL  flash.sh --test-build accepted test_build:false" >&2
  exit 1
fi
grep -q "refusing: --test-build given but bundle is not a test build" "$TMP/f-false" || {
  echo "FAIL  test_build:false refusal message missing" >&2
  exit 1
}
echo "PASS  flash.sh --test-build refuses test_build:false"

if (cd "$ROOT/server/galah" && WEATHER_TEST_BUILD=1 make -s main-guard >"$TMP/m" 2>&1); then
  echo "FAIL  make accepted WEATHER_TEST_BUILD=1 for galah server build" >&2
  exit 1
fi
grep -q "test builds are not allowed for galah server" "$TMP/m" || {
  echo "FAIL  make refusal message missing" >&2
  cat "$TMP/m" >&2
  exit 1
}
echo "PASS  galah Makefile refuses test mode"

if "$ROOT/server/galah/deploy/install.sh" /bin/true >"$TMP/i" 2>&1; then
  echo "FAIL  install.sh accepted direct use" >&2
  exit 1
fi
grep -q "direct install retired" "$TMP/i" || { echo "FAIL  install.sh retirement message missing" >&2; exit 1; }
echo "PASS  install.sh refuses direct use"

if WEATHER_TEST_BUILD=1 "$ROOT/server/galah/deploy/install.sh" /bin/true >"$TMP/it" 2>&1; then
  echo "FAIL  install.sh accepted test mode" >&2
  exit 1
fi
grep -q "test builds are never allowed" "$TMP/it" || {
  echo "FAIL  install.sh test-mode refusal missing" >&2
  exit 1
}
echo "PASS  install.sh refuses test mode"
