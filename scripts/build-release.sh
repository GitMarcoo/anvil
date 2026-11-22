#!/usr/bin/env bash
# Builds installable release bundles: dist/anvil-<version>-linux-<arch>.tar.gz,
# each with the binary, the web UI, install.sh and the systemd units.
#
#   ./scripts/build-release.sh [version]     version defaults to git describe
#   ANVIL_ARCHES="amd64" ./scripts/build-release.sh
#   ANVIL_UPDATE_REPO=https://git.example.com/owner/anvil ./scripts/build-release.sh
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"
version="${1:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
arches="${ANVIL_ARCHES:-amd64 arm64}"
out="$repo_root/dist"

if [[ "${ANVIL_SKIP_UI:-0}" != 1 ]]; then
  (cd web && pnpm install --frozen-lockfile && pnpm run build)
fi
[[ -f web/dist/index.html ]] || { echo "web/dist is missing; build the web UI first" >&2; exit 1; }

mkdir -p "$out"
for arch in $arches; do
  name="anvil-${version}-linux-${arch}"
  stage="$(mktemp -d)"
  dir="$stage/$name"
  mkdir -p "$dir/systemd"
  # The SQLite driver is pure Go, so the binary cross-compiles without cgo.
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$dir/anvil" ./cmd/anvil
  cp -R web/dist "$dir/ui"
  install -m 0755 packaging/install.sh packaging/uninstall.sh packaging/anvil-update "$dir/"
  install -m 0644 packaging/anvil.service packaging/anvil-sbx-daemon.service packaging/anvil-update.path \
    packaging/anvil-update.service packaging/anvil-update-auto.service packaging/anvil-update.timer "$dir/systemd/"
  install -m 0644 packaging/anvil.env.example "$dir/"
  install -m 0644 packaging/INSTALL.md "$dir/INSTALL.md"
  printf '%s\n' "$version" > "$dir/VERSION"
  printf '%s\n' "$arch" > "$dir/ARCH"
  # Where installs look for updates, for example https://git.example.com/owner/anvil.
  [[ -n "${ANVIL_UPDATE_REPO:-}" ]] && printf '%s\n' "${ANVIL_UPDATE_REPO%/}" > "$dir/UPDATE_REPO"
  tar -C "$stage" --owner=0 --group=0 -czf "$out/$name.tar.gz" "$name"
  rm -rf "$stage"
  echo "Built dist/$name.tar.gz"
done
(cd "$out" && sha256sum anvil-"${version}"-linux-*.tar.gz > "anvil-${version}-SHA256SUMS")
echo "Checksums in dist/anvil-${version}-SHA256SUMS"
