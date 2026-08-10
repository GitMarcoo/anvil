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
