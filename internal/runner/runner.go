package runner

import (
	"context"
	"os"

	"anvil/internal/sandbox"
	"anvil/internal/task"
)

type Sandbox interface {
	Run(ctx context.Context, spec sandbox.Spec) error
}

type Runner struct {
	sandbox Sandbox
}

func New(sandbox Sandbox) *Runner {
	return &Runner{sandbox: sandbox}
}

func (r *Runner) Run(ctx context.Context, t task.Task) error {
	return r.sandbox.Run(ctx, sandbox.Spec{
		ID:            t.ID,
		Agent:         t.Agent,
		Template:      t.Template,
		Command:       buildCommand(t),
		WorkspacePath: t.WorkspacePath,
		KeepSandbox:   t.KeepSandbox,
		PublishPorts:  t.PublishPorts,
		Timeout:       t.Timeout,
		Model:         t.Model,
		OpenAIAPIKey:  firstNonEmpty(os.Getenv("ANVIL_OPENAI_API_KEY"), os.Getenv("OPENAI_API_KEY")),
	})
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func buildCommand(t task.Task) []string {
	if t.Agent == "claude" {
		return buildClaudeCommand(t)
	}
	return buildOpenCodeCommand(t)
}

// claudeTranscriptScript runs Claude Code with the arguments after it, then
// copies the conversation it wrote to .git/anvil-transcript.jsonl, so the run
// can still be read once the sandbox is gone. A fresh task sandbox has only
// this run's transcript.
const claudeTranscriptScript = `claude "$@"; status=$?; ` +
	`f=$(ls -t "${CLAUDE_CONFIG_DIR:-$HOME/.claude}"/projects/*/*.jsonl 2>/dev/null | head -n 1); ` +
	`[ -n "$f" ] && cp "$f" .git/anvil-transcript.jsonl 2>/dev/null; exit $status`

// buildClaudeCommand runs Claude Code headless. The sandbox is the boundary,
// so it doesn't stop to ask for permission.
func buildClaudeCommand(t task.Task) []string {
	command := []string{"sh", "-c", claudeTranscriptScript, "claude", "-p", "--permission-mode", "bypassPermissions"}
	if t.Model != "" {
		command = append(command, "--model", t.Model)
	}
	return append(command, BuildPrompt(t, sandbox.WorkspacePath))
}

func buildOpenCodeCommand(t task.Task) []string {
	return []string{"opencode", "run", "--auto", "--model", t.Model, BuildPrompt(t, sandbox.WorkspacePath)}
}
