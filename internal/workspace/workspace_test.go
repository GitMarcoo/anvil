package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateAndRemove(t *testing.T) {
	m := NewManager(t.TempDir())
	path, err := m.Create("20260802-120000-abcdef12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("workspace still exists or unexpected error: %v", err)
	}
}

func TestCreateRejectsUnsafeTaskID(t *testing.T) {
	m := NewManager(t.TempDir())
	if _, err := m.Create("../bad"); err == nil {
		t.Fatal("expected error")
	}
}

func TestEnsureAgentInstructionsStaysOutsideRepository(t *testing.T) {
	workspaceRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspaceRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsureAgentInstructions(workspaceRoot); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(workspaceRoot, ".git", AgentInstructionsFilename))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "0.0.0.0") || !strings.Contains(string(content), "5173") {
		t.Fatal("agent instructions do not include preview guidance")
	}
	if _, err := os.Stat(filepath.Join(workspaceRoot, AgentInstructionsFilename)); !os.IsNotExist(err) {
		t.Fatalf("instructions unexpectedly appear in cloned repo: %v", err)
	}
}

func TestOpenCodeDataHomeIsIgnoredGitMetadata(t *testing.T) {
	if got, want := OpenCodeDataHome("/workspaces/anvil-session/repo"), "/workspaces/anvil-session/repo/.git/anvil-opencode-data"; got != want {
		t.Fatalf("OpenCode data home = %q, want %q", got, want)
	}
}
