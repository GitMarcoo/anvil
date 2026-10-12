package main

import (
	"strings"
	"testing"

	gitpkg "anvil/internal/git"
	taskpkg "anvil/internal/task"
)

func TestPullRequestBodyExplainsImplementation(t *testing.T) {
	body := pullRequestBody(taskpkg.Task{Description: "Add session overview", WorkingBranch: "agent/test"}, "abc123", gitpkg.ChangeSummary{
		ModifiedTracked: []string{"cmd/anvil/output.go"},
		AddedUntracked:  []string{"cmd/anvil/output_test.go"},
		DiffStat:        " cmd/anvil/output.go      | 10 ++++++----\n 2 files changed",
	}, nil)
	for _, want := range []string{"## Why", "## What Was Implemented", "Add session overview", "`cmd/anvil/output.go`", "`cmd/anvil/output_test.go`", "Diff Summary", "Changed files: `2`"} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not contain %q:\n%s", want, body)
		}
	}
}

func TestPullRequestBodyUsesAgentSummary(t *testing.T) {
	description := "Workspace overview\n\n## Why\n\nKeep workspace state visible.\n\n## What Was Implemented\n\nAdded a responsive branch toolbar and a commit/push action.\n\n## Validation\n\n- go test ./... passed"
	body := pullRequestBody(taskpkg.Task{Description: description, WorkingBranch: "feature/workspace"}, "abc123", gitpkg.ChangeSummary{ModifiedTracked: []string{"web/src/main.tsx"}}, nil)
	for _, want := range []string{"Keep workspace state visible.", "Added a responsive branch toolbar and a commit/push action.", "- go test ./... passed", "`web/src/main.tsx`", "`feature/workspace`"} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not contain %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "review the commit for the exact implementation details") {
		t.Fatalf("body retained generic placeholder description:\n%s", body)
	}
}
