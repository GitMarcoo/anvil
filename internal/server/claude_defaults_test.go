package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"anvil/internal/config"
)

type memoryPreferences struct{ saved []*UserPreferences }

func (m *memoryPreferences) LoadUserPreferences(context.Context) ([]*UserPreferences, error) {
	return nil, nil
}
func (m *memoryPreferences) SaveUserPreferences(_ context.Context, prefs *UserPreferences) error {
	m.saved = append(m.saved, prefs)
	return nil
}

func TestClaudeDefaults(t *testing.T) {
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	store := &memoryPreferences{}
	if err := s.SetPreferenceStore(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	get := func() claudePreferences {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/me/claude", nil))
		var prefs claudePreferences
		_ = json.Unmarshal(w.Body.Bytes(), &prefs)
		return prefs
	}
	if prefs := get(); prefs.Model != "claude-opus-5-6" || prefs.Effort != "medium" || len(prefs.Models) == 0 || prefs.Models[0].Value != defaultClaudeModel {
		t.Fatalf("defaults = %+v", prefs)
	}
	for body, want := range map[string]int{`{"model":"rm -rf /"}`: 400, `{"effort":"huge"}`: 400, `{"model":"sonnet","effort":"high"}`: 200} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/me/claude", strings.NewReader(body)))
		if w.Code != want {
			t.Errorf("%s = %d %s", body, w.Code, w.Body.String())
		}
	}
	if prefs := get(); prefs.Model != "sonnet" || prefs.Effort != "high" || len(store.saved) != 1 {
		t.Fatalf("after saving = %+v", prefs)
	}
	// A workspace's own model goes first; OpenCode's provider/model doesn't count.
	if model, effort := s.claudeModelFor(&Session{Model: "claude-fable-5-2"}); model != "claude-fable-5-2" || effort != "high" {
		t.Fatalf("own model = %s %s", model, effort)
	}
	if model, _ := s.claudeModelFor(&Session{Model: "openai/gpt-5.5"}); model != "sonnet" {
		t.Fatalf("an OpenCode model = %s", model)
	}
	// "" leaves both to Claude Code.
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/me/claude", strings.NewReader(`{"model":"","effort":""}`)))
	command := terminalStartCommand(&Session{ID: "w", Agent: "claude", WorkspacePath: "/w"}, "claude", false, s.claudeChoiceFor(&Session{}))
	if strings.Contains(command, "--model") || strings.Contains(command, "--effort") {
		t.Fatalf("command with no choice = %s", command)
	}
}

func TestClaudeStartsWithTheChosenModel(t *testing.T) {
	command := terminalStartCommand(&Session{ID: "w", Agent: "claude", WorkspacePath: "/w"}, "claude", false, claudeChoice{"claude-opus-5-6", "medium"})
	for _, want := range []string{`set -- "$@" --model 'claude-opus-5-6'`, `grep -q -- --effort; then set -- "$@" --effort 'medium'`} {
		if !strings.Contains(command, want) {
			t.Errorf("command lacks %q", want)
		}
	}
	// Also when it continues a conversation: the flags come after --continue.
	if strings.Index(command, "set -- --continue") > strings.Index(command, "--model") {
		t.Error("the model must be added after choosing whether to continue")
	}
}

func TestClaudeTasksGetTheDefaults(t *testing.T) {
	ran := make(chan config.RunConfig, 2)
	s := New(func(_ context.Context, cfg config.RunConfig, _ *slog.Logger) error { ran <- cfg; return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, _, err := s.submitTaskFor(CreateTaskRequest{RepositoryURL: "https://git.example.test/o/r.git", Task: "Fix it", Agent: "claude"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if cfg := <-ran; cfg.Model != "claude-opus-5-6" || cfg.Effort != "medium" {
		t.Fatalf("task = %s %s", cfg.Model, cfg.Effort)
	}
	if _, _, err := s.submitTaskFor(CreateTaskRequest{RepositoryURL: "https://git.example.test/o/r.git", Task: "Fix it", Agent: "claude", Model: "haiku"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if cfg := <-ran; cfg.Model != "haiku" {
		t.Fatalf("a task's own model = %s", cfg.Model)
	}
}
