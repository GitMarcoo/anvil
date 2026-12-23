package runner

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"anvil/internal/sandbox"
	"anvil/internal/task"
)

func TestBuildCommandPerAgent(t *testing.T) {
	work := task.Task{Description: "fix it", WorkingBranch: "anvil/x", BaseBranch: "main", Model: "openai/gpt-5.5"}
	prompt := BuildPrompt(work, sandbox.WorkspacePath)

	if got, want := buildCommand(work), []string{"opencode", "run", "--auto", "--model", "openai/gpt-5.5", prompt}; !reflect.DeepEqual(got, want) {
		t.Fatalf("opencode command = %#v", got)
	}

	work.Agent, work.Model = "claude", ""
	if got, want := buildCommand(work), []string{"sh", "-c", claudeTranscriptScript, "claude", "", "-p", "--permission-mode", "bypassPermissions", prompt}; !reflect.DeepEqual(got, want) {
		t.Fatalf("claude command = %#v", got)
	}
	work.Model, work.Effort = "opus", "medium"
	if got, want := buildCommand(work), []string{"sh", "-c", claudeTranscriptScript, "claude", "medium", "-p", "--permission-mode", "bypassPermissions", "--model", "opus", prompt}; !reflect.DeepEqual(got, want) {
		t.Fatalf("claude command with model = %#v", got)
	}
}

// The run converts its conversation for Brain2 when Anvil put the collector
// in .git, and leaves nothing otherwise.
func TestClaudeRunLeavesABrain2Envelope(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	bin, home, repo := t.TempDir(), t.TempDir(), t.TempDir()
	claude := "#!/bin/sh\nmkdir -p \"$CLAUDE_CONFIG_DIR/projects/-repo\"\n" +
		`printf '%s\n' '{"type":"user","uuid":"u1","sessionId":"run-1","cwd":"/repo","timestamp":"2026-12-22T10:00:00Z","message":{"role":"user","content":"Fix it"}}' >"$CLAUDE_CONFIG_DIR/projects/-repo/run-1.jsonl"` + "\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(claude), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		command := exec.Command("sh", "-c", claudeTranscriptScript, "claude", "", "-p", "Fix it")
		command.Dir = repo
		command.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "CLAUDE_CONFIG_DIR="+home)
		return command.Run()
	}
	if err := os.MkdirAll(filepath.Join(repo, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	envelope := filepath.Join(repo, ".git", "anvil-brain2.json")
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(envelope); !os.IsNotExist(err) {
		t.Fatal("without the collector there should be no envelope")
	}
	for _, name := range []string{"brain2-collect.py", "scrub.py"} {
		data, err := os.ReadFile(filepath.Join("..", "server", "agentstate", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".git", "anvil-terminal", name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(envelope)
	var item struct {
		Source     string `json:"source"`
		ExternalID string `json:"external_id"`
	}
	if err != nil || json.Unmarshal(data, &item) != nil || item.Source != "anvil" || item.ExternalID != "run-1" {
		t.Fatalf("envelope = %s, %v", data, err)
	}
}

// The effort reaches Claude Code only when it takes --effort.
func TestClaudeRunPassesTheEffort(t *testing.T) {
	for _, help := range []string{"  --effort <level>  Effort", "  --model <model>"} {
		bin, repo := t.TempDir(), t.TempDir()
		_ = os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
		claude := "#!/bin/sh\nif [ \"$1\" = --help ]; then echo '" + help + "'; exit 0; fi\necho \"$@\" > args\n"
		if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(claude), 0o755); err != nil {
			t.Fatal(err)
		}
		command := exec.Command("sh", "-c", claudeTranscriptScript, "claude", "medium", "-p", "Fix it")
		command.Dir = repo
		command.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "CLAUDE_CONFIG_DIR="+t.TempDir())
		if err := command.Run(); err != nil {
			t.Fatal(err)
		}
		args, _ := os.ReadFile(filepath.Join(repo, "args"))
		if want := strings.Contains(help, "--effort"); strings.Contains(string(args), "--effort medium") != want || !strings.HasPrefix(string(args), "-p Fix it") {
			t.Errorf("with help %q claude got %q", help, args)
		}
	}
}
