package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.email=t@example.com", "-c", "user.name=t"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestWorkspaceSessionsWorktreesMergeAndClose(t *testing.T) {
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "init")

	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.setSession(&Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: repo, Sandbox: &Sandbox{Name: "anvil-w1"}})
	handler := srv.Handler()
	call := func(method, path, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var decoded map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &decoded)
		return rec.Code, decoded
	}

	code, created := call(http.MethodPost, "/sessions/w1/threads", `{"name":"Fix preview","instruction":"Fix the preview proxy"}`)
	if code != http.StatusCreated || created["branch"] != "anvil/fix-preview" {
		t.Fatalf("create: %d %v", code, created)
	}
	path := created["path"].(string)
	if !strings.HasPrefix(path, filepath.Join(repo, ".git", "anvil-sessions")) {
		t.Fatalf("worktree outside .git: %s", path)
	}
	if branch := gitIn(t, path, "branch", "--show-current"); branch != "anvil/fix-preview" {
		t.Fatalf("worktree branch = %s", branch)
	}
	if status := gitIn(t, repo, "status", "--porcelain"); status != "" {
		t.Fatalf("Main sees the worktree: %q", status)
	}
	if code, _ := call(http.MethodPost, "/sessions/w1/threads", `{"name":"fix preview"}`); code != http.StatusConflict {
		t.Fatalf("duplicate name = %d", code)
	}
	if code, list := call(http.MethodGet, "/sessions/w1/threads", ""); code != http.StatusOK || len(list["sessions"].([]any)) != 1 || list["sessions"].([]any)[0].(map[string]any)["state"] != "not-started" {
		t.Fatalf("list: %d %v", code, list)
	}

	// Uncommitted work can't be merged; committed work merges into Main.
	if err := os.WriteFile(filepath.Join(path, "fix.txt"), []byte("fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _ := call(http.MethodPost, "/sessions/w1/threads/fix-preview/merge", ""); code != http.StatusConflict {
		t.Fatalf("merge with uncommitted changes = %d", code)
	}
	gitIn(t, path, "add", ".")
	gitIn(t, path, "commit", "-q", "-m", "fix")
	if code, body := call(http.MethodPost, "/sessions/w1/threads/fix-preview/merge", ""); code != http.StatusOK {
		t.Fatalf("merge: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(repo, "fix.txt")); err != nil {
		t.Fatal("merged file missing from Main")
	}

	// A conflicting merge is aborted and leaves Main clean.
	code, other := call(http.MethodPost, "/sessions/w1/threads", `{"name":"other"}`)
	if code != http.StatusCreated {
		t.Fatalf("second session: %d", code)
	}
	otherPath := other["path"].(string)
	_ = os.WriteFile(filepath.Join(otherPath, "README.md"), []byte("theirs\n"), 0o644)
	gitIn(t, otherPath, "commit", "-q", "-am", "theirs")
	_ = os.WriteFile(filepath.Join(repo, "README.md"), []byte("ours\n"), 0o644)
	gitIn(t, repo, "commit", "-q", "-am", "ours")
	if code, _ := call(http.MethodPost, "/sessions/w1/threads/other/merge", ""); code != http.StatusConflict {
		t.Fatalf("conflicting merge = %d", code)
	}
	if status := gitIn(t, repo, "status", "--porcelain"); status != "" {
		t.Fatalf("Main left dirty after aborted merge: %q", status)
	}

	// Closing removes the worktree and keeps the branch.
	if code, _ := call(http.MethodDelete, "/sessions/w1/threads/other", ""); code != http.StatusOK {
		t.Fatalf("close = %d", code)
	}
	if _, err := os.Stat(otherPath); !os.IsNotExist(err) {
		t.Fatal("worktree still exists after closing")
	}
	if branches := gitIn(t, repo, "branch", "--list", "anvil/other"); !strings.Contains(branches, "anvil/other") {
		t.Fatal("branch was deleted")
	}
	if got := len(srv.sessionSnapshot("w1").Threads); got != 1 {
		t.Fatalf("threads after close = %d", got)
	}
}

func TestListSessionsIncludesAgentAndThreadState(t *testing.T) {
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.setSession(&Session{ID: "w1", Status: "running", Mode: "terminal", Threads: []Thread{{ID: "t1", Name: "Docs", Branch: "anvil/docs"}}})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sessions", nil))
	var body struct {
		Sessions []Session `json:"sessions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Sessions) != 1 {
		t.Fatalf("list: %v %s", err, rec.Body.String())
	}
	session := body.Sessions[0]
	if session.AgentState != "not-started" || len(session.Threads) != 1 || session.Threads[0].State != "not-started" {
		t.Fatalf("states = %q %+v", session.AgentState, session.Threads)
	}
}
