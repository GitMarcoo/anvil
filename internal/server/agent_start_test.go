package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSBXCounting puts an sbx on PATH that records each call and stays up
// like an attached terminal would.
func fakeSBXCounting(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >> " + calls + "\nsleep 5\n"
	if err := os.WriteFile(filepath.Join(dir, "sbx"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

func waitForCalls(t *testing.T, path string, want int) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		if got := strings.Count(string(data), "\n"); got >= want || time.Now().After(deadline) {
			if got != want {
				t.Fatalf("sbx calls = %d, want %d: %s", got, want, data)
			}
			return string(data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestStartAgentEndpoint(t *testing.T) {
	calls := fakeSBXCounting(t)
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.setSession(&Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w1"}})
	srv.setSession(&Session{ID: "stopped", Status: "stopped", Mode: "terminal", Agent: "claude", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-stopped"}})
	srv.setSession(&Session{ID: "web", Status: "running", Mode: "opencode-web", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-web"}})
	t.Cleanup(func() { srv.closeSessionTerminals("w1") })
	handler := srv.Handler()
	post := func(path string) int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		return rec.Code
	}

	if code := post("/sessions/w1/agent/start"); code != http.StatusAccepted {
		t.Fatalf("start = %d", code)
	}
	waitForCalls(t, calls, 1)
	// Already running: no second process.
	if code := post("/sessions/w1/agent/start"); code != http.StatusAccepted {
		t.Fatalf("second start = %d", code)
	}
	time.Sleep(100 * time.Millisecond)
	waitForCalls(t, calls, 1)
	srv.terminalsMu.Lock()
	_, ok := srv.terminals[terminalKey("w1", false)]
	srv.terminalsMu.Unlock()
	if !ok {
		t.Fatal("no agent terminal recorded")
	}

	if code := post("/sessions/stopped/agent/start"); code != http.StatusConflict {
		t.Fatalf("stopped = %d", code)
	}
	if code := post("/sessions/web/agent/start"); code != http.StatusConflict {
		t.Fatalf("opencode web = %d", code)
	}
	if code := post("/sessions/missing/agent/start"); code != http.StatusNotFound {
		t.Fatalf("missing = %d", code)
	}
}

func TestStartAgentPassesFirstInstruction(t *testing.T) {
	calls := fakeSBXCounting(t)
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.setSession(&Session{ID: "w2", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w2"}})
	t.Cleanup(func() { srv.closeSessionTerminals("w2") })
	if err := srv.startAgent("w2", "", "Fix the login page's 'remember me' box"); err != nil {
		t.Fatal(err)
	}
	waitForCalls(t, calls, 1)
	entries, _ := filepath.Glob(filepath.Join(workspace, ".git", "anvil-terminal", "*"))
	found := false
	for _, entry := range entries {
		data, _ := os.ReadFile(entry)
		if strings.Contains(string(data), "exec claude") && strings.Contains(string(data), `remember me`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no start script with the instruction in %v", entries)
	}
}

func TestCreateSessionWithStartAgentStartsIt(t *testing.T) {
	calls := fakeSBXCounting(t)
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	creator := func(_ context.Context, req CreateSessionRequest, id string, _ *slog.Logger) (*Session, error) {
		return &Session{ID: id, Agent: req.Agent, WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-" + id}}, nil
	}
	srv := NewWithSessions(nil, creator, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := httptest.NewRecorder()
	body := `{"repo":"https://example.com/acme/app.git","mode":"terminal","agent":"codex","startAgent":true,"instruction":"Add a dark mode toggle"}`
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(body)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	var created Session
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.closeSessionTerminals(created.ID) })
	waitForCalls(t, calls, 1)
	data, _ := os.ReadFile(filepath.Join(workspace, ".git", "anvil-terminal", "agent.sh"))
	if !strings.Contains(string(data), "exec codex") || !strings.Contains(string(data), "Add a dark mode toggle") {
		t.Fatalf("agent start script = %s", data)
	}
}
