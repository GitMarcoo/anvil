package validation

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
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
