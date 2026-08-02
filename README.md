# Anvil

Anvil runs coding agents against Git repositories in isolated Docker containers. This MVP supports local execution only: clone a repository, create an `agent/<task-id>` branch, run OpenCode in a container, stream logs, and show the resulting Git status and diff summary.

## Not Included Yet

- No Forgejo API integration.
- No branch pushing.
- No commits created by the controller.
- No pull requests.
- No database, web server, job queue, Kubernetes, or ORM.

## Architecture

- `cmd/anvil`: Cobra CLI and run orchestration.
- `internal/config`: CLI, environment, and default configuration precedence.
- `internal/git`: local Git operations through `os/exec` without shell interpolation.
- `internal/task`: task model, task IDs, and branch names.
- `internal/workspace`: temporary workspace creation and cleanup.
- `internal/runner`: Docker Engine API runner and OpenCode prompt construction.
- `images/base`: starter agent image.

## Prerequisites

- Go 1.26 or newer available in this environment.
- Git.
- Docker Engine accessible by the current user.
- An OpenCode-capable Docker image.

## Build

```bash
make build
```

## Test And Validate

```bash
make test
make lint
```

`make lint` currently runs `go vet ./...`. `golangci-lint` is not included until a project config is added.

## Build The Base Image

```bash
make image
```

The starter image is Go-oriented and includes Git, CA certificates, common shell tools, and OpenCode. Later images can target Node, Kotlin, or other stacks by adding the relevant toolchains while preserving the same `/workspace` contract and non-root user.

## Run Example

```bash
anvil run \
  --repo https://forgejo.example.com/marco/example-api.git \
  --task "Add a health endpoint and tests"
```

Useful debug form:

```bash
go run ./cmd/anvil run \
  --repo https://forgejo.example.com/marco/example-api.git \
  --task "Add a health endpoint and tests" \
  --image anvil-base:latest \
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

## Environment Variables

Configuration precedence is CLI flags, then environment variables, then defaults.

- `ANVIL_IMAGE`: default Docker image.
- `ANVIL_MODEL`: default OpenCode model.
- `ANVIL_TIMEOUT`: default timeout, such as `45m`.
- `ANVIL_WORKSPACE_ROOT`: default workspace parent directory.

Do not store secrets in Anvil configuration. Repository URLs containing credentials are rejected.

## OpenCode Invocation

This MVP assumes the task image contains an `opencode` binary and invokes it as:

```bash
opencode run --model <configured-model> <prompt>
```

The command runs from `/workspace`, where only the cloned repository is mounted writable. The container runs with the host Anvil process UID/GID, with a private writable tmpfs home at `/tmp/anvil-home`. If OpenCode changes its non-interactive CLI, update `internal/runner/docker.go`.

## Security Limitations

- Containers run with the host Anvil process UID/GID, preserving non-root execution when Anvil itself is non-root.
- OpenCode home and XDG directories are backed by a private writable tmpfs at `/tmp/anvil-home` with mode `0700`.
- The Docker socket is not mounted.
- Privileged mode is disabled.
- Only the cloned repository is mounted.
- CPU is limited to 2 cores and memory to 4 GB.
- Network access remains enabled because package managers and model providers may need it.
- Docker isolation is not a sandbox boundary for untrusted hostile code.

## Troubleshooting Docker Access

- Verify Docker is running with `docker info`.
- Ensure your user can access the Docker socket.
- Confirm the image exists with `docker image ls` or build it with `make image`.
- If a task times out, retry with a longer `--timeout` and `--keep-workspace` for inspection.

## Planned Forgejo Integration

Future milestones can add Forgejo authentication, branch pushing, commit creation policy, pull request creation, webhook-driven jobs, and status reporting. Those behaviours are intentionally absent from this MVP.
