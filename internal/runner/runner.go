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
		Template:      t.Template,
		Command:       buildOpenCodeCommand(t),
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

func buildOpenCodeCommand(t task.Task) []string {
	return []string{"opencode", "run", "--auto", "--model", t.Model, BuildPrompt(t, sandbox.WorkspacePath)}
}
