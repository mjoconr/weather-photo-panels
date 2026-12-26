#!/usr/bin/env bash
# Install/upgrade galah on Debian 13 (run as root on galah.example.com).
# Usage: sudo ./install.sh /path/to/galah-linux-amd64
set -euo pipefail
BIN="${1:?usage: install.sh /path/to/galah-linux-amd64}"
HERE="$(cd "$(dirname "$0")" && pwd)"

cat >&2 <<'EOF'
WARNING: direct server/galah/deploy/install.sh is retired for fleet use.
Use the guarded agent-comms/scripts/galah-deploy wrapper on VM 202 instead.
Direct install bypasses the main-only commit check. For bootstrap/emergency
only, set GALAH_ALLOW_DIRECT_INSTALL=1.
EOF
if [[ "${WEATHER_TEST_BUILD:-0}" == "1" ]]; then
  echo "refusing: test builds are never allowed for galah server installs" >&2
  exit 1
fi
if [[ "${GALAH_ALLOW_DIRECT_INSTALL:-0}" != "1" ]]; then
  echo "refusing: direct install retired; use galah-deploy (or GALAH_ALLOW_DIRECT_INSTALL=1 for bootstrap)" >&2
  exit 1
fi

id galah >/dev/null 2>&1 || useradd --system --home-dir /var/lib/galah --shell /usr/sbin/nologin galah
install -d -o galah -g galah -m 0750 /var/lib/galah
install -d -m 0755 /etc/galah
[ -f /etc/galah/galah.env ] || install -m 0640 -o root -g galah "$HERE/galah.env.example" /etc/galah/galah.env
install -m 0755 "$BIN" /usr/local/bin/galah
install -m 0644 "$HERE/galah.service" /etc/systemd/system/galah.service
systemctl daemon-reload
systemctl enable galah.service
systemctl restart galah.service
sleep 1
systemctl --no-pager --lines=5 status galah.service || true
curl -fsS http://127.0.0.1:8080/healthz && echo
