package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"anvil/internal/config"
)

func TestCreateAndGetTask(t *testing.T) {
	runCh := make(chan config.RunConfig, 1)
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
		runCh <- cfg
		return nil
	}, slog.Default(), "")

	body := `{"repo":"https://forgejo.example.com/owner/repo.git","task":"do work","timeout":"1m","validationCommands":["go test ./..."]}`
	req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var created Task
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || (created.Status != "queued" && created.Status != "running" && created.Status != "completed") {
		t.Fatalf("created = %+v", created)
	}

	select {
	case cfg := <-runCh:
		if cfg.RepositoryURL != "https://forgejo.example.com/owner/repo.git" || cfg.Task != "do work" || cfg.Timeout != time.Minute {
			t.Fatalf("cfg = %+v", cfg)
		}
	case <-time.After(time.Second):
		t.Fatal("executor was not called")
	}

	req = httptest.NewRequest(http.MethodGet, "/tasks/"+created.ID, nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/tasks", nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), created.ID) {
		t.Fatalf("list status = %d body = %s", w.Code, w.Body.String())
	}
}

func TestConfigAndOpenAPI(t *testing.T) {
	t.Setenv("ANVIL_MODEL", "opencode/gpt-5.6-luna")
	t.Setenv("ANVIL_SMALL_MODEL", "opencode/deepseek-v4-flash-free")
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default(), "")
	for _, path := range []string{"/config", "/repositories", "/openapi.json"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s status = %d body = %s", path, w.Code, w.Body.String())
		}
		if path == "/config" && !strings.Contains(w.Body.String(), `"defaultSmallModel":"opencode/deepseek-v4-flash-free"`) {
			t.Fatalf("config missing small model: %s", w.Body.String())
		}
	}
}

func TestListRepositories(t *testing.T) {
	forgejo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/user/repos" || r.URL.Query().Get("limit") != "100" {
			t.Fatalf("unexpected Forgejo request: %s %s", r.Method, r.URL.String())
		}
		if r.Header.Get("Authorization") != "token secret" {
			t.Fatalf("Authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`[
			{"full_name":"zeta/repo","ssh_url":"ssh://git@example.com/zeta/repo.git","html_url":"https://example.com/zeta/repo"},
			{"full_name":"alpha/repo","clone_url":"https://example.com/alpha/repo.git","html_url":"https://example.com/alpha/repo"}
		]`))
	}))
	defer forgejo.Close()
	t.Setenv("ANVIL_FORGEJO_URL", forgejo.URL)
	t.Setenv("ANVIL_FORGEJO_TOKEN", "secret")

	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default(), "")
	req := httptest.NewRequest(http.MethodGet, "/repositories", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if got := w.Body.String(); !strings.Contains(got, `"fullName":"alpha/repo"`) || !strings.Contains(got, `"cloneUrl":"https://example.com/alpha/repo.git"`) || !strings.Contains(got, `"fullName":"zeta/repo"`) {
		t.Fatalf("repositories = %s", got)
	}
	if strings.Index(w.Body.String(), "alpha/repo") > strings.Index(w.Body.String(), "zeta/repo") {
		t.Fatalf("repositories are not sorted: %s", w.Body.String())
	}
}

func TestAuthRequired(t *testing.T) {
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default(), "secret")
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Authorization", "Bearer secret")
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
}

func TestCreateTaskInvalidTimeout(t *testing.T) {
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default(), "")
	body := []byte(`{"repo":"https://forgejo.example.com/owner/repo.git","task":"do work","timeout":"wat"}`)
	req := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
}

func TestCreateGetAndDeleteSession(t *testing.T) {
	createCh := make(chan string, 1)
	removeCh := make(chan string, 1)
	srv := NewWithSessions(
		func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil },
		func(ctx context.Context, req CreateSessionRequest, id string, logger *slog.Logger) (*Session, error) {
			createCh <- id
			return &Session{ID: id, Status: "running", Mode: "opencode-tui", RepositoryURL: req.RepositoryURL, WorkspacePath: "/workspace/repo", Sandbox: sandboxInfo(id, req.PublishPorts)}, nil
		},
		func(ctx context.Context, session *Session, logger *slog.Logger) error {
			removeCh <- session.ID
			return nil
		},
		slog.Default(),
		"",
	)

	body := `{"repo":"https://forgejo.example.com/owner/repo.git","mode":"opencode-tui","publishPorts":["4096"]}`
	req := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var created Session
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Sandbox == nil || created.Sandbox.Name == "" {
		t.Fatalf("created = %+v", created)
	}

	select {
	case <-createCh:
	case <-time.After(time.Second):
		t.Fatal("session creator was not called")
	}

	req = httptest.NewRequest(http.MethodGet, "/sessions/"+created.ID, nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/sessions", nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), created.ID) {
		t.Fatalf("list status = %d body = %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodDelete, "/sessions/"+created.ID, nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	select {
	case got := <-removeCh:
		if got != created.ID {
			t.Fatalf("removed id = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("session remover was not called")
	}
}

func TestPublishSession(t *testing.T) {
	createCh := make(chan string, 1)
	publishCh := make(chan PublishSessionRequest, 1)
	srv := NewWithSessionPublisher(
		func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil },
		func(ctx context.Context, req CreateSessionRequest, id string, logger *slog.Logger) (*Session, error) {
			createCh <- id
			return &Session{ID: id, Status: "running", Mode: "opencode-web", RepositoryURL: req.RepositoryURL, WorkspacePath: "/workspace/repo", Sandbox: sandboxInfo(id, req.PublishPorts)}, nil
		},
		nil,
		func(ctx context.Context, session *Session, req PublishSessionRequest, logger *slog.Logger) (PublishSessionResponse, error) {
			publishCh <- req
			return PublishSessionResponse{SessionID: session.ID, Status: "published", Branch: "agent/session-" + session.ID, Commit: "abc123", PullRequestURL: "https://forgejo.example.com/pulls/1", ChangedFiles: 1}, nil
		},
		slog.Default(),
		"",
	)

	body := `{"repo":"https://forgejo.example.com/owner/repo.git","mode":"opencode-web"}`
	req := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var created Session
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	select {
	case <-createCh:
	case <-time.After(time.Second):
		t.Fatal("session creator was not called")
	}

	req = httptest.NewRequest(http.MethodPost, "/sessions/"+created.ID+"/publish", strings.NewReader(`{"createPR":true,"validationCommands":["go test ./..."]}`))
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	select {
	case got := <-publishCh:
		if !got.CreatePR || len(got.ValidationCommands) != 1 || got.ValidationCommands[0] != "go test ./..." {
			t.Fatalf("publish request = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("session publisher was not called")
	}
	if !strings.Contains(w.Body.String(), "https://forgejo.example.com/pulls/1") {
		t.Fatalf("response body = %s", w.Body.String())
	}
}
