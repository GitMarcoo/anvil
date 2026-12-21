package validation

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestValidationSuccessAndFailure(t *testing.T) {
	workspace := t.TempDir()
	validator := New(&bytes.Buffer{}, &bytes.Buffer{}, time.Minute)
	results, err := validator.Run(context.Background(), workspace, []Command{{Name: "go version", Program: "go", Args: []string{"version"}, Required: true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !results[0].Passed {
		t.Fatalf("expected passing result: %+v", results)
	}

	results, err = validator.Run(context.Background(), workspace, []Command{{Name: "go test ./missing", Program: "go", Args: []string{"test", "./missing"}, Required: true}})
	var failure FailureError
	if !errors.As(err, &failure) {
		t.Fatalf("expected FailureError, got %v", err)
	}
	if len(results) != 1 || results[0].Passed {
		t.Fatalf("expected failing result: %+v", results)
	}
}

func TestValidationContextCancellation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses Unix shell fixture")
	}
	workspace := t.TempDir()
	script := filepath.Join(workspace, "sleep.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := New(&bytes.Buffer{}, &bytes.Buffer{}, time.Minute).Run(ctx, workspace, []Command{{Name: "sleep", Program: script, Required: true}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestParseCommand(t *testing.T) {
	command, err := ParseCommand("go test ./...")
	if err != nil {
		t.Fatal(err)
	}
	if command.Program != "go" || len(command.Args) != 2 || !command.Required {
		t.Fatalf("unexpected command: %+v", command)
	}
}

// fakeSBX puts an sbx on PATH that records the sandbox it was asked for and
// runs the command here, as the sandbox would.
func fakeSBX(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "sbx.log")
	script := "#!/bin/sh\n[ \"$1\" = exec ] && [ \"$3\" = -- ] || exit 99\nprintf '%s\\n' \"$2\" >> " + log + "\nshift 3\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "sbx"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestValidationRunsInTheSandbox(t *testing.T) {
	log := fakeSBX(t)
	workspace := filepath.Join(t.TempDir(), "it's a repo")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	where := Command{Name: "pwd", Program: "pwd", Required: true}
	// Arguments reach the program unchanged, never read by the shell.
	quoted := Command{Name: "printf", Program: "printf", Args: []string{"%s|", "a'b", "$HOME", "; echo x"}, Required: true}
	var out bytes.Buffer
	results, err := NewInSandbox(&out, &out, time.Minute, "anvil-task").Run(context.Background(), workspace, []Command{where, quoted})
	if err != nil || len(results) != 2 || !results[0].Passed || !results[1].Passed {
		t.Fatalf("results = %+v, err = %v, output %q", results, err, out.String())
	}
	if got := strings.TrimSpace(results[0].Output); got != workspace {
		t.Fatalf("ran in %q, want %q", got, workspace)
	}
	if got := results[1].Output; got != "a'b|$HOME|; echo x|" {
		t.Fatalf("arguments arrived as %q", got)
	}
	data, _ := os.ReadFile(log)
	if strings.TrimSpace(string(data)) != "anvil-task\nanvil-task" {
		t.Fatalf("sbx was asked for %q", data)
	}
	failing, _ := ParseCommand("false")
	if _, err := NewInSandbox(&out, &out, time.Minute, "anvil-task").Run(context.Background(), workspace, []Command{failing}); !errors.As(err, new(FailureError)) {
		t.Fatalf("a failing command in the sandbox = %v", err)
	}
}
