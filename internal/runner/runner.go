package runner

import (
	"context"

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
	})
}

func buildOpenCodeCommand(t task.Task) []string {
	return []string{"opencode", "run", "--model", t.Model, "--dangerously-skip-permissions", BuildPrompt(t, sandbox.WorkspacePath)}
}
