package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitpkg "anvil/internal/git"
	taskpkg "anvil/internal/task"
	"anvil/internal/validation"
)

func TestParseAgentSummary(t *testing.T) {
	got := parseAgentSummary("\r\n# Fix   the login\r\ncheck\n\n## Why\n\nIt let anyone in.\n")
	if got.Title != "Fix the login" || got.Body != "check\n\n## Why\n\nIt let anyone in." {
		t.Fatalf("got %+v", got)
	}
	if got := parseAgentSummary("## Why\n\nNo title line."); got.Title != "" || got.Body != "## Why\n\nNo title line." {
		t.Fatalf("without a title = %+v", got)
	}
	if got := parseAgentSummary("# " + strings.Repeat("a", 150)); len([]rune(got.Title)) != 100 || !strings.HasSuffix(got.Title, "...") {
		t.Fatalf("long title = %q", got.Title)
	}
}

func TestReadAgentSummaryOnlyReadsASmallRegularFile(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(repo, ".git", "ANVIL_MERGE_REQUEST.md")
	if got := readAgentSummary(repo); got != (agentSummary{}) {
		t.Fatalf("missing file = %+v", got)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("# master key\nabc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, path); err != nil {
		t.Fatal(err)
	}
	if got := readAgentSummary(repo); got != (agentSummary{}) {
		t.Fatalf("followed a link: %+v", got)
	}
	os.Remove(path)
	if err := os.WriteFile(path, []byte("# Big\n"+strings.Repeat("x", agentSummaryLimit)), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readAgentSummary(repo); got != (agentSummary{}) {
		t.Fatal("read an oversized summary")
	}
	if err := os.WriteFile(path, []byte("# Fix the login check\n\n## Why\n\nIt let anyone in.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readAgentSummary(repo); got.Title != "Fix the login check" || got.Body != "## Why\n\nIt let anyone in." {
		t.Fatalf("got %+v", got)
	}
	// A .git that is itself a link is not followed either.
	linked := t.TempDir()
	if err := os.Symlink(filepath.Join(repo, ".git"), filepath.Join(linked, ".git")); err != nil {
		t.Fatal(err)
	}
	if got := readAgentSummary(linked); got != (agentSummary{}) {
		t.Fatalf("followed a linked .git: %+v", got)
	}
}

func TestAgentPullRequestBody(t *testing.T) {
	task := taskpkg.Task{Description: "Audit this repository for security vulnerabilities.", WorkingBranch: "agent/audit"}
	agent := agentSummary{Title: "Fix 2 security problems", Body: "## Fixed\n\n- High: tokens sent to any URL\n\n## Needs a decision\n\n- Validation runs on the host"}
	results := []validation.Result{{Command: validation.Command{Name: "go test ./..."}, Passed: true}}
	body := agentPullRequestBody(task, "abc123", gitpkg.ChangeSummary{ModifiedTracked: []string{"internal/git/git.go"}, DiffStat: " 1 file changed"}, results, agent)
	for _, want := range []string{"## Fixed\n\n- High: tokens sent to any URL", "## Needs a decision", "`internal/git/git.go`", "- `go test ./...` — passed", "<summary>Task given to the agent</summary>\n\nAudit this repository", "`agent/audit`", "`abc123`"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	if !strings.HasPrefix(body, "## Fixed") {
		t.Errorf("the agent's summary should come first:\n%s", body)
	}
}
