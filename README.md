# Anvil

Anvil runs coding agents against Git repositories in isolated Docker containers. It clones a repository, creates an `agent/<task-id>` branch, runs OpenCode, reports changes, and can validate, commit, and push the agent branch for manual pull-request creation.

## Not Included Yet

- No Forgejo REST API integration yet.
- No automatic pull-request creation or merging.
- No API token handling yet.
- No database, web server, job queue, Kubernetes, or ORM.

## Architecture

- `cmd/anvil`: Cobra CLI and run orchestration.
- `internal/config`: CLI, environment, and default configuration precedence.
- `internal/git`: Git operations through `os/exec` without shell interpolation.
- `internal/task`: task model, task IDs, and branch names.
- `internal/workspace`: temporary workspace creation and cleanup.
- `internal/runner`: Docker Engine API runner and OpenCode prompt construction.
- `internal/validation`: trusted command execution without `sh -c`.
- `internal/policy`: prohibited-path and change-size checks.
- `images/base`: starter agent image.

## Prerequisites

- Go 1.26 or newer available in this environment.
- Git.
- Docker Engine accessible by the current user.
- An OpenCode-capable Docker image.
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

## Build The Base Image

```bash
make image
```

The starter image is Go-oriented and includes Git, CA certificates, common shell tools, and OpenCode. Later images can target Node, Kotlin, or other stacks by adding the relevant toolchains while preserving the same `/workspace` contract.

## Example Command

```bash
set -a
source /etc/anvil/anvil.env
set +a

./anvil run \
  --repo ssh://git@git.example.com:30222/owner/example.git \
  --task "Add a health endpoint and tests" \
  --image anvil-agent-base:dev \
  --model opencode/deepseek-v4-flash-free \
  --base-branch main \
  --workspace-root /var/lib/anvil/workspaces \
  --validation-command "go test ./..." \
  --validation-command "go vet ./..." \
  --validation-command "go build ./..." \
  --create-pr \
  --keep-workspace \
  --verbose
```

## CLI Flags

- `--repo`: required HTTPS Git clone URL.
- `--task`: required natural-language coding task.
- `--base-branch`: optional base branch. If omitted, Anvil detects `origin/HEAD`.
- `--image`: Docker image used for execution.
- `--model`: OpenCode model used for execution. Default `opencode/deepseek-v4-flash-free`.
- `--timeout`: maximum task duration. Default `30m`.
- `--workspace-root`: parent directory for task workspaces. Default OS temp directory.
- `--keep-workspace`: preserve workspace after execution.
- `--verbose`: enable debug logging.
- `--validation-command`: required validation command; may be supplied multiple times. Parsed into program and arguments, not executed through `sh -c`.
- `--commit-message`: commit message. Default `Apply Anvil task <task-id>`.
- `--create-pr`: stage, commit, and push the agent branch, then print manual pull-request instructions. Default false.
- `--author-name`: Anvil bot commit author name. Default `Anvil Bot`.
- `--author-email`: Anvil bot commit author email. Default `anvil@example.invalid`.

## Environment Variables

Configuration precedence is CLI flags, then environment variables, then defaults.

- `ANVIL_IMAGE`: default Docker image.
- `ANVIL_MODEL`: default OpenCode model.
- `ANVIL_TIMEOUT`: default timeout, such as `45m`.
- `ANVIL_WORKSPACE_ROOT`: default workspace parent directory.
- `ANVIL_AUTHOR_NAME`: default commit author name.
- `ANVIL_AUTHOR_EMAIL`: default commit author email.

Do not store secrets in Anvil configuration. HTTPS repository URLs containing credentials are rejected. SSH authentication uses the host Git process and the host user's existing SSH configuration.

## Publish Flow

When `--create-pr` is set and meaningful changes exist, Anvil:

1. Runs configured validation commands.
2. Stops if required validation fails.
3. Rejects prohibited paths and oversized changes.
4. Stages non-generated changed files.
5. Creates a commit on the existing `agent/<task-id>` branch.
6. Pushes the current `agent/<task-id>` branch without force-pushing.
7. Prints the pushed branch and instructions for manually creating a pull request.

Anvil does not call the Forgejo API and never merges a pull request automatically.

## SSH Authentication

Git clone, commit, and push run on the host through `exec.CommandContext`. For SSH repository URLs such as `ssh://git@git.example.com:30222/marco/example.git`, Git uses the host user's existing SSH config, known hosts, keys, and agent. Anvil never mounts SSH keys, SSH agents, or host `.ssh` directories into the coding-agent container.

Use a dedicated Git/Forgejo bot account or deploy key with the minimum repository permissions needed to push agent branches. Configure branch protection so pull requests require human review and required checks before merge.

## Change Policy

Anvil refuses to commit or push changes touching:

- `.env`
- `*.pem`
- `*.key`
- `id_rsa`
- `id_ed25519`
- `.forgejo/workflows/**`
- `.github/workflows/**`

Initial safety limits are 50 changed files and 500 KiB total changed file size, including untracked files. Generated files such as `__pycache__/**` and `*.pyc` are ignored for staging and pull requests.

## OpenCode Invocation

This milestone assumes the task image contains an `opencode` binary and invokes it as:

```bash
opencode run --model <configured-model> <prompt>
```

The command runs from `/workspace`, where only the cloned repository is mounted writable. The container runs with the host Anvil process UID/GID, with a private writable tmpfs home at `/tmp/anvil-home`.

## Failure Recovery

- If validation fails, Anvil does not stage, commit, push, or create a PR.
- If commit succeeds but push fails, Anvil preserves the workspace and prints the branch and commit SHA.
- If push succeeds, Anvil prints the branch and commit to use for manual PR creation.
- Use `--keep-workspace` during rollout to inspect failed runs.

## Security Limitations

- Containers run with the host Anvil process UID/GID, preserving non-root execution when Anvil itself is non-root.
- OpenCode home and XDG directories are backed by a private writable tmpfs at `/tmp/anvil-home` with mode `0700`.
- The Docker socket is not mounted.
- Privileged mode is disabled.
- Only the cloned repository is mounted.
- CPU is limited to 2 cores and memory to 4 GB.
- Network access remains enabled because package managers and model providers may need it.
- Docker isolation is not a sandbox boundary for untrusted hostile code.
- Git push relies on host SSH configuration and does not modify remote URLs to include credentials.

## Troubleshooting Docker Access

- Verify Docker is running with `docker info`.
- Ensure your user can access the Docker socket.
- Confirm the image exists with `docker image ls` or build it with `make image`.
- If a task times out, retry with a longer `--timeout` and `--keep-workspace` for inspection.

## Planned Work

Future milestones can add Forgejo REST API pull-request creation using a separate API token, webhook-driven jobs, richer repository profiles, status reporting, PR update/retry flows, and stronger sandboxing.
