# Anvil

Anvil runs coding agents against Git repositories in isolated Docker Sandboxes. It clones a repository, creates an `agent/<task-id>` branch, runs OpenCode through the `sbx` CLI, reports changes, and can validate, commit, and push the agent branch for manual pull-request creation.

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
- `--template`: optional Docker Sandboxes template image, such as `docker.io/owner/anvil-opencode:v1`.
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

- `ANVIL_MODEL`: default OpenCode model.
- `ANVIL_TEMPLATE`: default Docker Sandboxes template image.
- `ANVIL_TIMEOUT`: default timeout, such as `45m`.
- `ANVIL_WORKSPACE_ROOT`: default workspace parent directory.
- `ANVIL_AUTHOR_NAME`: default commit author name.
- `ANVIL_AUTHOR_EMAIL`: default commit author email.

Do not store secrets in Anvil configuration. HTTPS repository URLs containing credentials are rejected. SSH authentication uses the host Git process and the host user's existing SSH configuration.

## Publish Flow

When `--create-pr` is set and meaningful changes exist, Anvil:

1. Runs configured validation commands.
2. Stops if required validation fails.
3. Stages changed files.
4. Creates a commit on the existing `agent/<task-id>` branch.
5. Pushes the current `agent/<task-id>` branch without force-pushing.
6. Prints the pushed branch and instructions for manually creating a pull request.

Anvil does not call the Forgejo API and never merges a pull request automatically.

## SSH Authentication

Git clone, commit, and push run on the host through `exec.CommandContext`. For SSH repository URLs such as `ssh://git@git.example.com:30222/marco/example.git`, Git uses the host user's existing SSH config, known hosts, keys, and agent. Anvil does not mount SSH keys, SSH agents, or host `.ssh` directories into the coding-agent sandbox.

Use a dedicated Git/Forgejo bot account or deploy key with the minimum repository permissions needed to push agent branches. Configure branch protection so pull requests require human review and required checks before merge.

## OpenCode Invocation

This milestone assumes Docker Sandboxes supports the OpenCode agent and invokes it through `sbx` as:

```bash
sbx run --name <task-sandbox> [--template <template-image>] opencode <repository-path> -- run --model <configured-model> <prompt>
```

Docker Sandboxes runs the agent inside an isolated microVM sandbox with its own Docker daemon, filesystem, and network.

## Custom Templates

Use a Docker Sandboxes template when Anvil tasks need preinstalled tools, language runtimes, or shared environment setup. A template should extend the OpenCode sandbox template because Anvil currently starts the `opencode` agent:

```dockerfile
FROM docker/sandbox-templates:opencode
USER root
RUN apt-get update && apt-get install -y jq
USER agent
```

Build and publish or load the template with Docker Sandboxes, then pass it to Anvil with `--template` or `ANVIL_TEMPLATE`. Task prompts and repository-specific instructions remain runtime data passed by Anvil; do not bake per-task prompts or secrets into the template image.

## Failure Recovery

- If validation fails, Anvil does not stage, commit, push, or create a PR.
- If commit succeeds but push fails, Anvil preserves the workspace and prints the branch and commit SHA.
- If push succeeds, Anvil prints the branch and commit to use for manual PR creation.
- Use `--keep-workspace` during rollout to inspect failed runs.

## Security Limitations

- Docker Sandboxes provides microVM isolation with a separate Docker daemon, filesystem, and network.
- Network access remains enabled because package managers and model providers may need it.
- Anvil invokes `sbx rm --force <sandbox>` after each run so sandbox state is removed.
- Git push relies on host SSH configuration and does not modify remote URLs to include credentials.

## Troubleshooting Docker Sandboxes Access

- Verify the `sbx` CLI is installed with `sbx --version`.
- Sign in with `sbx login`.
- Confirm OpenCode sandboxes work manually with `sbx run opencode <repo>`.
- If a task times out, retry with a longer `--timeout` and `--keep-workspace` for inspection.

## Planned Work

Future milestones can add Forgejo REST API pull-request creation using a separate API token, webhook-driven jobs, richer repository profiles, status reporting, PR update/retry flows, and stronger sandboxing.
