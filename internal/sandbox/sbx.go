package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

const sbxOpenCodeAgent = "opencode"

type SBX struct {
	stdout io.Writer
	stderr io.Writer
}

func NewSBX(stdout, stderr io.Writer) *SBX {
	return &SBX{stdout: stdout, stderr: stderr}
}

func (s *SBX) Run(ctx context.Context, spec Spec) error {
	if spec.Timeout <= 0 {
		return fmt.Errorf("sandbox timeout must be greater than zero")
	}
	runCtx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()

	name := sandboxName(spec.ID)
	defer s.remove(name)

	cmd := exec.CommandContext(runCtx, "sbx", buildSBXRunArgs(name, spec)...)
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	cmd.Env = os.Environ()
	err := cmd.Run()
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("execution timed out after %s", spec.Timeout)
	}
	if runCtx.Err() != nil {
		return fmt.Errorf("execution cancelled: %w", runCtx.Err())
	}
	if err != nil {
		return fmt.Errorf("run docker sandbox: %w", err)
	}
	return nil
}

func buildSBXRunArgs(name string, spec Spec) []string {
	args := []string{"run", "--name", name}
	if spec.Template != "" {
		args = append(args, "--template", spec.Template)
	}
	args = append(args, sbxOpenCodeAgent, spec.WorkspacePath)
	if len(spec.Command) > 1 && spec.Command[0] == sbxOpenCodeAgent {
		args = append(args, "--")
		args = append(args, spec.Command[1:]...)
	}
	return args
}

func sandboxName(id string) string {
	return "anvil-" + id
}

func (s *SBX) remove(name string) {
	cmd := exec.Command("sbx", "rm", "--force", name)
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	cmd.Env = os.Environ()
	_ = cmd.Run()
}
