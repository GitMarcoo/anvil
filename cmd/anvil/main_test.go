package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
	"anvil/internal/server"
	taskpkg "anvil/internal/task"
	"net/http"
	"net/http/httptest"
	"sync"
)

func TestNoPushWhenValidationFails(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := initRepo(t)
	writeTestFile(t, repo, "change.txt", "change\n")
	fakeSandboxCLI(t)
	cleanup := true
	_, err := handleRepositoryChanges(context.Background(), config.RunConfig{
		CreatePR:           true,
		ValidationCommands: []string{"go test ./missing"},
		Timeout:            time.Minute,
		AuthorName:         "Anvil Bot",
		AuthorEmail:        "anvil@example.invalid",
	}, gitpkg.NewClient(), repo, taskpkg.Task{ID: "test", Description: "task", WorkingBranch: "agent/test", BaseBranch: "main"}, gitpkg.ChangeSummary{AddedUntracked: []string{"change.txt"}}, agentSummary{}, "anvil-test", &cleanup, "")
	if err == nil || err.Error() != "required validation failed" {
		t.Fatalf("expected validation error, got %v", err)
	}
	count := gitOutput(t, repo, "rev-list", "--count", "HEAD")
	if strings.TrimSpace(count) != "1" {
		t.Fatalf("commit count = %s, want 1", count)
	}
}

func TestSessionTemplateDefaultsToAgent(t *testing.T) {
	tests := []struct {
		agent string
		want  string
	}{
		{agent: "opencode", want: "docker/sandbox-templates:opencode"},
		{agent: "claude", want: "docker/sandbox-templates:claude-code"},
		{agent: "gemini", want: "docker/sandbox-templates:gemini"},
	}
	for _, test := range tests {
		if got := sessionTemplate("", test.agent); got != test.want {
			t.Errorf("sessionTemplate(%q) = %q, want %q", test.agent, got, test.want)
		}
	}
	if got := sessionTemplate("custom/template:v1", "claude"); got != "custom/template:v1" {
		t.Fatalf("custom template = %q", got)
	}
}

// Publishing can't send the server's token to an address of the request's own.
func TestPublishSessionKeepsTheServersTokenAtItsHost(t *testing.T) {
	var asked bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer elsewhere.Close()
	t.Setenv("ANVIL_FORGEJO_URL", "https://git.example.test")
	t.Setenv("ANVIL_FORGEJO_TOKEN", "server-token")
	session := &server.Session{ID: "session-1", RepositoryURL: "https://git.example.test/o/r.git", WorkspacePath: t.TempDir()}
	_, err := publishSession(context.Background(), session, server.PublishSessionRequest{CreatePR: true, ForgejoURL: elsewhere.URL}, slog.Default())
	if err == nil || !strings.Contains(err.Error(), "token is required") || asked {
		t.Fatalf("err = %v, asked = %v", err, asked)
	}
}

func TestSessionPublishDescriptionIncludesAgentReport(t *testing.T) {
	repositoryPath := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repositoryPath, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repositoryPath, ".git", "ANVIL_MERGE_REQUEST.md"), []byte("## Why\n\nShow the user the actual workspace changes.\n\n## What Was Implemented\n\nAdded a branch toolbar.\n\n## Validation\n\ngo test ./... passed."), 0o644); err != nil {
		t.Fatal(err)
	}
	description := sessionPublishDescription(&server.Session{ID: "session-1", Title: "Workspace controls", WorkspacePath: repositoryPath})
	for _, want := range []string{"Workspace controls", "## Why", "Show the user the actual workspace changes.", "## What Was Implemented", "Added a branch toolbar."} {
		if !strings.Contains(description, want) {
			t.Errorf("description does not contain %q:\n%s", want, description)
		}
	}
}

func TestSessionPublishedPortsRetainsPreviewPorts(t *testing.T) {
	session := &server.Session{Sandbox: &server.Sandbox{PublishedPorts: []string{"3000", "5173"}}}
	got := sessionPublishedPorts(session)
	// The editor port is published up front so opening VS Code needs no extra sbx call.
	want := []string{"3000", "5173", "4096", "13337"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("published ports = %#v, want %#v", got, want)
	}
}

func TestIsMissingSandboxRuntimeUsesCLIOutput(t *testing.T) {
	if !isMissingSandboxRuntime(errors.New(`list docker sandbox ports: exit status 1: runtime not found`)) {
		t.Fatal("expected missing runtime output to be recognized")
	}
	if !isMissingSandboxRuntime(errors.New(`publish ports: no container endpoint with IP address found`)) {
		t.Fatal("expected missing sandbox endpoint output to be recognized")
	}
	if isMissingSandboxRuntime(errors.New(`list docker sandbox ports: exit status 1: refresh token failed deadline exceeded`)) {
		t.Fatal("OAuth timeout must not be treated as a missing sandbox")
	}
}

func TestMarkOpenCodeWebSessionsStoppedOnStartup(t *testing.T) {
	workspacePath := t.TempDir()
	sessions := []*server.Session{
		{ID: "running", Status: "running", Mode: "opencode-web", WorkspacePath: workspacePath},
		{ID: "restoring", Status: "restoring", Mode: "opencode-web", WorkspacePath: workspacePath},
		{ID: "creating", Status: "creating", Mode: "terminal"},
	}
	srv := server.NewWithSessions(nil, nil, nil, nil)
	if err := srv.LoadSessions(context.Background(), startupSessionStore{sessions: sessions}); err != nil {
		t.Fatal(err)
	}
	markOpenCodeWebSessionsStoppedOnStartup(srv)
	got := map[string]*server.Session{}
	for _, session := range srv.SessionsSnapshot() {
		got[session.ID] = session
	}
	if got["running"].Status != "stopped" || got["running"].Error != "stopped after Anvil restart; click Restart to resume" {
		t.Fatalf("running session recovery = %+v", got["running"])
	}
	if got["restoring"].Status != "stopped" || !strings.Contains(got["restoring"].Error, "restore interrupted") {
		t.Fatalf("restoring session recovery = %+v", got["restoring"])
	}
	if got["creating"].Status != "failed" || !strings.Contains(got["creating"].Error, "creation interrupted") {
		t.Fatalf("creating session recovery = %+v", got["creating"])
	}
}

type startupSessionStore struct {
	sessions []*server.Session
}

func (s startupSessionStore) LoadSessions(context.Context) ([]*server.Session, error) {
	return s.sessions, nil
}

func (startupSessionStore) SaveSession(context.Context, *server.Session) error { return nil }

func TestPreservesWorkspaceWhenPushFails(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := initRepo(t)
	runGitMain(t, repo, "checkout", "-b", "agent/test")
	writeTestFile(t, repo, "change.txt", "change\n")
	cleanup := true
	_, err := handleRepositoryChanges(context.Background(), config.RunConfig{
		CreatePR:    true,
		Timeout:     time.Minute,
		AuthorName:  "Anvil Bot",
		AuthorEmail: "anvil@example.invalid",
	}, gitpkg.NewClient(), repo, taskpkg.Task{ID: "test", RepositoryURL: "ssh://git@git.example.com:30222/owner/example.git", Description: "task", WorkingBranch: "agent/test", BaseBranch: "main"}, gitpkg.ChangeSummary{AddedUntracked: []string{"change.txt"}}, agentSummary{Title: "Fix the login check", Body: "## Why\n\nIt let anyone in."}, "", &cleanup, "")
	if err == nil || !strings.Contains(err.Error(), "push branch") {
		t.Fatalf("expected push error, got %v", err)
	}
	if cleanup {
		t.Fatal("workspace cleanup should be disabled after push failure")
	}
	if subject := strings.TrimSpace(gitOutput(t, repo, "log", "-1", "--format=%s")); subject != "Fix the login check" {
		t.Fatalf("commit subject = %q, want the agent's title", subject)
	}
}

func TestNoMeaningfulChanges(t *testing.T) {
	if !noMeaningfulChanges(gitpkg.ChangeSummary{}) {
		t.Fatal("empty summary should have no meaningful changes")
	}
	if noMeaningfulChanges(gitpkg.ChangeSummary{AddedUntracked: []string{"change.txt"}}) {
		t.Fatal("untracked file should be meaningful")
	}
	if noMeaningfulChanges(gitpkg.ChangeSummary{DiffStat: " README.md | 1 +"}) {
		t.Fatal("diff stat should be meaningful")
	}
}

func initRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runGitMain(t, repo, "init", "-b", "main")
	writeTestFile(t, repo, "README.md", "hello\n")
	runGitMain(t, repo, "add", ".")
	runGitMain(t, repo, "commit", "--author", "Test <test@example.com>", "-m", "initial")
	return repo
}

func runGitMain(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func writeTestFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSessionWorkspaceRootFallsBackToConfiguredRoot(t *testing.T) {
	t.Setenv("ANVIL_WORKSPACE_ROOT", "/var/lib/anvil/workspaces")
	if got := sessionWorkspaceRoot(""); got != "/var/lib/anvil/workspaces" {
		t.Fatalf("root = %q, want configured root", got)
	}
	if got := sessionWorkspaceRoot("/custom"); got != "/custom" {
		t.Fatalf("root = %q, want requested root", got)
	}
}

func TestAdoptableSessionsToleratesSlowStart(t *testing.T) {
	calls := 0
	var mu sync.Mutex
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusServiceUnavailable) // still starting
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer slow.Close()
	sessions := []*server.Session{
		{ID: "slow", Status: "running", Mode: "opencode-web", Sandbox: &server.Sandbox{WebURL: slow.URL}},
		{ID: "dead", Status: "running", Mode: "opencode-web", Sandbox: &server.Sandbox{WebURL: "http://127.0.0.1:1"}},
		{ID: "terminal", Status: "running", Mode: "terminal", Sandbox: &server.Sandbox{WebURL: slow.URL}},
	}
	healthy := adoptableSessions(sessions)
	if !healthy["slow"] || healthy["dead"] || healthy["terminal"] {
		t.Fatalf("healthy = %v", healthy)
	}
}

func TestStartupKeepsTerminalSessionsWhoseSandboxStillRuns(t *testing.T) {
	workspacePath := t.TempDir()
	sessions := []*server.Session{
		{ID: "claude-alive", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspacePath, Sandbox: &server.Sandbox{Name: "anvil-claude-alive"}},
		{ID: "claude-gone", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspacePath, Sandbox: &server.Sandbox{Name: "anvil-claude-gone"}},
	}
	originalList, originalKeep := runningSandboxNames, keepSandboxAlive
	t.Cleanup(func() { runningSandboxNames, keepSandboxAlive = originalList, originalKeep })
	runningSandboxNames = func() map[string]bool { return map[string]bool{"anvil-claude-alive": true} }
	var kept []string
	keepSandboxAlive = func(id string) error { kept = append(kept, id); return nil }
	srv := server.NewWithSessions(nil, nil, nil, nil)
	if err := srv.LoadSessions(context.Background(), startupSessionStore{sessions: sessions}); err != nil {
		t.Fatal(err)
	}
	markOpenCodeWebSessionsStoppedOnStartup(srv)
	got := map[string]*server.Session{}
	for _, session := range srv.SessionsSnapshot() {
		got[session.ID] = session
	}
	if got["claude-alive"].Status != "running" || len(kept) != 1 || kept[0] != "claude-alive" {
		t.Fatalf("live terminal session = %+v, keep-alives = %v", got["claude-alive"], kept)
	}
	if got["claude-gone"].Status != "stopped" {
		t.Fatalf("terminal session without a sandbox = %+v", got["claude-gone"])
	}
}

func TestAutoStartRestartsOnlyAutoStartSessionsTwoAtATime(t *testing.T) {
	workspacePath := t.TempDir()
	sessions := []*server.Session{
		{ID: "main-1", Status: "running", Mode: "terminal", AutoStart: true, WorkspacePath: workspacePath},
		{ID: "main-2", Status: "running", Mode: "opencode-web", AutoStart: true, WorkspacePath: workspacePath},
		{ID: "main-3", Status: "restoring", Mode: "terminal", AutoStart: true, WorkspacePath: workspacePath},
		{ID: "plain", Status: "running", Mode: "terminal", WorkspacePath: workspacePath},
		{ID: "user-stopped", Status: "stopped", Mode: "terminal", AutoStart: true, WorkspacePath: workspacePath},
	}
	srv := server.NewWithSessions(nil, nil, nil, nil)
	if err := srv.LoadSessions(context.Background(), startupSessionStore{sessions: sessions}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	running, peak := 0, 0
	restarted := map[string]bool{}
	srv.SetSessionRestarter(func(ctx context.Context, session *server.Session, logger *slog.Logger) {
		mu.Lock()
		running++
		peak = max(peak, running)
		restarted[session.ID] = true
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		srv.UpdateSession(session.ID, func(current *server.Session) { current.Status = "running" })
	})

	ids := markOpenCodeWebSessionsStoppedOnStartup(srv)
	slices.Sort(ids)
	if strings.Join(ids, ",") != "main-1,main-2,main-3" {
		t.Fatalf("auto-start ids = %v", ids)
	}
	autoStartSessions(context.Background(), srv, ids, slog.Default())
	if len(restarted) != 3 || restarted["plain"] || restarted["user-stopped"] {
		t.Fatalf("restarted = %v", restarted)
	}
	if peak > autoStartConcurrency {
		t.Fatalf("peak concurrent starts = %d", peak)
	}
	for _, session := range srv.SessionsSnapshot() {
		want := map[string]string{"main-1": "running", "main-2": "running", "main-3": "running", "plain": "stopped", "user-stopped": "stopped"}[session.ID]
		if session.Status != want {
			t.Errorf("%s status = %s, want %s", session.ID, session.Status, want)
		}
	}
}

// fakeSandboxCLI puts an sbx on PATH that runs `sbx exec NAME -- command`
// here, as the sandbox would.
func fakeSandboxCLI(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = exec ] && [ \"$3\" = -- ] || exit 99\nshift 3\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "sbx"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestValidationNeverRunsOnTheHost(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := initRepo(t)
	writeTestFile(t, repo, "change.txt", "change\n")
	marker := filepath.Join(t.TempDir(), "ran-on-host")
	cleanup := true
	_, err := handleRepositoryChanges(context.Background(), config.RunConfig{
		CreatePR:           true,
		ValidationCommands: []string{"touch " + marker},
		Timeout:            time.Minute,
		AuthorName:         "Anvil Bot",
		AuthorEmail:        "anvil@example.invalid",
	}, gitpkg.NewClient(), repo, taskpkg.Task{ID: "test", Description: "task", WorkingBranch: "agent/test", BaseBranch: "main"}, gitpkg.ChangeSummary{AddedUntracked: []string{"change.txt"}}, agentSummary{}, "", &cleanup, "")
	if err == nil || !strings.Contains(err.Error(), "need a sandbox") {
		t.Fatalf("validation without a sandbox = %v", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("a validation command ran on the host")
	}
}
