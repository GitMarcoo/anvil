package runner

import (
	"reflect"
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
	if got, want := buildCommand(work), []string{"sh", "-c", claudeTranscriptScript, "claude", "-p", "--permission-mode", "bypassPermissions", prompt}; !reflect.DeepEqual(got, want) {
		t.Fatalf("claude command = %#v", got)
	}
	work.Model = "opus"
	if got, want := buildCommand(work), []string{"sh", "-c", claudeTranscriptScript, "claude", "-p", "--permission-mode", "bypassPermissions", "--model", "opus", prompt}; !reflect.DeepEqual(got, want) {
		t.Fatalf("claude command with model = %#v", got)
	}
}
