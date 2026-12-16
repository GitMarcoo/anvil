package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"anvil/internal/integrations"
)

// fakeOpenCode answers the OpenCode API calls agent chat makes.
type fakeOpenCode struct {
	mu      sync.Mutex
	prompts []map[string]any
	aborted []string
	dirs    []string
}

func (f *fakeOpenCode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.dirs = append(f.dirs, r.URL.Query().Get("directory"))
	f.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/session":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "conv_1", "directory": "/workspace/repo"})
	case r.Method == http.MethodPost && r.URL.Path == "/session/conv_1/prompt_async":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.prompts = append(f.prompts, body)
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Path == "/session/conv_1/abort":
		f.mu.Lock()
		f.aborted = append(f.aborted, "conv_1")
		f.mu.Unlock()
		_, _ = w.Write([]byte("true"))
	case r.URL.Path == "/session/conv_1/message":
		_, _ = w.Write([]byte(`[
			{"info":{"role":"user","time":{"created":1}},"parts":[{"type":"text","text":"Fix ENG-142"}]},
			{"info":{"role":"assistant","time":{"created":2,"completed":3}},"parts":[{"type":"tool","tool":"bash"},{"type":"text","text":"Fixed the redirect."}]}
		]`))
	case r.URL.Path == "/event":
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, event := range []string{
			`{"type":"server.connected","properties":{}}`,
			`{"type":"session.status","properties":{"sessionID":"other","status":{"type":"busy"}}}`,
			`{"type":"session.status","properties":{"sessionID":"conv_1","status":{"type":"busy"}}}`,
			`{"type":"message.part.updated","properties":{"part":{"sessionID":"conv_1","type":"text"}}}`,
			`{"type":"session.error","properties":{"sessionID":"conv_1","error":{"name":"ProviderAuthError","data":{"message":"Invalid API key"}}}}`,
			`{"type":"session.idle","properties":{"sessionID":"conv_1"}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", event)
			flusher.Flush()
		}
		<-r.Context().Done()
	default:
		http.NotFound(w, r)
	}
}

func TestAgentChatTalksToOpenCode(t *testing.T) {
	opencode := &fakeOpenCode{}
	ts := httptest.NewServer(opencode)
	defer ts.Close()
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.sessions["ses_1"] = &Session{ID: "ses_1", Status: "running", Mode: "opencode-web", Model: "anthropic/claude-opus-5-5", WorkspacePath: "/workspace/repo", Sandbox: &Sandbox{WebURL: ts.URL}}
	host := srv.IntegrationHost()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ref, err := host.NewConversation(ctx, "ses_1", "ENG-142: Fix login redirect")
	if err != nil || ref.ConversationID != "conv_1" {
		t.Fatalf("conversation = %+v, %v", ref, err)
	}
	events, err := host.Events(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.SendMessage(ctx, ref, "Fix ENG-142"); err != nil {
		t.Fatal(err)
	}
	var got []string
	for len(got) < 3 {
		select {
		case event := <-events:
			got = append(got, strings.TrimSpace(event.Type+" "+event.Text))
		case <-ctx.Done():
			t.Fatalf("events so far: %q", got)
		}
	}
	want := []string{integrations.EventBusy, integrations.EventError + " Invalid API key", integrations.EventIdle}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("events = %q, want %q", got, want)
	}
	reply, err := host.LastReply(ctx, ref)
	if err != nil || reply != "Fixed the redirect." {
		t.Fatalf("reply = %q, %v", reply, err)
	}
	if err := host.StopAgent(ctx, ref); err != nil {
		t.Fatal(err)
	}

	opencode.mu.Lock()
	defer opencode.mu.Unlock()
	if len(opencode.prompts) != 1 || fmt.Sprint(opencode.prompts[0]["model"]) != "map[modelID:claude-opus-5-5 providerID:anthropic]" {
		t.Fatalf("prompts = %v", opencode.prompts)
	}
	if len(opencode.aborted) != 1 {
		t.Fatalf("aborted = %v", opencode.aborted)
	}
	for _, dir := range opencode.dirs {
		if dir != "/workspace/repo" {
			t.Fatalf("a request was not scoped to the workspace: %q", opencode.dirs)
		}
	}
}

func TestAgentChatNeedsARunningChatSession(t *testing.T) {
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.sessions["sleeping"] = &Session{ID: "sleeping", Status: "stopped", Mode: "opencode-web", Sandbox: &Sandbox{}}
	srv.sessions["terminal"] = &Session{ID: "terminal", Status: "running", Mode: "terminal", Sandbox: &Sandbox{WebURL: "http://localhost:1"}}
	host := srv.IntegrationHost()
	for _, id := range []string{"sleeping", "terminal", "missing"} {
		if _, err := host.NewConversation(context.Background(), id, ""); err == nil {
			t.Errorf("%s: expected an error", id)
		}
	}
}

func TestTurnFinished(t *testing.T) {
	message := func(role, finish string, completed int64) openCodeMessage {
		var m openCodeMessage
		m.Info.Role, m.Info.Finish, m.Info.Time.Completed = role, finish, completed
		return m
	}
	cases := []struct {
		name     string
		messages []openCodeMessage
		want     bool
	}{
		{"no messages", nil, false},
		{"answered", []openCodeMessage{message("user", "", 0), message("assistant", "stop", 2)}, true},
		{"a new question after the last answer", []openCodeMessage{message("assistant", "stop", 2), message("user", "", 0)}, false},
		{"still writing", []openCodeMessage{message("user", "", 0), message("assistant", "", 0)}, false},
		{"between tool calls", []openCodeMessage{message("user", "", 0), message("assistant", "tool-calls", 2)}, false},
	}
	for _, c := range cases {
		if got := turnFinished(c.messages); got != c.want {
			t.Errorf("%s: turnFinished = %v, want %v", c.name, got, c.want)
		}
	}
}
