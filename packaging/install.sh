#!/usr/bin/env bash
# Installs or upgrades Anvil from an extracted release bundle. Safe to re-run:
# configuration, the master key and data are created once and never replaced.
#
#   sudo ./install.sh                  check prerequisites, install and start
#   sudo ./install.sh --install-deps   also install git, Docker Engine and sbx
#
# Run ./install.sh --help for all options.
set -euo pipefail

bundle="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
install_deps=0
start=1
port=8080
docker_user=""
auto_update=""

usage() {
  cat <<'EOF'
Usage: sudo ./install.sh [options]

  --install-deps        Install missing prerequisites: git, curl, acl and, through
                        Docker's get.docker.com script, Docker Engine and sbx.
  --port PORT           Port Anvil listens on (first install only; default 8080).
  --docker-user NAME    Sign sbx in to Docker as NAME, reading a Docker personal
                        access token from DOCKER_PAT. Without it, run sbx login
                        afterwards as the installer explains.
  --auto-update         Install new releases automatically (checked daily). Admins
                        can also turn this on and off in Settings → Updates.
  --no-start            Install without starting or restarting the services.
  -h, --help            Show this help.
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --install-deps) install_deps=1 ;;
    --port) port="${2:?--port needs a value}"; shift ;;
    --docker-user) docker_user="${2:?--docker-user needs a value}"; shift ;;
    --auto-update) auto_update=true ;;
    --no-start) start=0 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

say() { printf '\033[1m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }

[[ "$(id -u)" -eq 0 ]] || die "run with sudo: sudo $0 $*"
[[ "$(uname -s)" == Linux ]] || die "Anvil installs on Linux only"
command -v systemctl >/dev/null && [[ -d /run/systemd/system ]] || die "systemd is required"
[[ "$port" =~ ^[0-9]+$ ]] && (( port > 0 && port < 65536 )) || die "invalid port: $port"
[[ -x "$bundle/anvil" && -f "$bundle/ui/index.html" && -f "$bundle/systemd/anvil.service" ]] || die "run this from an extracted Anvil release bundle"

version="$(cat "$bundle/VERSION" 2>/dev/null || echo dev)"
case "$(uname -m)" in
  x86_64|amd64) host_arch=amd64 ;;
  aarch64|arm64) host_arch=arm64 ;;
  *) host_arch="$(uname -m)" ;;
esac
bundle_arch="$(cat "$bundle/ARCH" 2>/dev/null || echo "$host_arch")"
[[ "$bundle_arch" == "$host_arch" ]] || die "this bundle is for linux-$bundle_arch, but this machine is linux-$host_arch"

# --- Prerequisites ----------------------------------------------------------

pkg_install() {
  if command -v apt-get >/dev/null; then
    DEBIAN_FRONTEND=noninteractive apt-get update -q
    DEBIAN_FRONTEND=noninteractive apt-get install -y -q "$@"
  elif command -v dnf >/dev/null; then
    dnf install -y -q "$@"
  else
    die "no apt-get or dnf here; install these yourself: $*"
  fi
}

missing=()
for tool in git curl setfacl; do
  command -v "$tool" >/dev/null || missing+=("$tool")
done
if (( ${#missing[@]} )); then
  if (( install_deps )); then
    say "Installing ${missing[*]}"
    packages=()
    for tool in "${missing[@]}"; do
      case "$tool" in setfacl) packages+=(acl) ;; *) packages+=("$tool") ;; esac
    done
    pkg_install ca-certificates "${packages[@]}"
  else
    die "missing ${missing[*]}. Install them, or re-run with --install-deps"
  fi
fi

if ! command -v sbx >/dev/null; then
  (( install_deps )) || die "Docker Sandboxes (sbx) is not installed. Re-run with --install-deps, or see https://docs.docker.com/ai/sandboxes/install/"
  command -v apt-get >/dev/null || die "sbx has a packaged install for Ubuntu only. Install it from https://github.com/docker/sbx-releases, then re-run"
  if command -v docker >/dev/null; then
    say "Installing Docker Sandboxes (sbx)"
    curl -fsSL https://get.docker.com | REPO_ONLY=1 sh
    pkg_install docker-sbx
  else
    say "Installing Docker Engine and Docker Sandboxes (sbx)"
    curl -fsSL https://get.docker.com | SBX=1 sh
  fi
fi
sbx_bin="$(command -v sbx)" || die "sbx is still not on PATH"

if ! command -v docker >/dev/null; then
  if (( install_deps )); then
    say "Installing Docker Engine"
    curl -fsSL https://get.docker.com | sh
  else
    warn "Docker Engine is not installed. Workspaces work without it; building Environments needs it (--install-deps installs it)."
  fi
fi

if [[ ! -e /dev/kvm ]]; then
  warn "/dev/kvm is missing: sandboxes are microVMs and need KVM. On a VM, turn on nested virtualization for it."
fi

# --- Service account and directories ----------------------------------------

if ! id anvil >/dev/null 2>&1; then
  say "Creating the anvil service account"
  useradd --system --user-group --home-dir /var/lib/anvil --shell /usr/sbin/nologin anvil
fi
for group in kvm docker; do
  if getent group "$group" >/dev/null && ! id -nG anvil | grep -w "$group" >/dev/null; then
    usermod -aG "$group" anvil
  fi
done
install -d -o anvil -g anvil -m 0750 /var/lib/anvil /var/lib/anvil/workspaces /var/lib/anvil/update
install -d -m 0755 /etc/anvil /opt/anvil /opt/anvil/releases /var/lib/anvil-update

if [[ ! -f /etc/anvil/master.key ]]; then
  ( umask 077; head -c 32 /dev/urandom | base64 > /etc/anvil/master.key )
  created_key=1
fi
chown anvil:anvil /etc/anvil/master.key
chmod 0600 /etc/anvil/master.key

if [[ ! -f /etc/anvil/anvil.env ]]; then
  # 32 symbols, so each random byte maps without bias; same format as Anvil's own codes.
  alphabet=ABCDEFGHJKLMNPQRSTUVWXYZ23456789
  setup_code=""
  for byte in $(od -An -N12 -tu1 /dev/urandom); do
    (( ${#setup_code} == 4 || ${#setup_code} == 9 )) && setup_code+="-"
    setup_code+="${alphabet:byte%32:1}"
  done
  sed -e "s/@SETUP_CODE@/$setup_code/" -e "s/^ANVIL_SERVE_ADDRESS=:8080$/ANVIL_SERVE_ADDRESS=:$port/" \
    "$bundle/anvil.env.example" > /etc/anvil/anvil.env
  chown root:anvil /etc/anvil/anvil.env
  chmod 0640 /etc/anvil/anvil.env
  say "Wrote /etc/anvil/anvil.env"
fi
# Where updates come from. Root-owned: Anvil can ask for an update but not change the source.
if [[ ! -f /etc/anvil/update.conf ]]; then
  {
    echo "# Anvil installs releases from this repository (GitHub, Forgejo or Gitea): sudo anvil-update check"
    echo "ANVIL_UPDATE_REPO=$(cat "$bundle/UPDATE_REPO" 2>/dev/null || true)"
    echo "# true: install new releases daily. Also switchable in Settings → Updates."
    echo "ANVIL_AUTO_UPDATE=${auto_update:-false}"
  } > /etc/anvil/update.conf
  chmod 0644 /etc/anvil/update.conf
elif [[ -n "$auto_update" ]]; then
  sed -i 's/^ANVIL_AUTO_UPDATE=.*/ANVIL_AUTO_UPDATE=true/' /etc/anvil/update.conf
fi

# The configured port wins on upgrades.
port="$(sed -n 's/^ANVIL_SERVE_ADDRESS=.*:\([0-9]*\)$/\1/p' /etc/anvil/anvil.env | tail -1)"
port="${port:-8080}"

# --- Release ----------------------------------------------------------------

previous=""
if [[ -L /opt/anvil/current ]]; then
  previous="$(readlink /opt/anvil/current)"
fi
release_dir="/opt/anvil/releases/${version}-$(date +%Y%m%d%H%M%S)"
say "Installing Anvil $version to $release_dir"
stage="$(mktemp -d /opt/anvil/releases/.stage.XXXXXX)"
trap 'rm -rf -- "$stage"' EXIT
install -m 0755 "$bundle/anvil" "$stage/anvil"
cp -R "$bundle/ui" "$stage/ui"
printf '%s\n' "$version" > "$stage/VERSION"
# Root-owned, so the service account can't change programs that root runs.
chown -R root:root "$stage"
chmod -R u=rwX,go=rX "$stage"
mv "$stage" "$release_dir"
trap - EXIT
ln -sfn "$release_dir" /opt/anvil/current.next
mv -Tf /opt/anvil/current.next /opt/anvil/current
ln -sfn /opt/anvil/current/anvil /usr/local/bin/anvil

# Keep the three newest releases for rolling back by hand.
ls -1dt /opt/anvil/releases/*/ 2>/dev/null | tail -n +4 | while read -r old; do
  [[ "$(readlink -f /opt/anvil/current)/" == "$old" ]] || rm -rf -- "$old"
done

# A hand-written unit from before the installer is kept next to the new one.
if [[ -f /etc/systemd/system/anvil.service ]] && ! cmp -s "$bundle/systemd/anvil.service" /etc/systemd/system/anvil.service; then
  cp /etc/systemd/system/anvil.service "/etc/systemd/system/anvil.service.bak-$(date +%Y%m%d%H%M%S)"
  warn "replaced /etc/systemd/system/anvil.service; the previous one is saved next to it as .bak-*"
fi
install -m 0644 "$bundle/systemd/anvil.service" /etc/systemd/system/anvil.service
sed "s|@SBX@|$sbx_bin|" "$bundle/systemd/anvil-sbx-daemon.service" > /etc/systemd/system/anvil-sbx-daemon.service
chmod 0644 /etc/systemd/system/anvil-sbx-daemon.service
install -m 0755 "$bundle/anvil-update" /usr/local/sbin/anvil-update
for unit in anvil-update.path anvil-update.service anvil-update-auto.service anvil-update.timer; do
  install -m 0644 "$bundle/systemd/$unit" "/etc/systemd/system/$unit"
done
systemctl daemon-reload
systemctl enable anvil-sbx-daemon.service anvil.service >/dev/null 2>&1
systemctl enable --now anvil-update.path anvil-update.timer >/dev/null 2>&1

# --- Docker sign-in for sbx --------------------------------------------------

as_anvil() { (cd /var/lib/anvil && runuser -u anvil -- env HOME=/var/lib/anvil "$@"); }
if [[ -n "$docker_user" ]]; then
  [[ -n "${DOCKER_PAT:-}" ]] || die "--docker-user needs a Docker personal access token in DOCKER_PAT"
  say "Signing sbx in to Docker as $docker_user"
  printf '%s\n' "$DOCKER_PAT" | as_anvil "$sbx_bin" login --username "$docker_user" --password-stdin
fi

# --- Start ------------------------------------------------------------------

healthy=1
if (( start )); then
  # A daemon Anvil started inside its own service before this one existed.
  # Start, not restart: a running daemon keeps its sandboxes running through upgrades.
  if ! systemctl is-active --quiet anvil-sbx-daemon.service; then
    as_anvil "$sbx_bin" daemon stop >/dev/null 2>&1 || true
    systemctl start anvil-sbx-daemon.service
  fi
  say "Starting Anvil"
  systemctl restart anvil.service
  healthy=0
  for _ in $(seq 1 30); do
    if curl --fail --silent --max-time 2 "http://127.0.0.1:$port/healthz" >/dev/null; then healthy=1; break; fi
    sleep 2
  done
  if (( ! healthy )) && [[ -n "$previous" ]]; then
    warn "Anvil $version did not become healthy; switching back to $previous"
    ln -sfn "$previous" /opt/anvil/current.rollback
    mv -Tf /opt/anvil/current.rollback /opt/anvil/current
    systemctl restart anvil.service || true
    die "upgrade failed; see: sudo journalctl -u anvil -n 50"
  fi
  (( healthy )) || die "Anvil did not start; see: sudo journalctl -u anvil -n 50"
fi

# sbx calls get no terminal and a time limit: an sbx that isn't signed in to
# Docker waits for a login nobody can see, which used to hang the installer.
sbx_quiet() { local secs="$1"; shift; as_anvil timeout "$secs" "$sbx_bin" "$@" </dev/null; }
say "Checking the sbx sign-in"
sbx_signed_in=0
if sbx_out="$(sbx_quiet 90 ls --json 2>&1)" && ! grep -qi "not authenticated" <<<"$sbx_out"; then
  sbx_signed_in=1
fi
if (( start && sbx_signed_in )); then
  # Sandboxes call Anvil for git pushes and its MCP tools.
  say "Allowing sandboxes to reach Anvil"
  if ! policy_out="$(sbx_quiet 90 policy allow network "localhost:$port" 2>&1)"; then
    # A fresh sbx has no global network policy yet and refuses rules until it has one.
    if grep -qi "not been initialized" <<<"$policy_out"; then
      say "Setting the sbx network policy to balanced"
      sbx_quiet 90 policy init balanced >/dev/null 2>&1 || true
      policy_out="$(sbx_quiet 90 policy allow network "localhost:$port" 2>&1)" && policy_out=""
    fi
    [[ -z "$policy_out" ]] || warn "could not set the sbx network policy ($policy_out); run: sudo -u anvil -H sbx policy init balanced && sudo -u anvil -H sbx policy allow network localhost:$port"
  fi
fi

# --- Next steps -------------------------------------------------------------

host="$(hostname -I 2>/dev/null | awk '{print $1}')"
echo
say "Anvil $version is installed."
(( start )) && echo "    Open http://${host:-localhost}:$port"
if [[ -z "$previous" ]]; then
  code="$(sed -n 's/^ANVIL_SETUP_CODE=//p' /etc/anvil/anvil.env | tail -1)"
  [[ -n "$code" ]] && echo "    Setup code for the first administrator: $code"
fi
if [[ -n "${created_key:-}" ]]; then
  echo "    Back up /etc/anvil/master.key with your database backups (/var/lib/anvil/anvil.db)."
fi
if (( ! sbx_signed_in )); then
  echo
  echo "    sbx is not signed in to Docker yet. Sign in as the anvil account:"
  echo "      sudo -u anvil -H sbx login"
  echo "    or, without a browser, with a Docker personal access token:"
  echo "      echo \"\$DOCKER_PAT\" | sudo -u anvil -H sbx login --username <docker-id> --password-stdin"
  echo "    then: sudo -u anvil -H sbx policy init balanced"
  echo "    and:  sudo -u anvil -H sbx policy allow network localhost:$port"
fi
echo "    Settings: /etc/anvil/anvil.env  ·  Logs: sudo journalctl -u anvil -f"
