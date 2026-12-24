<img src="docs/brand/anvil-icon.svg" width="72" height="72" alt="Anvil">

# Anvil

Anvil runs coding agents against Git repositories in isolated Docker Sandboxes. It clones a repository, creates an `agent/<task-id>` branch, runs agents through the `sbx` CLI, reports changes, and can validate, commit, push, and create a Forgejo pull request.

## Install on your own machine

Each release has a bundle per architecture with everything Anvil needs: the binary, the web UI, systemd units and an installer. On a 64-bit Linux machine or VM with KVM (Ubuntu 24.04 or later is the tested path):

```bash
tar -xzf anvil-<version>-linux-amd64.tar.gz
cd anvil-<version>-linux-amd64
sudo ./install.sh --install-deps
sudo -u anvil -H sbx login
```

`--install-deps` installs git, Docker Engine and Docker Sandboxes (`sbx`) when they're missing. The installer creates the `anvil` account, `/etc/anvil/anvil.env`, the master key and both services, starts Anvil and prints the address and the first-admin setup code. Administrators get new releases from **Settings → Updates** (one click, or automatically every day); running a newer bundle's `install.sh` also upgrades. Either way Anvil rolls back if the new version fails its health check. Step by step on a new VM (nested virtualization, HTTPS, backups): [docs/install-on-a-vm.md](docs/install-on-a-vm.md). Details, headless `sbx` sign-in and uninstalling: [packaging/INSTALL.md](packaging/INSTALL.md).

Download the bundles from the [releases page](https://github.com/GitMarcoo/anvil/releases).

**Making a release:** push a tag, for example `git tag v0.1.0 && git push origin v0.1.0`. CI builds `anvil-v0.1.0-linux-amd64.tar.gz`, `…-arm64.tar.gz` and a checksum file and attaches them to a release (GitHub, or Forgejo/Gitea when the repository is hosted there). To build locally: `./scripts/build-release.sh v0.1.0` (output in `dist/`); set `ANVIL_UPDATE_REPO` to the repository's address so installs can update themselves.

## Accounts

Anvil has its own user accounts, stored in its SQLite database. Each person only sees their own sessions, tasks, schedules and workspace templates; administrators manage users and invites but cannot open other people's work. See [docs/accounts-and-connections.md](docs/accounts-and-connections.md) for the design and what comes next.

- **First start:** with no accounts yet, Anvil logs a setup code (`sudo journalctl -u anvil | grep setup_code`). Open the web UI, enter it and create the first administrator. Everything that existed before accounts moves to that account. Set `ANVIL_SETUP_CODE` to choose the code yourself.
- **From the command line:** `anvil user create --admin --email you@example.com` (password on standard input), `anvil user reset-password --email …` and `anvil user list`. Use `--db-path` or `ANVIL_DB_PATH` when the database is not at the default path, and restart Anvil after creating the first account.
- **More people:** an administrator creates an invite link under Settings → Users. Links expire after 7 days and work once.
- **Scripts and MCP clients:** create a personal access token under Settings → Your account and send `Authorization: Bearer anv_…`. A token can be limited to tasks, workspaces or reading. To build your own automation on Anvil, see [docs/automation.md](docs/automation.md). The existing `ANVIL_MCP_TOKEN` still works for `/anvil/mcp`, acting as the first administrator.
- **Keys & connections:** each person connects their own git hosts, model keys, MCP servers and tool tokens under Settings → Keys & connections. Secrets are encrypted with the master key (`/etc/anvil/master.key`, created by `install.sh`; or `ANVIL_MASTER_KEY` / `ANVIL_MASTER_KEY_FILE`). Members must connect their own git host; only administrators use the server's SSH access and Forgejo token.
- **Sign in with Forgejo, Gitea, GitHub, GitLab or OpenID Connect:** an administrator adds the OAuth app under Settings → Sign-in options. Signing in with a git host can also connect it for agents.
- **Agents push and open merge requests themselves:** each sandbox gets a session token. Its git sends fetches and pushes through Anvil (`/broker/git/…`), which refuses protected branches (`main`, `master` by default) and adds the owner's token, so the token never enters the sandbox. Agents get an `anvil` MCP server with `create_merge_request`, `merge_request_status`, `list_merge_request_comments`, issue tools and more (Forgejo, Gitea, GitLab and GitHub). Every push, refused push and merge request is listed under the connection's Activity.
- **Linear:** delegate an issue to Anvil, or mention it, and Anvil works on it in a workspace on the issue's branch and reports in the issue; reply in Linear or open the workspace to steer it. An administrator sets up the Linear app under Settings → Linear, and each person links their Linear account there. Anvil must be reachable over HTTPS (`ANVIL_PUBLIC_URL`) for Linear's webhooks. Design and status: [docs/linear-agent.md](docs/linear-agent.md).

## Workspaces, sleep, schedules and environments

- **Sandboxes sleep on their own** after `ANVIL_IDLE_TIMEOUT` (30 minutes) without use; files and history stay, and opening the workspace wakes it. The header shows "Sleeps in …" and **Keep awake 2 h**.
- **Several sessions per workspace:** "+ New session" above the panels starts another agent on its own branch and git worktree in the same sandbox. Each can be merged into Main or get its own pull request.
- **Studio** shows every workspace as a room and every agent at its own cubicle, with what it is doing; a Claude Code agent's running subagents sit beside its desk as small workers. Click an agent to watch its screen without disturbing it, or press **Reply here** to type to it; Claude Code agents show their chat instead, so you can answer them right there. The panel opens beside the office, so you can click from agent to agent: drag it wider or expand it over the whole page. On narrow windows and phones it covers the lower half. **Stop agent** in the panel ends only that agent and **Stop workspace** the whole sandbox; files and conversations are kept. Every agent is named after someone famous, from history or anime, with its session, schedule or role underneath. On a wide window, close the panel with × or Escape.
- **Schedules can use Claude Code** as well as OpenCode, and their runs show up in the Studio's **Scheduled runs** room.
- **Schedules follow up:** while a schedule's last pull request is open, the next run continues that branch, reads the review comments and CI results first, and pushes to the same pull request. It can also skip, or always start fresh.
- **Environments** (Settings → Environments): pick an agent and tools; Anvil generates a Dockerfile, builds it with the host's Docker, versions it, and adds the environment's agent guide to the agent's instructions. **Save as environment** on a running workspace captures what was installed there.
- Design and status: [docs/workspaces.md](docs/workspaces.md).

## Not Included Yet

- No automatic pull-request merging.
- No database, durable job queue, Kubernetes, or ORM.

## Architecture

- `cmd/anvil`: Cobra CLI and run orchestration.
- `internal/config`: CLI, environment, and default configuration precedence.
- `internal/server`: HTTP API for submitting and checking background tasks.
- `internal/git`: Git operations through `os/exec` without shell interpolation.
- `internal/task`: task model, task IDs, and branch names.
- `internal/workspace`: temporary workspace creation and cleanup.
- `internal/runner`: task-level agent execution and OpenCode prompt construction.
- `internal/sandbox`: isolated execution backends. Docker Sandboxes through `sbx` is the current backend.
- `internal/validation`: trusted command execution without `sh -c`.

## Prerequisites

- Go 1.26 or newer available in this environment.
- Git.
- Docker Sandboxes `sbx` CLI installed and authenticated with `sbx login`.
- Host Git SSH configuration that can clone and push the target repository when publishing is enabled.

## Build

```bash
make build
```

## Test And Validate

```bash
make test
make lint
```

`make lint` currently runs `go vet ./...`.

## Example Command

```bash
set -a
source /etc/anvil/anvil.env
set +a

./anvil run \
  --repo ssh://git@git.example.com:30222/owner/example.git \
  --task "Add a health endpoint and tests" \
  --template docker.io/owner/anvil-opencode:v1 \
  --model openai/gpt-5.5 \
  --base-branch main \
  --workspace-root /var/lib/anvil/workspaces \
  --validation-command "go test ./..." \
  --validation-command "go vet ./..." \
  --validation-command "go build ./..." \
  --create-pr \
  --forgejo-url https://git.example.com \
  --pr-reviewer marco \
  --keep-workspace \
  --verbose
```

## HTTP Server

Run Anvil as an API server:

```bash
./anvil serve --address :8080
```

HTTP API requests do not require an API token.

Submit a background task:

```bash
curl -X POST http://localhost:8080/tasks \
  -H 'Content-Type: application/json' \
  -d '{
    "repo": "ssh://git@git.example.com:30222/owner/repo.git",
    "task": "Add a health endpoint and tests",
    "baseBranch": "main",
    "template": "docker.io/owner/anvil-opencode:v1",
    "timeout": "30m",
    "validationCommands": ["go test ./..."],
    "createPR": true,
    "forgejoURL": "https://git.example.com",
    "prReviewers": ["marco"]
  }'
```

Check status:

```bash
curl http://localhost:8080/tasks/<task-id>
```

Tasks are autonomous jobs: they run OpenCode with automatic approvals and do not wait for clarification or permission. Hermes can stream lifecycle updates and cancel a running task:

```bash
curl -N http://localhost:8080/tasks/<task-id>/events
curl -X POST http://localhost:8080/tasks/<task-id>/cancel
```

Use an interactive session when the work needs human guidance or iterative clarification. Sessions can be stopped, restarted, and published separately from the autonomous task flow.

Configure an optional Hermes completion webhook with `ANVIL_HERMES_WEBHOOK_URL` and `ANVIL_HERMES_WEBHOOK_SECRET`. Anvil POSTs terminal task events to the URL, signs the JSON body with `X-Anvil-Signature: sha256=<hex HMAC-SHA256>`, and retries failed deliveries up to three times. Hermes should use `externalId` and `X-Anvil-Delivery` for idempotency.

Task state is stored in SQLite alongside sessions. A task that was queued or running during an Anvil restart is marked failed on startup; live SSE connections and in-memory event history are not restored.

Create a persistent manual coding session instead of an automated task:

```bash
curl -X POST http://localhost:8080/sessions \
  -H 'Content-Type: application/json' \
  -d '{
    "repo": "ssh://git@git.example.com:30222/owner/repo.git",
    "baseBranch": "main",
    "mode": "opencode-tui",
    "template": "docker.io/owner/anvil-opencode:v1",
    "publishPorts": ["4096"],
    "keepWorkspace": true
  }'
```

The response includes connection helpers such as `sbx run --name <sandbox>` to attach to the OpenCode session, `sbx exec -it <sandbox> bash` for a shell, and `<sandbox>.sbx` for SSH after `sbx setup ssh`. Remove the sandbox with `DELETE /sessions/<id>`.

List sessions:

```bash
curl http://localhost:8080/sessions
```

For phone/browser access, create an OpenCode chat session:

```bash
curl -X POST http://localhost:8080/sessions \
  -H 'Content-Type: application/json' \
  -d '{
    "repo": "ssh://git@git.example.com:30222/owner/repo.git",
    "baseBranch": "main",
    "mode": "opencode-web",
    "template": "docker.io/owner/anvil-opencode:v1",
    "keepWorkspace": true
  }'
```

`opencode-web` runs OpenCode's headless HTTP server on sandbox port `4096` and publishes it through Anvil. The dashboard provides its own chat UI over the proxied OpenCode API; `sandbox.webURL` remains available for API clients. Application preview ports are published separately.

For a harness-agnostic browser terminal, create a terminal session. The terminal connects to the sandbox using a PTY and runs the selected executable:

```bash
curl -X POST http://localhost:8080/sessions \
  -H 'Content-Type: application/json' \
  -d '{"repo":"ssh://git@git.example.com:30222/owner/repo.git","mode":"terminal","agent":"claude","template":"docker.io/owner/anvil-claude:v1","keepWorkspace":true}'
```

The dashboard lets you choose `Agent chat` or an `Agent terminal`. Terminal sessions use `GET /terminal/<session-id>` over WebSocket and do not require a harness-specific web API. When no template is configured, the dashboard selects `docker/sandbox-templates:opencode`, `docker/sandbox-templates:claude-code`, or `docker/sandbox-templates:gemini` to match the selected agent. An explicitly supplied template must extend the corresponding Docker Sandbox agent template.

The workspace also includes a VS Code web editor. Select **Editor** and open it in a full-size browser tab; editor, agent, and terminal changes share the same session files. The editor starts on demand and displays a startup screen while it connects. The first launch downloads a pinned code-server release into the workspace's `.git/anvil-vscode` directory; the sandbox needs `curl` or `wget`, `tar`, and outbound access to GitHub Releases. Editor preferences and extensions are kept with that workspace.

## System Monitoring

The dashboard's **System** screen shows live CPU, available memory, swap, workspace filesystem capacity, and all sandboxes visible to the Anvil service account. Sandboxes are matched to Anvil sessions/tasks; unrelated sandboxes are labeled **Not managed by Anvil**. The inventory is read-only, with no stop/delete/cleanup actions.

- `GET /system` returns a shared snapshot cached for 15 seconds. The screen refreshes while open and visible. If the sandbox CLI fails, host metrics remain available and the last successful inventory is explicitly marked stale.
- `POST /system/diagnose` runs `sbx diagnose --output json` on demand, with a 30-second timeout and 15-second cooldown. Only a sanitized completion summary and recognized status counts are returned; raw logs/environment are omitted. Diagnostics are never automatically uploaded to Docker.
- Optional `ANVIL_GRAFANA_URL=https://grafana.example.com/d/host` adds an **Open Grafana** link. Only HTTP(S) URLs without embedded credentials are accepted.
- Disk capacity is sampled at `ANVIL_WORKSPACE_ROOT`, or the OS temporary directory when unset. Set this to the workspace filesystem you want to monitor. Metrics describe the machine running Anvil, not individual sandbox VMs or a remote daemon host.

For historical resource graphs and alerts, keep using Grafana with Prometheus/node_exporter (or your existing host collector). Monitor the sandbox host and, when relevant, its hypervisor separately. Ordinary Docker container metrics must not be assumed to include Docker Sandbox microVMs. Per-sandbox CPU/RAM metrics are not currently exposed by this screen.

These endpoints inherit Anvil's existing **unauthenticated API** access model and reveal host capacity and workspace paths. Keep Anvil on a trusted network or behind an authenticated reverse proxy. Anvil must run with access to the appropriate `sbx` service account; use `sbx tui` directly on the host for Docker's terminal dashboard.

## CLI Flags

- `--repo`: required HTTPS Git clone URL.
- `--task`: required natural-language coding task.
- `--base-branch`: optional base branch. If omitted, Anvil detects `origin/HEAD`.
- `--agent`: coding agent, `opencode` (default) or `claude` for Claude Code.
- `--template`: optional Docker Sandboxes template image, such as `docker.io/owner/anvil-opencode:v1`. Defaults to the agent's own template.
- `--model`: model used for execution. For OpenCode a provider/model, default `openai/gpt-5.5`; for Claude Code a Claude Code model such as `sonnet` or `opus`, default Claude Code's own.
- `--timeout`: maximum task duration. Default `30m`.
- `--workspace-root`: parent directory for task workspaces. Default OS temp directory.
- `--db-path`: SQLite database path for persistent Anvil state. Default `/var/lib/anvil/anvil.db`.
- `--keep-workspace`: preserve workspace after execution.
- `--verbose`: enable debug logging.
- `--validation-command`: required validation command; may be supplied multiple times. Parsed into program and arguments, not executed through `sh -c`. It runs inside the task's sandbox (or, when publishing a workspace, the workspace's sandbox), never on the Anvil host, because it runs code the agent wrote.
- `--commit-message`: commit message. Default `Apply Anvil task <task-id>`.
- `--create-pr`: stage, commit, push the agent branch, and create a pull request. Default false.
- `--forge-provider`: git host used for pull requests: `forgejo` (default), `gitea`, `gitlab` or `github`.
- `--forgejo-url`: web address of the git host used for pull requests, such as `https://git.example.com` (the flag keeps its name for every provider).
- `--forgejo-token`: API token of that git host, used for pull requests. Prefer `ANVIL_FORGEJO_URL` with `ANVIL_FORGEJO_TOKEN` over this flag to avoid shell history exposure.
- `--pr-reviewer`: pull request reviewer username; may be supplied multiple times.
- `--author-name`: Anvil bot commit author name. Default `Anvil Bot`.
- `--author-email`: Anvil bot commit author email. Default `anvil@example.invalid`.

## Environment Variables

Configuration precedence is CLI flags, then environment variables, then defaults.

- `ANVIL_MODEL`: default primary OpenAI model. Defaults to `openai/gpt-5.5`.
- `ANVIL_SMALL_MODEL`: default OpenAI small model for lightweight/background OpenCode web work. Defaults to `openai/gpt-5.4-mini` and does not inherit `ANVIL_MODEL`.
- `ANVIL_OPENAI_API_KEY`: OpenAI API key passed into task and web sandboxes. `OPENAI_API_KEY` is used as a fallback.
- `ANVIL_TEMPLATE`: default Docker Sandboxes template image.
- `ANVIL_TIMEOUT`: default timeout, such as `45m`.
- `ANVIL_WORKSPACE_ROOT`: default workspace parent directory.
- `ANVIL_SANDBOX_MEMORY`: optional memory cap per sandbox, such as `2560m`. Docker Sandboxes defaults to half of the host's memory per sandbox, so on a small host two sessions can exhaust RAM.
- `ANVIL_SANDBOX_CPUS`: optional CPU count per sandbox. Docker Sandboxes defaults to all host CPUs.
- `ANVIL_MCP_TOKEN`: legacy shared bearer token for `/anvil/mcp`; with accounts it acts as the first administrator. Prefer personal access tokens.
- `ANVIL_SETUP_CODE`: setup code for the first-administrator page. Without it Anvil generates one and logs it while there are no accounts.
- `ANVIL_MASTER_KEY` / `ANVIL_MASTER_KEY_FILE`: key that encrypts stored keys (32 random bytes, base64). Default file `/etc/anvil/master.key`.
- `ANVIL_STORE_CREDENTIALS`: set to `false` to turn off storing keys, connections and sign-in providers.
- `ANVIL_PUBLIC_URL`: the address browsers use to reach Anvil, for sign-in callbacks behind a reverse proxy.
- `ANVIL_SANDBOX_URL`: the address sandboxes use to reach Anvil. Default `http://host.docker.internal:<port>`.
- `ANVIL_IDLE_TIMEOUT`: how long a sandbox may sit unused before it sleeps, such as `30m` (default) or `2h`; `off` turns sleep off.
- `ANVIL_ENV_REGISTRY`: registry prefix to push built environment images to (for example `registry.example.com/anvil`). Without it, Anvil loads each built image into Docker Sandboxes' own image store with `sbx template load`. Building needs the `anvil` account in the `docker` group.
- `ANVIL_CACHE_DIR`: where Anvil keeps its host-wide code-server copy for the VS Code editor. Defaults to the service user's cache directory.
- `ANVIL_DB_PATH`: SQLite database path for persistent Anvil state.
- `ANVIL_AUTHOR_NAME`: default commit author name.
- `ANVIL_AUTHOR_EMAIL`: default commit author email.
- `ANVIL_FORGE_PROVIDER`: default git host for pull requests: `forgejo`, `gitea`, `gitlab` or `github`. Tasks and workspaces of people with their own connection use that connection's host instead.
- `ANVIL_FORGEJO_URL`: Forgejo base URL used for pull requests.
- `ANVIL_FORGEJO_TOKEN`: Forgejo API token used for pull requests at `ANVIL_FORGEJO_URL`. Another address (`--forgejo-url`, or `forgejoURL` over the API) needs its own token.
- `ANVIL_PR_REVIEWERS`: comma-separated pull request reviewer usernames.
- `ANVIL_SERVE_ADDRESS`: HTTP server listen address. Default `:8080`.

Do not store secrets in Anvil configuration. HTTPS repository URLs containing credentials are rejected. SSH authentication uses the host Git process and the host user's existing SSH configuration.

## Publish Flow

When `--create-pr` is set and meaningful changes exist, Anvil:

1. Runs configured validation commands inside the sandbox.
2. Stops if required validation fails.
3. Stages changed files.
4. Creates a commit on the existing `agent/<task-id>` branch.
5. Pushes the current `agent/<task-id>` branch without force-pushing.
6. Creates a pull request (a merge request on GitLab) from the pushed branch to the base branch.
7. Assigns the pull request to the token's user and requests configured reviewers.

Git on the Anvil host never trusts the workspace's `.git`, which the sandbox can change: it reads only the repository's format, remotes and branches from its config, runs no hooks, refuses links in `.git`, and pushes only over https, http or ssh.

Anvil never merges a pull request automatically.

## SSH Authentication

Git clone, commit, and push run on the host through `exec.CommandContext`. For SSH repository URLs such as `ssh://git@git.example.com:30222/marco/example.git`, Git uses the host user's existing SSH config, known hosts, keys, and agent. Anvil does not mount SSH keys, SSH agents, or host `.ssh` directories into the coding-agent sandbox.

Use a dedicated Git/Forgejo bot account or deploy key with the minimum repository permissions needed to push agent branches. Configure branch protection so pull requests require human review and required checks before merge.

## OpenCode Invocation

This milestone assumes Docker Sandboxes supports the OpenCode agent. Automated tasks create the sandbox and execute OpenCode inside it as:

```bash
sbx create --name <task-sandbox> [--template <template-image>] opencode <repository-path>
sbx exec --env OPENAI_API_KEY=<configured-key> <task-sandbox> -- opencode run --auto --model <configured-model> <prompt>
```

With `--agent claude` (or `"agent": "claude"` in a task request) the sandbox is created for Claude Code from `docker/sandbox-templates:claude-code`, and it runs `claude -p --permission-mode bypassPermissions [--model <model>] <prompt>`.

Docker Sandboxes runs the agent inside an isolated microVM sandbox with its own Docker daemon, filesystem, and network.

OpenCode web sessions receive an `OPENCODE_CONFIG_CONTENT` value with separate primary and small models:

```json
{
  "model": "<ANVIL_MODEL>",
  "small_model": "<ANVIL_SMALL_MODEL>"
}
```

Use a cheaper `ANVIL_SMALL_MODEL` when the primary model is expensive. OpenAI model IDs use the `openai/<model-id>` format. For example:

```text
ANVIL_MODEL=openai/gpt-5.5
ANVIL_SMALL_MODEL=openai/gpt-5.4-mini
```

For OpenCode web sessions, Anvil also pins the built-in `title`, `summary`, and `compaction` agents to `ANVIL_SMALL_MODEL`. OpenAI credentials are passed to the sandbox without being included in the project workspace or API responses.

Anvil currently clones the repository on the host into a temporary workspace, then starts Docker Sandboxes with that repository path as the workspace. The sandbox sees and edits that workspace through Docker Sandboxes workspace mounting. Anvil does not yet use Docker Sandboxes clone mode or pre-copy the repository into a fully separate in-sandbox clone.

## Custom Templates

Use a Docker Sandboxes template when Anvil tasks need preinstalled tools, language runtimes, or shared environment setup. A template should extend the OpenCode sandbox template because Anvil currently starts the `opencode` agent:

```dockerfile
FROM docker/sandbox-templates:opencode
USER root
RUN apt-get update && apt-get install -y jq
USER agent
```

Build and publish or load the template with Docker Sandboxes, then pass it to Anvil with `--template` or `ANVIL_TEMPLATE`. Task prompts and repository-specific instructions remain runtime data passed by Anvil; do not bake per-task prompts or secrets into the template image.

### Workspace templates

To keep several prepared images for different kinds of work, add them in the dashboard under **Settings → Workspace templates**. A workspace template has a name, the sandbox image, what to start with (Claude Code, OpenCode chat, or another agent terminal) and, optionally, a repository and branch to pre-select. The **New workspace** dialog then offers a **Template** choice. The image must extend the Docker Sandboxes template of the agent it starts, such as `docker/sandbox-templates:claude-code` for Claude Code. A session remembers its image, so Restart and Anvil restarts recreate the sandbox from the same image.

Templates are stored in Anvil's database and managed with `GET/POST /workspace-templates` and `PUT/DELETE /workspace-templates/{id}`:

```bash
curl -X POST http://localhost:8080/workspace-templates \
  -H 'Content-Type: application/json' \
  -d '{"name":"Presentations","image":"docker.io/owner/anvil-slides:v1","mode":"terminal","agent":"claude","description":"Marp and python-pptx"}'
```

## Failure Recovery

- If validation fails, Anvil does not stage, commit, push, or create a PR.
- If the coding agent exits with an error but leaves meaningful repository changes, Anvil logs a warning and continues with validation, commit, push, and PR creation.
- If commit succeeds but push fails, Anvil preserves the workspace and prints the branch and commit SHA.
- If push succeeds but pull-request creation fails, Anvil preserves the workspace and prints the branch and commit.
- Use `--keep-workspace` during rollout to inspect failed runs. Use both `--keep-workspace` and `--keep-sandbox` when you need to enter the sandbox after a failure.

## Persistent State

`anvil serve` stores session metadata in SQLite so running sessions remain visible after an Anvil restart. The default database path is `/var/lib/anvil/anvil.db`; override it with `--db-path` or `ANVIL_DB_PATH`.

Persisted session records include the repository URL, workspace path, sandbox name, web URL, OpenCode session ID, published ports, status, timestamps, and errors. On startup, Anvil reloads these sessions. If a session was marked running but its workspace path no longer exists, Anvil marks it `stale` instead of silently dropping it.

SQLite is intended for the single-runner VM deployment. A future Postgres backend can be added if Anvil needs multiple API servers or distributed runners.

## Web UI

Anvil includes a mobile-friendly React/Vite dashboard under `web/`. Build it and point `anvil serve` at the generated assets:

```bash
cd web
pnpm install
pnpm run build
cd ..
anvil serve --ui-dir ./web/dist
```

For systemd deployments, set:

```text
ANVIL_UI_DIR=/opt/anvil/ui
```

A release bundle's own `ui/` directory next to the `anvil` binary takes precedence over `ANVIL_UI_DIR`, so a deployed backend always serves the UI built with it. Only `--ui-dir` overrides it.

The dashboard is served at `/ui/`. It opens into a coding workspace with recent sessions in the left sidebar, a custom OpenCode chat, an interactive sandbox shell, and an application preview. The chat streams messages and tool activity, supports conversation history, model/agent selection, file attachments, stop requests, and OpenCode permission prompts. The preview automatically checks the common development ports `5173`, `3000`, `4173`, `8080`, and `8000`; session sandboxes publish these ports so an app started from the shell can be shown in the workspace. Agents receive sandbox-specific preview instructions outside the cloned repository, including binding to `0.0.0.0` and keeping the development server running. For example, run `npm run dev -- --host 0.0.0.0` from the terminal. Terminal processes (the agent terminal, including Claude Code, and the shell) keep running when the browser tab closes or refreshes; reconnecting replays the last 512 KB of output and continues the same process. Inside the sandbox they run in a tmux session (socket `anvil`, sessions `agent` and `shell`), so a new connection after an Anvil restart reattaches to the same agent instead of starting another one, and Anvil keeps terminal sessions running across its own restarts while their sandbox runs. Sandbox templates without tmux start the agent directly and stop the one a previous connection left behind. Terminals end when the session stops, restarts or is deleted. Claude Code gets the same Anvil instructions as OpenCode through `--append-system-prompt`, and continues its previous conversation in the workspace when it is started again.

The dashboard also supports automated tasks and publishing session changes as pull requests. A session can be pinned as the Main sandbox for its repository; a repository has one Main pin at a time, while older and parallel sessions remain available under Disposable sessions. New disposable sessions and tasks can start from Main's latest pushed branch. Uncommitted Main workspace files are intentionally not copied into disposable clones; commit and push them first when they should be included. Sessions and tasks run in isolated workspaces.

Sessions can **auto-start**: if Anvil restarts while such a session is running and its sandbox did not survive (for example after a host reboot), Anvil starts it again the way Restart does, two sandboxes at a time. Sessions you stopped stay stopped. Main sandboxes have auto-start on by default; switch it per session in the workspace actions, or with `PUT /sessions/<id>/auto-start` and `{"autoStart": true}`.

The new-session dialog lets you choose an OpenCode `provider/model` identifier. Anvil remembers the selection in that browser and uses it for new OpenCode chat sessions, OpenCode terminal sessions, and automated tasks.

OpenCode session/message storage is redirected into `.git/anvil-opencode-data` in the workspace clone, so chat history survives sandbox removal and restart while the workspace is retained. Existing sandbox storage is copied there the first time the updated runtime starts, when it is still available.

## Anvil app on iPhone, iPad and Mac

The dashboard installs as an app, with its own icon and window and no browser bars. Opened as an app, it starts on the **Start** screen: type what the agent should do, pick a repository (a new workspace) or an existing workspace (a new session on its own branch, which wakes a sleeping workspace first), pick Claude Code, Codex, OpenCode or Gemini, and press **Start**. Anvil starts the sandbox and the agent on the server, so it begins working without the terminal being open anywhere. Claude Code sessions then show up in the Claude app under Code (with Remote Control on); for Codex, open the session and press **Pair phone**. The task is the first message for Claude Code and Codex; OpenCode and Gemini start without it. The **Start** screen is also in the dashboard's sidebar and bottom bar.

- **iPhone or iPad:** open Anvil in Safari, tap Share → **Add to Home Screen**.
- **Mac:** in Safari, File → **Add to Dock** (macOS Sonoma or later). In Chrome or Edge, use the install icon in the address bar.

On iPhone and iPad the app has its own sign-in, separate from Safari: sign in once in the app, and it lasts 30 days. Your phone must be able to reach Anvil, for example on your network or over a VPN such as Tailscale. HTTPS (see [Caddy Reverse Proxy](#caddy-reverse-proxy)) is recommended.

Over the API, `POST /sessions` takes `startAgent` and `instruction`, `POST /sessions/<id>/threads` takes `start`, and `POST /sessions/<id>/agent/start` starts the agent of a running workspace (or of one of its sessions, with `{"thread": "<id>"}`).

## Scheduled Tasks

Automated tasks can run on a schedule. In the dashboard, choose a frequency under **When** in the task composer (hourly, daily, weekdays, weekly or a custom cron expression); the schedule uses your browser's time zone. The Schedules list shows the next and last run and lets you run, pause or delete a schedule.

**Agent** picks who does the work: OpenCode, or Claude Code (with Opus, Sonnet, Haiku or Claude Code's default model). Every run starts in a fresh sandbox, so Claude Code needs the Anthropic API key from **Settings**; a `/login` sign-in made inside a workspace does not carry over. Runs that are going, and those that ended in the last three hours, sit in the **Scheduled runs** room in the Studio, with their status, result and pull request. Over the API, `POST /schedules` takes `cron`, `timezone`, optional `name` and a task request under `task`.

**Security & bug audit** under **Start from** in the New schedule form fills in a weekly audit (Mondays at 06:00, up to an hour; change anything before saving). The agent runs the project's dependency scanners, reviews the code, fixes each confirmed problem with a test and opens a pull request. Problems that need a decision are listed in `.anvil/security-report.md` in the same pull request. When it finds nothing, there is no pull request. Add your test commands under **Validation commands** so a fix that breaks them is never published, and allow the scanners' databases (such as `vuln.go.dev` and `registry.npmjs.org`) in the sandbox network policy. It runs with the agent and model you pick.

Runs missed while Anvil is down are skipped rather than replayed, and a run is skipped while the previous run of the same schedule is still active. Tokens are not stored with a schedule; runs use the server's configuration. Task runs record their repository, prompt, branch, commit and pull request link. The agent writes the pull request's title and description itself, in `.git/ANVIL_MERGE_REQUEST.md` (never committed), so the pull request says what changed and why rather than repeating the task; Anvil adds the changed files, validation results and the task, folded away. A run whose agent wrote no summary gets the description from the task, as before.

## Pull Request Reviews

Anvil can review every new pull request in a repository and fix what it finds. A reviewer agent reviews the pull request. If it finds something to fix, an implementer agent fixes it on the pull request's own branch and pushes, and the reviewer looks again, for at most `max_rounds` rounds. It only loops when the review finds something. Anvil keeps one comment on the pull request, edited as the review goes: each round's findings and fixes, what is still open, and questions that need a person. It also comments when the review finds nothing. It never merges.

Set it up under **Reviews** in the sidebar: pick a Forgejo, Gitea, GitLab or GitHub repository, reached through your connection from **Settings → Keys & connections** (GitLab needs the `api` scope, a classic GitHub token `repo`). Anvil checks the repository's open pull requests every minute and reviews each new one, and each new push to one it reviewed, unless `on_push` is off. Pull requests already open when you set it up are left alone: **Review now** reviews one by number. Reviews start right away instead when the git host can send Anvil a webhook: that needs `ANVIL_PUBLIC_URL` set to an address the git host can reach (Forgejo only calls private addresses listed in its `[webhook] ALLOWED_HOST_LIST`) and admin rights on the repository for the connection (Maintainer on GitLab, `admin:repo_hook` on GitHub). Without them the repository is set up anyway, and the list says why there is no webhook.

Settings go in `.anvil/review.yml` on the repository's default branch; every setting is optional. Anvil reads it from the pull request's base branch, never from the pull request itself, so a pull request cannot change how it is reviewed.

```yaml
max_rounds: 3          # review → fix → review …, at most 10
on_push: true          # review again after new pushes, with max_rounds anew
fix_by: author         # the agent that made the pull request, or implementer
drafts: false          # also review draft pull requests
reviewer:   { agent: claude, model: opus }
implementer: { agent: claude, model: sonnet }
fix: [blocking, major] # severities the implementer fixes; minor and nit are listed only
focus: security and error handling
ignore: ["docs/**"]
validation: ["go test ./..."]  # must pass in the sandbox before a fix is pushed
timeout: 30m           # per agent run
enabled: true
```

Pull requests that were merged or closed move to the **Merged & closed** tab. Click a review in the list for its page: each round's findings by severity and whether they were fixed, the fix commits, what needs a person, and **Reviewer session** / **Fixer session**, which open that agent's Claude Code conversation (live while it works). The links in the pull request's comment open the same page (`/?view=reviews&review=<id>&run=<task>`). Claude Code task runs keep their conversation next to the database, in `transcripts/`; `GET /tasks/<id>/chat` returns it in the workspace chat's format. In the Studio, a review's agents sit in a **Pull request reviews** room: each repository has one reviewer and one fixer there, who keep their names from pull request to pull request, shown with the run they are doing or did last ("Reviewer · #59"). When several of a repository's pull requests are reviewed at once, others sit in for the extra runs. Their panel shows that conversation and **Open review**.

Each round's findings and questions go to the Claude Code agent that made the pull request, in its workspace's chat (Anvil wakes it when it sleeps, and a busy agent gets to them after its current work). It fixes them, or says why it leaves one, answers the questions it can, and pushes. Every round has a new reviewer in a new sandbox, which reads those answers and either accepts them or says why they don't hold. What's left for you are the questions the agent can't answer and what the two still disagree on: after the last round, or once a second reviewer rejects the same reason and the agent stands by it. The **implementer**, a fresh agent, fixes the severities under `fix` instead when that agent is gone, isn't Claude Code, waits for an answer of yours, or doesn't reply in time (10 minutes idle, or three times `timeout` when it is busy; Anvil then interrupts it, so the two don't work on the branch at once), and always with `fix_by: implementer`.

`max_rounds` counts per version of the pull request: the loop's own fixes belong to the same review, while new commits from you or your agent start a new one, with all its rounds. Commits pushed during a review are reviewed when it is done. The new review knows what the previous one left open, your answers, and what you dismissed with **Nothing to do**.

Findings are also comments on the lines they are about. Each is posted once, also when later rounds or reviews find it again. A finding without a line, or on a line the git host refuses (GitHub and GitLab only take lines in the diff), is only in the summary comment. Once a later round or review no longer finds a problem, or accepts why it stays, its comment is resolved, whoever fixed it. Forgejo and Gitea can't do that through their API, so there Anvil changes the comment to "Fixed in" with the commit, or the reason, and folds the original text.

What a review leaves open is on its page under **Left for you**: tick the findings that should be fixed, answer the questions, and choose who does it. **Send to** *workspace* gives them, in full, to the Claude Code agent that made the pull request, waking its workspace when it sleeps; when that agent is gone, a new workspace starts on the pull request's branch. An agent that waits for an answer of yours isn't typed to; the page says so. **Fix these now** has the review's own fixer do it, also for severities it normally only lists, and the reviewer checks the result. **Nothing to do** clears it. What the agent pushes is reviewed again, unless `on_push` is off; then press **Review again**. The sidebar counts the open pull requests whose latest review still needs you.

Pull requests from forks are reviewed once and not fixed, since Anvil cannot push to a fork. Nor does the implementer fix a pull request whose branch is the repository's default branch or one your connection protects, or when the connection may not push; its findings are left for you. Pushes the loop makes itself never start another review. A review that was running when Anvil restarted is marked interrupted on the pull request. Over the API: `GET /pr-reviews`, `POST /pr-reviews` (`repoId`, `pullRequest`), `POST /pr-reviews/{id}/follow-up` (`action`: `send`, `fix` or `done`, with `findings`, `answers` and `remarks`), `GET /pr-reviews/needs-you`, and `GET`/`POST /pr-reviews/repos`, `DELETE /pr-reviews/repos/{id}`.

## Notes

Spotted something in a workspace's preview, or in Anvil itself? Press **✎ Note** above the preview, in the bottom-right corner of a preview opened in its own tab, or in the bottom-right corner of Anvil for Anvil itself, and click what you mean (or drag a box around it, or take the whole page). Write what you noticed and save it. Each note keeps a screenshot of the area, the element's CSS path, text and HTML, the page and screen size, and the page's last console errors and failed requests. To collect those, and for the note button in a preview's own tab, Anvil's preview adds two small scripts to the HTML pages it serves; your app itself is not changed. In that tab the button also says how many notes wait for the workspace and gives them all to its agent at once; a busy agent gets them after its current step.

Notes wait on the **Notes** page. Pick one or several and give them to a Claude Code agent: the Main agent or a session of a workspace (Anvil wakes it when it sleeps), or a new workspace on a repository. The agent gets them in its chat, with the screenshots copied to `.git/anvil-notes/` in its workspace so it can open them. As with review follow-ups, Anvil doesn't type into an agent that waits for an answer from you, waits for one that just started, and counts a note as given only once an idle agent starts on it; otherwise the note goes back to open with why. In a preview, **Save and give to** sends the note to the workspace's agent right away. The screenshot is drawn in the browser from the page's elements: web fonts and CSS background images may look different, and very large pages get no screenshot. On a phone the preview opens in its own tab, where its note button works too.

## Claude Code's model

Under **Settings → Claude Code**, pick the model and effort your Claude Code agents use: Opus 5.6 with medium effort unless you change it. Anvil passes them as `--model` and `--effort` at every start of a workspace's agent, also when it continues its conversation, and to Claude tasks. A model set on a workspace or task goes first, and `--effort` is only passed to Claude Code versions that take it. `/model` and `/effort` in a session still change it for that session.

## Brain2

Anvil can send your Claude Code sessions to Brain2, a separate service that keeps each one as a note in your Obsidian vault under `50 Sessions/<repository>/<date> <title> (<id>).md`. Turn it on under **Settings → Brain2** with your Brain2's ingest address (such as `https://brain2.example.com/ingest`) and the token for the `anvil` source. It is per person: only your own workspaces and tasks are sent.

A workspace's session is sent when its Claude Code agent has been idle for three minutes, so a quick follow-up doesn't send it twice, and when the workspace stops, sleeps or is deleted. A task's session is sent when the task ends. Continuing a session updates the same note.

The token never enters a sandbox. Anvil puts `brain2-collect.py` and `scrub.py` in the workspace's `.git/anvil-terminal/`. In the sandbox, the collector turns the transcript into an envelope with secrets removed and writes it to `.git`, which Anvil's server shares. The server checks it (a JSON object of at most 25 MB) and sends it to `<address>/v1/items`. The sandbox needs `python3` 3.9 or newer and `git`.

When Brain2 can't be reached, the session is sent at the next trigger; stopping a workspace never waits for Brain2. A session removed in Brain2 on purpose (it answers 409) is never sent again. Start a conversation with `#no-brain2` to keep it out, or leave a whole repository out under **Settings → Brain2**.

## API Keys and Claude Code

**Settings** in the dashboard manages provider API keys (Anthropic, OpenAI, GitHub, Google, OpenRouter and the other providers Docker Sandboxes supports). Keys are stored with `sbx secret set` in the Docker Sandboxes secret store: the sandbox proxy adds them to agents' API requests, so a key never enters a sandbox, and Anvil never returns a stored value. Keys still set in `/etc/anvil/anvil.env` are shown as coming from the environment. The Forgejo token stays in `anvil.env` because Anvil itself uses it.

To work with Claude Code, set the Anthropic key or sign in with `/login` inside the session, then choose **Start with → Claude Code** for a new session. To continue that session from the Claude app on your Mac or phone, turn on **Remote Control** in Settings (the `claude.remoteControl` sandbox setting) and Claude Code sessions start with Remote Control already running (`claude --remote-control`). Remote Control needs a Claude subscription sign-in rather than an API key.

The workspace's Chat panel then shows **Open in Claude app** instead of the terminal: the Remote Control session is named after the workspace (for example "Anvil · Fix login", plus the session name for extra sessions), and the button opens it directly once Remote Control has connected, or the Claude app's session list before that. Codex sessions show their ChatGPT sign-in and **Pair phone** there instead. **Terminal** in the panel's toolbar switches back to the agent's terminal (for `/login`, for example); the choice is remembered in that browser. `GET /sessions/<id>/agent/link` returns the same link for other clients, which can open Claude Code workspaces in the Claude app when you tap them.

### Chat with Claude Code

Claude Code sessions open as a **Chat** in the workspace's Chat panel: your messages, Claude's replies, and each tool call (commands, edited files with their changes, the to-do list) with its result, folded open when something failed. Claude Code itself keeps running in the sandbox's terminal, so nothing changes about how it works: the chat reads the conversation Claude Code writes, and what you send is typed into the same session. Slash commands such as `/model`, `/compact` and `/resume` work as in the terminal, and typing `/` lists them with what they do: Claude Code's own, plus the project's and your own custom commands and skills from the sandbox (↑↓ to choose, Tab or Enter to fill in, Esc to close; commands marked *menu* open a menu in Claude's screen). **＋ New chat** sends `/clear`, **Stop** presses Escape, and **⇧⇥** switches Claude's mode as Shift+Tab does. When Claude asks for permission or asks a question, the chat shows that part of its screen with its choices as buttons. **Chat · App · Terminal** in the panel's toolbar switches views at any time, and Remote Control and the Claude app keep working next to the chat. The Studio's panel shows the same chat. Over the API, `GET /sessions/<id>/agent/chat` returns the conversation, `POST /sessions/<id>/agent/input` sends a message or presses a prompt's choice, and `GET /sessions/<id>/agent/commands` lists the custom slash commands and skills.

To work with Codex, choose **Start with → Codex**. It uses the OpenAI key, or press **Sign in with ChatGPT** above the terminal: Anvil shows a link and a one-time code (ChatGPT's device code sign-in, so nothing has to reach the sandbox), then offers to restart Codex with the sign-in. The sign-in stays in the workspace's sandbox. Codex starts its remote control in the background; press **Pair phone** above the terminal for a short-lived code, then in the ChatGPT app open Codex → Remote → Enter code manually. Remote control needs a ChatGPT sign-in rather than an API key, and a Codex version with `codex remote-control` (update in the sandbox with `npm install -g @openai/codex@latest` if the button says it is missing).

## Using Anvil from Claude Code (MCP)

Anvil serves an MCP endpoint at `/anvil/mcp`. Add it to Claude Code on your Mac:

```bash
claude mcp add --transport http anvil http://anvil.example.com:8080/anvil/mcp
```

Claude Code can then list repositories; create, stop, restart and delete sessions (a Claude Code or Codex session can be created with a `task`, and its agent starts right away); send messages to a session's OpenCode agent and read the replies; inspect a session's changes; and create, cancel and schedule tasks. From a phone, open a Mac Claude Code session through Remote Control: it uses the same tools.

The endpoint needs a personal access token (Settings → Your account → New access token). Add `--header "Authorization: Bearer $ANVIL_ACCESS_TOKEN"` to the command; the tools then act as you and only see your work. The older shared `ANVIL_MCP_TOKEN` is still accepted and acts as the first administrator.

## GoLand, IntelliJ, and Remote Debugging

Anvil's local Docker Sandbox sessions mount the Anvil host workspace into the microVM. GoLand can open that same working tree through JetBrains Gateway over SSH, avoiding SSHFS and macFUSE. Configure `ANVIL_IDE_USER` to the host account used by Gateway; the **Connect IDE** action grants access to the selected session only. Other sessions stay private until explicitly shared. The guide also covers the optional SSHFS route and IntelliJ's Java remote-debugging proof of concept. GoLand's Go debugger (Delve) is not configured by this integration.

## Continuous integration and releases

GitHub Actions ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) runs the Go tests and the web typecheck and build on every pull request and push to `main`. Pushing a `v*` tag runs [`.github/workflows/release.yml`](.github/workflows/release.yml): it builds the amd64 and arm64 bundles with `scripts/build-release.sh` and publishes them, with a checksum file, as a GitHub release. Installs from those bundles update from the GitHub releases.

## OpenAPI

Anvil exposes a compact OpenAPI document at:

```text
/openapi.json
```

The spec is intentionally small for now and covers the public task/session API surface used by the web UI.

## Caddy Reverse Proxy

Use Caddy in front of Anvil for HTTPS and mobile access. Keep raw OpenCode sandbox ports bound to localhost and access them through Anvil/UI links or a future Anvil proxy rather than exposing sandbox ports directly.

Example `Caddyfile`:

```caddyfile
anvil.example.com {
  reverse_proxy 127.0.0.1:8080
}
```

Then open:

```text
https://anvil.example.com/ui/
```

Anvil's custom chat calls the headless OpenCode API through `/opencode/<session-id>/`, so Caddy only needs to expose the Anvil API server.

## Security Limitations

- Docker Sandboxes provides microVM isolation with a separate Docker daemon, filesystem, and network.
- Network access remains enabled because package managers and model providers may need it.
- Anvil invokes `sbx rm --force <sandbox>` after each run so sandbox state is removed.
- Git push relies on host SSH configuration and does not modify remote URLs to include credentials.
- Accounts separate people's sessions, but app previews are served from Anvil's own address. A preview page could therefore make requests as the person viewing it. Creating access tokens and changing passwords ask for the current password for that reason.

## Troubleshooting Docker Sandboxes Access

- Verify the `sbx` CLI is installed with `sbx --version`.
- Sign in with `sbx login`.
- Confirm OpenCode sandboxes work manually with `sbx run opencode <repo>`.
- Do not use `/tmp` as the test workspace. Create a tiny workspace instead:

```bash
mkdir -p ~/sbx-opencode-test
cd ~/sbx-opencode-test
printf "test\n" > README.md
  ANVIL_OPENAI_API_KEY="$OPENAI_API_KEY" ./anvil run --repo "$PWD" --task "Say hello and do not edit files" --model openai/gpt-5.5
```

- If OpenCode cannot reach model providers, inspect the installed policy syntax with `sbx policy --help` and allow outbound network access for the OpenCode sandbox according to that `sbx` version.
- If sandbox creation fails during `PREPARE IMAGE` with `No space left on device`, the full disk is likely Docker Sandboxes image/layer storage rather than the repository workspace. Check `df -h`, `df -ih`, `sbx ls`, `sbx template ls`, and `sbx diagnose`. Remove old sandboxes with `sbx rm --force <sandbox>` or use `sbx reset` as a last resort if you are okay removing all Docker Sandboxes state.
- If a task times out, retry with a longer `--timeout` and `--keep-workspace` for inspection.
- Docker Sandboxes may report `ERROR: inspect exec: context deadline exceeded` even when the agent created useful repository changes. Check `git status` in the workspace. If changes exist, Anvil treats the agent error as non-fatal and continues with validation and publishing.
- If you keep a sandbox for debugging, keep the workspace too. A sandbox whose host workspace was deleted cannot be entered and should be removed with `sbx rm --force <sandbox>`.

## Planned Work

Future milestones can add Forgejo REST API pull-request creation using a separate API token, webhook-driven jobs, richer repository profiles, status reporting, PR update/retry flows, and stronger sandboxing.

## License

Anvil is licensed under the [Apache License 2.0](LICENSE).
