#!/usr/bin/env bash
# Install/upgrade galah on Debian 13 (run as root on galah.example.com).
# Usage: sudo ./install.sh /path/to/galah-linux-amd64
set -euo pipefail
BIN="${1:?usage: install.sh /path/to/galah-linux-amd64}"
HERE="$(cd "$(dirname "$0")" && pwd)"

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
