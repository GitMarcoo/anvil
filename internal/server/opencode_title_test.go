package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestSessionListReturnsPromptlyAndRefreshesTitleAsynchronously(t *testing.T) {
	workspacePath := "/workspaces/anvil-session-1/repo"
	requestStarted := make(chan struct{})
	releaseResponse := make(chan struct{})
	opencode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/session" {
			http.NotFound(w, r)
			return
		}
		close(requestStarted)
		<-releaseResponse
		_ = json.NewEncoder(w).Encode([]openCodeSessionSummary{{ID: "opencode-1", Title: "Build the dashboard", Directory: workspacePath}})
	}))
	defer opencode.Close()

	srv := New(nil, nil)
	srv.setSession(&Session{ID: "session-1", Status: "running", Mode: "opencode-web", WorkspacePath: workspacePath, Sandbox: &Sandbox{WebURL: opencode.URL}})
	request := httptest.NewRequest(http.MethodGet, "/sessions", nil)
	response := httptest.NewRecorder()
	requestDone := make(chan struct{})
	go func() {
		srv.Handler().ServeHTTP(response, request)
		close(requestDone)
	}()
	select {
	case <-requestDone:
	case <-time.After(200 * time.Millisecond):
		close(releaseResponse)
		t.Fatal("session listing waited for OpenCode title lookup")
	}
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		t.Fatal("OpenCode title lookup was not scheduled")
	}
	close(releaseResponse)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if got := srv.SessionsSnapshot()[0].Title; got == "Build the dashboard" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("session title was not refreshed asynchronously: %+v", srv.SessionsSnapshot()[0])
}

func TestOpenCodeDefaultTitlesAreNotAppliedAsAnvilSessionTitles(t *testing.T) {
	requestStarted := make(chan struct{})
	var started sync.Once
	opencode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The refresh may ask more than once.
		started.Do(func() { close(requestStarted) })
		_ = json.NewEncoder(w).Encode([]openCodeSessionSummary{{ID: "opencode-1", Title: "New session - 2026-10-11", Directory: "/repo"}})
	}))
	defer opencode.Close()
	srv := New(nil, nil)
	srv.setSession(&Session{ID: "session-1", Status: "running", Mode: "opencode-web", WorkspacePath: "/repo", Sandbox: &Sandbox{WebURL: opencode.URL}})
	srv.scheduleOpenCodeTitleRefresh(srv.sessionSnapshot("session-1"))
	select {
	case <-requestStarted:
	case <-time.After(time.Second):
		t.Fatal("OpenCode title lookup did not run")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		srv.mu.RLock()
		pending := srv.titleRefreshPending["session-1"]
		srv.mu.RUnlock()
		if !pending {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if got := srv.SessionsSnapshot()[0].Title; got != "" {
		t.Fatalf("generic OpenCode title = %q, want empty", got)
	}
}
