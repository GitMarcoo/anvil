# Installing Anvil on a VM

A step-by-step setup of Anvil on a fresh virtual machine from a release
bundle. For what the bundle contains and what the installer does, see
[packaging/INSTALL.md](../packaging/INSTALL.md).

## 1. Create the VM

Anvil runs each workspace as a Docker Sandboxes microVM, so the VM itself must
offer virtualization to its guest (**nested virtualization**). That is the one
setting that's easy to miss.

| | Suggested |
| --- | --- |
| OS | Ubuntu Server 24.04 LTS or later, 64-bit (amd64 or arm64) |
| CPU | 4 vCPUs or more, with nested virtualization on |
| Memory | 8 GB or more; add memory for each workspace you run at once |
| Disk | 60 GB or more (images, workspaces, sandbox state in `/var/lib/anvil`) |
| Network | Outbound HTTPS (Docker Hub, model providers, your git host); inbound only for the port or reverse proxy you choose |

Turning on nested virtualization:

- **Proxmox:** VM → Hardware → Processors → Type: `host`. The Proxmox host
  needs nested KVM on (`cat /sys/module/kvm_intel/parameters/nested` or
  `kvm_amd` shows `Y` or `1`).
- **libvirt / virt-manager:** CPU configuration → `host-passthrough`
  (`<cpu mode='host-passthrough'/>` in the domain XML).
- **VMware:** VM settings → CPU → "Expose hardware assisted virtualization to
  the guest OS".
- **Cloud providers:** pick an instance type that supports nested
  virtualization, or a bare-metal instance. Check your provider's
  documentation; many standard instance types don't.

After the VM boots, check from inside it:

```bash
ls -l /dev/kvm                      # must exist
lsmod | grep kvm                    # kvm_intel, kvm_amd or kvm
```

If `/dev/kvm` is missing, fix the VM's CPU setting before going on.

## 2. Prepare Ubuntu

```bash
sudo apt-get update && sudo apt-get upgrade -y
```

Give the VM a stable address (DHCP reservation or static IP) and, if you'll
use HTTPS, a DNS name such as `anvil.example.com` pointing at it.

## 3. Download the bundle

Releases are on the repository's Releases page
(<https://github.com/GitMarcoo/anvil/releases>). Download the bundle
for the VM's architecture (`uname -m`: `x86_64` → amd64, `aarch64` → arm64)
and its checksum file:

```bash
VERSION=v0.1.0                                     # the release you want
REPO=https://github.com/GitMarcoo/anvil            # or your own Forgejo/Gitea copy
ARCH=amd64
curl -fLO "$REPO/releases/download/$VERSION/anvil-$VERSION-linux-$ARCH.tar.gz"
curl -fLO "$REPO/releases/download/$VERSION/anvil-$VERSION-SHA256SUMS"
sha256sum --check --ignore-missing "anvil-$VERSION-SHA256SUMS"
tar -xzf "anvil-$VERSION-linux-$ARCH.tar.gz"
cd "anvil-$VERSION-linux-$ARCH"
```

If the repository is private, download the files in the browser while signed
in and copy them to the VM with `scp`.

No release yet? A maintainer publishes one by pushing a tag
(`git tag v0.1.0 && git push origin v0.1.0`), or builds bundles locally with
`./scripts/build-release.sh v0.1.0` (set `ANVIL_UPDATE_REPO` to the
repository's address so installs can update themselves).

## 4. Install

```bash
sudo ./install.sh --install-deps
```

This installs git, Docker Engine and Docker Sandboxes (`sbx`) when missing,
creates the `anvil` account and its services, and starts Anvil. Options:

- `--port 9000` to listen on another port (default 8080)
- `--auto-update` to install new releases automatically

At the end it prints the address and a **setup code**. Keep the code for step 6;
it is also `ANVIL_SETUP_CODE` in `/etc/anvil/anvil.env`.

## 5. Sign Docker Sandboxes in

Sandboxes run as the `anvil` account, which needs a Docker account sign-in.
With a browser available:

```bash
sudo -u anvil -H sbx login
```

On a headless VM, create a Docker personal access token with Read scope at
https://app.docker.com/settings/personal-access-tokens, then:

```bash
read -rs DOCKER_PAT                 # paste the token, then Enter
echo "$DOCKER_PAT" | sudo -u anvil -H sbx login --username <your-docker-id> --password-stdin
```

Then, however you signed in, let sandboxes reach Anvil. Agents need this to
push and to use Anvil's tools. Use your port if you chose another one:

```bash
sudo -u anvil -H sbx policy init balanced     # first time only: picks the base network policy
sudo -u anvil -H sbx policy allow network localhost:8080
```

The installer does both for you if `sbx` was already signed in when it ran.

## 6. Create the first administrator

Open `http://<vm-address>:8080`, enter the setup code and create your account.
Then, under Settings:

1. **Keys & connections:** add a model provider key (Anthropic, OpenAI, …)
   and connect your git host (Forgejo, Gitea, GitHub or GitLab).
2. **Users:** invite other people with an invite link.
3. **Updates:** check that the latest release shows, and decide on automatic
   updates.

Start a workspace to confirm everything works: the sandbox should start, the
agent should answer, and a push from the agent should reach your git host.

## 7. HTTPS and access from elsewhere

Anvil serves plain HTTP. To use it outside a trusted network, put a reverse
proxy with HTTPS in front of it and keep port 8080 closed to the outside. With
[Caddy](https://caddyserver.com), which gets certificates by itself:

```bash
sudo apt-get install -y caddy
sudo tee /etc/caddy/Caddyfile >/dev/null <<'EOF'
anvil.example.com {
	reverse_proxy 127.0.0.1:8080
}
EOF
sudo systemctl reload caddy
```

Caddy passes WebSockets through, which the terminal needs. Then tell Anvil its
public address, so sign-in callbacks work:

```bash
echo 'ANVIL_PUBLIC_URL=https://anvil.example.com' | sudo tee -a /etc/anvil/anvil.env
sudo systemctl restart anvil
```

Firewall, with `ufw`:

```bash
sudo ufw allow OpenSSH
sudo ufw allow 80,443/tcp          # Caddy
sudo ufw enable                    # 8080 stays closed to the outside
```

Without a public address, a VPN such as Tailscale or WireGuard works too:
open `http://<vm-vpn-address>:8080` from your devices.

## 8. Backups

Back up, together:

- `/etc/anvil/master.key`: without it, the keys stored in Anvil can't be read
- `/var/lib/anvil/anvil.db`: accounts, workspaces, schedules, connections
- `/etc/anvil/anvil.env` and `/etc/anvil/update.conf`

For a consistent database copy while Anvil runs:

```bash
sudo apt-get install -y sqlite3
sudo sqlite3 /var/lib/anvil/anvil.db ".backup '/root/anvil-$(date +%F).db'"
```

Workspace files are in `/var/lib/anvil/workspaces`; agents push their work to
your git host, so they're usually not needed for a restore. A VM snapshot
covers everything at once.

## 9. Updates

New releases appear in the sidebar and under Settings → Updates, where an
administrator installs them with one click, or automatically each day. From a
terminal: `sudo anvil-update check` and `sudo anvil-update apply`. Each update
health-checks the new version and switches back if it doesn't start. See
[packaging/INSTALL.md](../packaging/INSTALL.md#updates).

## Troubleshooting

| Problem | What to do |
| --- | --- |
| `/dev/kvm is missing` during install | Turn on nested virtualization for the VM (step 1), reboot the VM. |
| Workspaces fail with "sbx is not authenticated" | Sign in as the `anvil` account (step 5). |
| Agents can't push, or Anvil's tools time out | `sudo -u anvil -H sbx policy allow network localhost:8080` |
| Environments fail to build with a Docker permission error | `sudo usermod -aG docker anvil && sudo systemctl restart anvil` |
| Sign-in with a git host returns to the wrong address | Set `ANVIL_PUBLIC_URL` (step 7). |
| Anvil doesn't start | `sudo journalctl -u anvil -n 100` and `sudo journalctl -u anvil-sbx-daemon -n 100` |
| An update failed | Settings → Updates shows why; details in `/var/lib/anvil-update/update.log`. Anvil stays on the previous version. |
