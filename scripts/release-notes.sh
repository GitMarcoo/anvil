#!/usr/bin/env bash
# Prints the release notes for a tag: its section of CHANGELOG.md, then how to
# install the bundle. Used by the Forgejo and GitHub release jobs.
#
#   ./scripts/release-notes.sh v0.3.0 > notes.md
#
# Without a `## v0.3.0` section the notes are only the install steps.
set -euo pipefail

tag="${1:?usage: release-notes.sh <tag>}"
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

section="$(awk -v head="## $tag" '
  $0 == head { found = 1; next }
  found && /^## / { exit }
  found { print }
' "$repo_root/CHANGELOG.md" 2>/dev/null | sed -e '/./,$!d' | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}')"

if [[ -n "$section" ]]; then
  printf '%s\n\n' "$section"
fi
cat <<NOTES
### Install

Download the bundle for your machine (amd64 or arm64), then:

\`\`\`bash
tar -xzf anvil-$tag-linux-amd64.tar.gz
cd anvil-$tag-linux-amd64
sudo ./install.sh --install-deps
\`\`\`

INSTALL.md in the bundle has the details. An installed Anvil can also update
itself from **Settings → Updates**.
NOTES
