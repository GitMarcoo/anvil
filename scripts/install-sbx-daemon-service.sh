#!/usr/bin/env bash
# Runs the Docker Sandboxes daemon (sandboxd) as its own systemd service for the
# anvil user, and lets running sessions survive Anvil restarts. Safe to re-run.
# Without it, the first sbx command Anvil runs starts the daemon inside
# anvil.service, so every Anvil restart or deploy (and any OOM kill) also kills
# the daemon and every sandbox. With it, Anvil re-adopts running sessions.
#
#   sudo ./scripts/install-sbx-daemon-service.sh
set -euo pipefail

if [[ "$(id -u)" -ne 0 ]]; then
  echo "Run with sudo: $0" >&2
  exit 1
fi
sbx_bin="$(command -v sbx || true)"
if [[ -z "$sbx_bin" ]]; then
  echo "sbx is not installed or not on PATH" >&2
  exit 1
fi
if ! id anvil >/dev/null 2>&1; then
  echo "the anvil service user does not exist" >&2
  exit 1
fi

cat > /etc/systemd/system/anvil-sbx-daemon.service <<EOF
[Unit]
Description=Docker Sandboxes daemon for Anvil
After=network-online.target docker.service containerd.service
Wants=network-online.target

[Service]
Type=simple
User=anvil
Group=anvil
ExecStart=${sbx_bin} daemon start
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF

install -d -m 0755 /etc/systemd/system/anvil.service.d
cat > /etc/systemd/system/anvil.service.d/20-sbx-daemon.conf <<'EOF'
[Unit]
Wants=anvil-sbx-daemon.service
After=anvil-sbx-daemon.service
EOF

systemctl daemon-reload
if ! systemctl is-active --quiet anvil-sbx-daemon.service; then
  # Stop a daemon that Anvil started inside its own cgroup, so the service owns it.
  sudo -u anvil "$sbx_bin" daemon stop >/dev/null 2>&1 || true
  systemctl enable --now anvil-sbx-daemon.service
  systemctl restart anvil.service
fi
systemctl --no-pager --lines=5 status anvil-sbx-daemon.service
