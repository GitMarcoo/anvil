package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIdleSandboxesSleepAndKeepAwakeHolds(t *testing.T) {
	t.Setenv("ANVIL_IDLE_TIMEOUT", "30m")
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var mu sync.Mutex
	stopped := map[string]bool{}
	srv.SetSessionStopper(func(ctx context.Context, session *Session, logger *slog.Logger) error {
		mu.Lock()
		stopped[session.ID] = true
		mu.Unlock()
		return nil
	})
	for _, id := range []string{"idle", "busy", "awake"} {
		srv.setSession(&Session{ID: id, Status: "running", Mode: "terminal", Sandbox: &Sandbox{Name: "anvil-" + id}})
	}
	// Pretend Anvil started an hour ago.
	srv.activity().started = time.Now().Add(-time.Hour)
	srv.touchSession("busy")
	srv.updateSession("awake", func(s *Session) { s.KeepAwakeUntil = time.Now().Add(2 * time.Hour) })

	srv.sleepIdleSessions(context.Background(), time.Now())

	if !stopped["idle"] || stopped["busy"] || stopped["awake"] {
		t.Fatalf("stopped = %v, want only idle", stopped)
	}
	idle := srv.sessionSnapshot("idle")
	if idle.Status != "stopped" || idle.SleepReason != SleepReasonIdle {
		t.Fatalf("idle session = %s/%q", idle.Status, idle.SleepReason)
	}
	busy := srv.sessionSnapshot("busy")
	srv.decorateSleep(busy)
	if busy.SleepsAt.Before(time.Now().Add(29*time.Minute)) || busy.SleepsAt.After(time.Now().Add(31*time.Minute)) {
		t.Fatalf("busy sleepsAt = %v, want about 30 minutes from now", busy.SleepsAt)
	}

	// Restarting wakes it and clears the sleep reason.
	srv.SetSessionRestarter(func(ctx context.Context, session *Session, logger *slog.Logger) {})
	srv.updateSession("idle", func(s *Session) { s.WorkspacePath = t.TempDir() })
	if _, _, err := srv.beginSessionRestart("idle"); err != nil {
		t.Fatal(err)
	}
	if woke := srv.sessionSnapshot("idle"); woke.SleepReason != "" || woke.Status != "restoring" {
		t.Fatalf("after wake = %s/%q", woke.Status, woke.SleepReason)
	}
}

func TestSleepDisabledAndActivityRoutes(t *testing.T) {
	t.Setenv("ANVIL_IDLE_TIMEOUT", "off")
	if idleTimeout() != 0 {
		t.Fatal("off should disable sleep")
	}
	for path, want := range map[string]string{"/sessions/abc/preview": "abc", "/terminal/abc": "abc", "/preview/abc/5173/x": "abc", "/sessions": "", "/tasks/abc": ""} {
		if got := sessionActivityPath(path); got != want {
			t.Fatalf("sessionActivityPath(%q) = %q, want %q", path, got, want)
		}
	}
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.setSession(&Session{ID: "s1", Status: "running", Mode: "terminal", Sandbox: &Sandbox{Name: "anvil-s1"}})
	handler := srv.Handler()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions/s1/keep-awake", strings.NewReader(`{"hours":2}`)))
	if rec.Code != http.StatusOK || !srv.sessionSnapshot("s1").KeepAwakeUntil.After(time.Now().Add(time.Hour)) {
		t.Fatalf("keep-awake: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions/s1/keep-awake", strings.NewReader(`{"hours":24}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("24 hours accepted: %d", rec.Code)
	}
}

// A message that comes while a workspace is about to sleep keeps it awake; one
// that comes while it stops waits, and then wakes it.
func TestWakingAWorkspaceThatIsGoingToSleep(t *testing.T) {
	t.Setenv("ANVIL_IDLE_TIMEOUT", "30m")
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	stopping, release := make(chan struct{}), make(chan struct{})
	srv.SetSessionStopper(func(context.Context, *Session, *slog.Logger) error {
		close(stopping)
		<-release
		return nil
	})
	srv.setSession(&Session{ID: "w1", Status: "running", Mode: "terminal", Sandbox: &Sandbox{Name: "anvil-w1"}})
	srv.activity().started = time.Now().Add(-time.Hour)
	stale := srv.sessionSnapshot("w1")

	srv.touchSession("w1") // between the check and the stop
	srv.putToSleep(t.Context(), stale, true)
	if srv.sessionSnapshot("w1").Status != "running" {
		t.Fatal("slept although it was just used")
	}

	go srv.putToSleep(context.Background(), stale, false)
	<-stopping
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := srv.wakeSession(ctx, "w1"); err == nil {
		t.Fatal("took a workspace that is stopping for a running one")
	}
	close(release)
}
