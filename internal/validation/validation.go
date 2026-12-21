package validation

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

const maxRetainedOutput = 64 * 1024

type Command struct {
	Name     string
	Program  string
	Args     []string
	Required bool
}

type Result struct {
	Command  Command
	ExitCode int
	Output   string
	Duration time.Duration
	Passed   bool
}

type FailureError struct {
	Results []Result
}

func (e FailureError) Error() string { return "required validation failed" }

type Validator struct {
	stdout  io.Writer
	stderr  io.Writer
	timeout time.Duration
	// sandbox is the Docker Sandbox the commands run in; empty runs them on
	// this machine (New, for local use and tests).
	sandbox string
}

func New(stdout, stderr io.Writer, timeout time.Duration) *Validator {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return &Validator{stdout: stdout, stderr: stderr, timeout: timeout}
}

// NewInSandbox runs the commands inside the named Docker Sandbox, in the same
// directory, which the sandbox mounts at the same path. Validation runs code
// the agent wrote, and the commands come from whoever started the task, so
// Anvil never runs them on its own host, where they could read its keys and
// every account's tokens.
func NewInSandbox(stdout, stderr io.Writer, timeout time.Duration, sandbox string) *Validator {
	validator := New(stdout, stderr, timeout)
	validator.sandbox = sandbox
	return validator
}

// command is the process that runs one validation command in dir.
func (v *Validator) command(ctx context.Context, dir string, command Command) *exec.Cmd {
	if v.sandbox == "" {
		cmd := exec.CommandContext(ctx, command.Program, command.Args...)
		cmd.Dir = dir
		return cmd
	}
	script := "cd " + shellQuote(dir) + " && exec " + shellQuote(command.Program)
	for _, arg := range command.Args {
		script += " " + shellQuote(arg)
	}
	// A login shell gives the sandbox's own PATH, as in its terminal.
	return exec.CommandContext(ctx, "sbx", "exec", v.sandbox, "--", "sh", "-lc", script)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func ParseCommand(raw string) (Command, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return Command{}, fmt.Errorf("empty validation command")
	}
	return Command{Name: raw, Program: fields[0], Args: fields[1:], Required: true}, nil
}

func ParseCommands(raw []string) ([]Command, error) {
	commands := make([]Command, 0, len(raw))
	for _, value := range raw {
		command, err := ParseCommand(value)
		if err != nil {
			return nil, err
		}
		commands = append(commands, command)
	}
	return commands, nil
}

func (v *Validator) Run(ctx context.Context, workspace string, commands []Command) ([]Result, error) {
	results := make([]Result, 0, len(commands))
	for _, command := range commands {
		result, err := v.runOne(ctx, workspace, command)
		results = append(results, result)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return results, err
			}
			return results, fmt.Errorf("run validation %q: %w", command.Name, err)
		}
		if command.Required && !result.Passed {
			return results, FailureError{Results: results}
		}
	}
	return results, nil
}

func (v *Validator) runOne(ctx context.Context, workspace string, command Command) (Result, error) {
	if command.Program == "" {
		return Result{Command: command}, fmt.Errorf("validation program is required")
	}
	cmdCtx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()

	start := time.Now()
	cmd := v.command(cmdCtx, workspace, command)
	retained := &boundedBuffer{limit: maxRetainedOutput}
	cmd.Stdout = io.MultiWriter(v.stdout, retained)
	cmd.Stderr = io.MultiWriter(v.stderr, retained)
	err := cmd.Run()
	result := Result{Command: command, Duration: time.Since(start), Output: retained.String(), Passed: err == nil}
	if cmd.ProcessState != nil {
		result.ExitCode = cmd.ProcessState.ExitCode()
	} else if errors.Is(cmdCtx.Err(), context.DeadlineExceeded) {
		result.ExitCode = -1
	}
	if cmdCtx.Err() != nil {
		return result, cmdCtx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return result, nil
		}
		return result, err
	}
	return result, nil
}

type boundedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	remaining := b.limit - b.buf.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.buf.Write(p[:remaining])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string { return b.buf.String() }
