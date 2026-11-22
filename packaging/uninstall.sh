#!/usr/bin/env bash
# Removes Anvil's services and program files. Data, configuration and the
# master key stay unless you pass --purge.
#
#   sudo ./uninstall.sh            remove the program, keep data
#   sudo ./uninstall.sh --purge    also delete /var/lib/anvil, /etc/anvil and the anvil account
set -euo pipefail

purge=0
case "${1:-}" in
  "") ;;
  --purge) purge=1 ;;
  -h|--help) sed -n '2,6p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
  *) echo "unknown option: $1" >&2; exit 2 ;;
esac
[[ "$(id -u)" -eq 0 ]] || { echo "run with sudo: sudo $0 $*" >&2; exit 1; }

if (( purge )) && [[ -t 0 ]]; then
  echo "This deletes every workspace, sandbox, account and stored key in /var/lib/anvil and /etc/anvil."
  read -r -p "Type 'purge' to continue: " answer
  [[ "$answer" == purge ]] || { echo "Cancelled."; exit 1; }
fi

for unit in anvil-update.timer anvil-update.path anvil-update.service anvil-update-auto.service anvil.service anvil-sbx-daemon.service; do
  systemctl disable --now "$unit" >/dev/null 2>&1 || true
  rm -f "/etc/systemd/system/$unit"
done
rm -rf /etc/systemd/system/anvil.service.d
systemctl daemon-reload
rm -f /usr/local/bin/anvil /usr/local/sbin/anvil-update
rm -rf /opt/anvil /var/lib/anvil-update
echo "Removed the Anvil services and /opt/anvil."

if (( purge )); then
  pkill -u anvil >/dev/null 2>&1 || true
  rm -rf /var/lib/anvil /etc/anvil
  userdel anvil >/dev/null 2>&1 || true
  echo "Removed /var/lib/anvil, /etc/anvil and the anvil account."
else
  echo "Kept /var/lib/anvil (database, workspaces, sbx state) and /etc/anvil (settings, master key)."
fi
