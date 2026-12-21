package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestClaudeConversationsOutliveTheSandbox runs the start script's first part
// twice, as after the sandbox was removed and created again: the conversation
// written before is still there to continue.
func TestClaudeConversationsOutliveTheSandbox(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work tree")
	keep := filepath.Join(root, "host", ".git", "anvil-claude", "projects")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	start := func(home string) string {
		t.Helper()
		script := `anvil_claude_projects="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/$(pwd | sed 's/[^A-Za-z0-9]/-/g')"; ` +
			claudeKeepConversations(keep) +
			`if ls "$anvil_claude_projects"/*.jsonl >/dev/null 2>&1; then echo continue; else echo new; fi`
		command := exec.Command("sh", "-c", script)
		command.Dir = work
		command.Env = append(os.Environ(), "HOME="+home, "CLAUDE_CONFIG_DIR=")
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		return strings.TrimSpace(string(output))
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, work)

	// An older start left a conversation in the sandbox itself.
	first := filepath.Join(root, "sandbox-1")
	inSandbox := filepath.Join(first, ".claude", "projects", name)
	if err := os.MkdirAll(filepath.Join(inSandbox, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inSandbox, "old.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := start(first); got != "continue" {
		t.Fatalf("first start: %s", got)
	}
	if info, err := os.Lstat(inSandbox); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the sandbox folder is not a link: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(keep, name, "old.jsonl")); err != nil {
		t.Fatalf("not moved to the host: %v", err)
	}
	// Claude Code writes through the link.
	if err := os.WriteFile(filepath.Join(inSandbox, "new.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The sandbox is removed and a new one starts with empty volumes.
	if got := start(filepath.Join(root, "sandbox-2")); got != "continue" {
		t.Fatalf("after a new sandbox: %s", got)
	}
	if _, err := os.Stat(filepath.Join(root, "sandbox-2", ".claude", "projects", name, "new.jsonl")); err != nil {
		t.Fatalf("the conversation is gone: %v", err)
	}
	// Starting again in the same sandbox keeps the link.
	if got := start(filepath.Join(root, "sandbox-2")); got != "continue" {
		t.Fatalf("second start: %s", got)
	}

	// A sandbox holding an older copy of a kept conversation doesn't replace it.
	stale := filepath.Join(root, "sandbox-3", ".claude", "projects", name)
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "new.jsonl"), []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keep, name, "new.jsonl"), []byte("{}\nnewer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(stale, "new.jsonl"), past, past); err != nil {
		t.Fatal(err)
	}
	if got := start(filepath.Join(root, "sandbox-3")); got != "continue" {
		t.Fatalf("stale sandbox: %s", got)
	}
	if data, _ := os.ReadFile(filepath.Join(keep, name, "new.jsonl")); string(data) != "{}\nnewer\n" {
		t.Fatalf("the kept conversation was replaced by %q", data)
	}
}
