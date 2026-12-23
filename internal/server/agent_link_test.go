package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// testSessionURL is the start of a session link. It is split because the public
// export removes whole claude.ai session links from every file, tests included.
const testSessionURL = "https://claude.ai/code/" + "session_"

func TestClaudeRemoteName(t *testing.T) {
	for _, tc := range []struct {
		session Session
		thread  *Thread
		want    string
	}{
		{Session{ID: "w1", Title: "Fix login"}, nil, "Anvil · Fix login"},
		{Session{ID: "w1", RepositoryURL: "https://forgejo.example.com/marco/anvil.git"}, nil, "Anvil · anvil"},
		{Session{ID: "w1"}, &Thread{Name: "docs pass"}, "Anvil · w1 · docs pass"},
	} {
		if got := claudeRemoteName(&tc.session, tc.thread); got != tc.want {
			t.Errorf("claudeRemoteName = %q, want %q", got, tc.want)
		}
	}
}

func TestLastClaudeSessionURL(t *testing.T) {
	text := "Remote Control: " + testSessionURL + "old\n...\nOpen " + testSessionURL + "01AbC-9?from=cli.\n"
	if got := lastClaudeSessionURL(text); got != testSessionURL+"01AbC-9?from=cli" {
		t.Fatalf("got %q", got)
	}
	if got := lastClaudeSessionURL("no link here, only https://claude.ai/code"); got != "" {
		t.Fatalf("list URL should not count as a session link, got %q", got)
	}
}

func TestAgentLinkFindsClaudeSessionURLInTerminal(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["work"] = &Session{ID: "work", Status: "running", Agent: "claude", Title: "Fix login"}
	var gotArgs []string
	s.codexCommand = func(_ context.Context, args ...string) ([]byte, error) {
		gotArgs = args
		return []byte("╭ Remote Control connected\n│ " + testSessionURL + "42\n"), nil
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/work/agent/link", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	var link agentLink
	if err := json.Unmarshal(w.Body.Bytes(), &link); err != nil {
		t.Fatal(err)
	}
	if link.URL != testSessionURL+"42" || link.ListURL != claudeAppSessionsURL || link.Name != "Anvil · Fix login" {
		t.Fatalf("link = %+v", link)
	}
	if joined := strings.Join(gotArgs, " "); !strings.Contains(joined, "exec anvil-work --") || !strings.Contains(joined, "capture-pane") || !strings.Contains(joined, "'=agent:'") {
		t.Fatalf("args = %q", joined)
	}
}

func TestAgentLinkWithoutURLStillGivesTheSessionList(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["work"] = &Session{ID: "work", Status: "stopped", Agent: "claude"}
	s.codexCommand = func(context.Context, ...string) ([]byte, error) {
		t.Fatal("a stopped sandbox should not be asked")
		return nil, nil
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/work/agent/link", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"listUrl":"https://claude.ai/code"`) || strings.Contains(w.Body.String(), `"url"`) {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
}

func TestAgentLinkForCodexAndOtherAgents(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["cx"] = &Session{ID: "cx", Status: "running", Agent: "codex"}
	s.sessions["oc"] = &Session{ID: "oc", Status: "running", Agent: "opencode"}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/cx/agent/link", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"agent":"codex"`) {
		t.Fatalf("codex: %d: %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/oc/agent/link", nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("opencode: %d: %s", w.Code, w.Body.String())
	}
}
