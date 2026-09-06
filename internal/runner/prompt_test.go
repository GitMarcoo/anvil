package runner

import (
	"strings"
	"testing"
	"time"

	"anvil/internal/task"
)

func TestBuildPrompt(t *testing.T) {
	prompt := BuildPrompt(task.Task{
		Description:   "Add a health endpoint and tests",
		WorkingBranch: "agent/test",
		BaseBranch:    "main",
		Timeout:       time.Minute,
	}, "/workspace")
	for _, want := range []string{"Add a health endpoint", "/workspace", "agent/test", "Inspect the existing code", "Run available tests", "## Why", "## What Was Implemented", "## Validation", "## Files Changed"} {
		if !strings.Contains(strings.ToLower(prompt), strings.ToLower(want)) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}
