package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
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

	name := Name(spec.ID)
	if !spec.KeepSandbox {
		defer s.remove(name)
	}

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

func (s *SBX) CreateSession(ctx context.Context, spec SessionSpec) error {
	name := Name(spec.ID)
	agent := spec.Agent
	if agent == "" {
		agent = sbxOpenCodeAgent
	}
	args := []string{"create", "--name", name}
	if spec.Template != "" {
		args = append(args, "--template", spec.Template)
	}
	args = append(args, agent, spec.WorkspacePath)
	cmd := exec.CommandContext(ctx, "sbx", args...)
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("create docker sandbox: %w", err)
	}
	for _, port := range spec.PublishPorts {
		if port == "" {
			continue
		}
		cmd := exec.CommandContext(ctx, "sbx", "ports", name, "--publish", port)
		cmd.Stdout = s.stdout
		cmd.Stderr = s.stderr
		cmd.Env = os.Environ()
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("publish docker sandbox port %q: %w", port, err)
		}
	}
	return nil
}

func (s *SBX) StartOpenCodeWeb(ctx context.Context, id string, workspacePath string, port string) error {
	if port == "" {
		port = "4096"
	}
	cmd := exec.CommandContext(ctx, "sbx", "exec", Name(id), "--", "sh", "-lc", "cd "+shellQuote(workspacePath)+" && exec opencode web --hostname 0.0.0.0 --port "+shellQuote(port))
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start opencode web: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func (s *SBX) PublishedHostPort(ctx context.Context, id string, sandboxPort string) (string, error) {
	if sandboxPort == "" {
		sandboxPort = "4096"
	}
	cmd := exec.CommandContext(ctx, "sbx", "ports", Name(id))
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("list docker sandbox ports: %w", err)
	}
	return parsePublishedHostPort(string(out), sandboxPort), nil
}

func parsePublishedHostPort(output string, sandboxPort string) string {
	pattern := regexp.MustCompile(`127\.0\.0\.1:([0-9]+)->` + regexp.QuoteMeta(sandboxPort) + `/tcp`)
	match := pattern.FindStringSubmatch(output)
	if len(match) == 2 {
		return match[1]
	}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 4 && fields[0] == "127.0.0.1" && fields[2] == sandboxPort && fields[3] == "tcp" {
			return fields[1]
		}
	}
	return ""
}

func (s *SBX) Remove(ctx context.Context, id string) error {
	cmd := exec.CommandContext(ctx, "sbx", "rm", "--force", Name(id))
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("remove docker sandbox: %w", err)
	}
	return nil
}

func buildSBXRunArgs(name string, spec Spec) []string {
	args := []string{"run", "--name", name}
	if spec.Template != "" {
		args = append(args, "--template", spec.Template)
	}
	for _, port := range spec.PublishPorts {
		if port != "" {
			args = append(args, "--publish", port)
		}
	}
	args = append(args, sbxOpenCodeAgent, spec.WorkspacePath)
	if len(spec.Command) > 1 && spec.Command[0] == sbxOpenCodeAgent {
		args = append(args, "--")
		args = append(args, spec.Command[1:]...)
	}
	return args
}

func (s *SBX) remove(name string) {
	cmd := exec.Command("sbx", "rm", "--force", name)
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	cmd.Env = os.Environ()
	_ = cmd.Run()
}
