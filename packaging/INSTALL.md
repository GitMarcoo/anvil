# Installing Anvil

This bundle has everything Anvil needs: the `anvil` binary, the web UI, systemd
units and an installer.

Setting up a new VM from scratch (nested virtualization, HTTPS, backups)?
Follow `docs/install-on-a-vm.md` in the Anvil repository.

## Requirements

- 64-bit Linux with systemd. Ubuntu 24.04 or later is the tested path, because
  Docker Sandboxes (`sbx`) is packaged for Ubuntu.
- KVM: sandboxes are microVMs. On a VM, turn on nested virtualization.
- Enough memory and disk for the sandboxes you run at once. `ANVIL_SANDBOX_MEMORY` and
  `ANVIL_SANDBOX_CPUS` in `/etc/anvil/anvil.env` cap each one.
- A Docker account, for signing `sbx` in.

## Install

```bash
tar -xzf anvil-<version>-linux-amd64.tar.gz
cd anvil-<version>-linux-amd64
sudo ./install.sh --install-deps
```

`--install-deps` installs what's missing: git, curl, acl and, through Docker's
`get.docker.com` script, Docker Engine and `sbx`. Without it the installer only
checks and tells you what to install. `--port 9000` picks another port.

The installer creates:

| Path | What |
| --- | --- |
| `/opt/anvil/current` | The running release (binary and UI); older ones are kept in `/opt/anvil/releases` |
| `/etc/anvil/anvil.env` | Settings, with comments. Written once, never replaced |
| `/etc/anvil/master.key` | Encrypts the keys people store in Anvil. **Back it up** |
| `/var/lib/anvil` | Database, workspaces and `sbx` state, owned by the `anvil` account |
| `anvil.service`, `anvil-sbx-daemon.service` | systemd services, started at boot |
| `/etc/anvil/update.conf`, `anvil-update.path`, `anvil-update.timer` | Where updates come from, and the updater (see Updates) |

## Sign `sbx` in to Docker

Sandboxes run as the `anvil` account, so sign that account in:

```bash
sudo -u anvil -H sbx login
```

On a machine without a browser, use a Docker personal access token (Read scope,
from https://app.docker.com/settings/personal-access-tokens):

```bash
echo "$DOCKER_PAT" | sudo -u anvil -H sbx login --username <docker-id> --password-stdin
```

Then, however you signed in, let sandboxes reach Anvil (agents need this to
push and to use Anvil's tools; use your port if you chose another one):

```bash
sudo -u anvil -H sbx policy init balanced     # first time only: picks the base network policy
sudo -u anvil -H sbx policy allow network localhost:8080
```

Or let the installer do all of this: `DOCKER_PAT=… sudo -E ./install.sh --docker-user <docker-id>`.

## First sign-in

Open `http://<this-machine>:8080`, enter the setup code the installer printed
(it is also `ANVIL_SETUP_CODE` in `/etc/anvil/anvil.env`) and create the first
administrator. Then add model keys and connect your git host under Settings.

To reach Anvil from elsewhere, put a reverse proxy with HTTPS in front of it
and set `ANVIL_PUBLIC_URL` in `/etc/anvil/anvil.env`.

## Updates

Administrators see new releases in the sidebar and under **Settings →
Updates**, and can install them there with one click, or turn on **Install
updates automatically** (checked daily). `--auto-update` turns that on at
install time.

Anvil itself can't replace its own files: it asks the root-owned
`/usr/local/sbin/anvil-update` helper (started by `anvil-update.path`). The
helper downloads only from `ANVIL_UPDATE_REPO` in `/etc/anvil/update.conf`,
checks the release's SHA256 checksum and runs its `install.sh`. Progress is in
`/var/lib/anvil-update/status.json` and `update.log`.

From a terminal:

```bash
sudo anvil-update check            # installed and latest versions
sudo anvil-update apply            # install the latest release
sudo anvil-update apply v1.2.3     # or a specific one
```

Or by hand: extract the new bundle and run `sudo ./install.sh` again.

Either way the new release is installed next to the old one, Anvil restarts,
and it switches back if the new version doesn't pass its health check.
Settings and data are kept. Running sandboxes keep running, because the
sandbox daemon is its own service.

## Uninstall

```bash
sudo ./uninstall.sh           # removes the program; keeps data and settings
sudo ./uninstall.sh --purge   # also deletes /var/lib/anvil, /etc/anvil and the anvil account
```

## Troubleshooting

- Logs: `sudo journalctl -u anvil -f` and `sudo journalctl -u anvil-sbx-daemon -f`
- Version: `anvil --version`
- "sbx is not authenticated": sign in as the `anvil` account (see above).
- Sandboxes can't push or use Anvil's tools: `sudo -u anvil -H sbx policy allow network localhost:8080`.
