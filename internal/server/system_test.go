package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"anvil/internal/sandbox"
)

func monitoringTestServer() *Server {
	s := New(nil, nil)
	s.systemHost = func(context.Context) hostStats { return hostStats{OS: "test", CPUs: 4, Errors: []string{}} }
	s.systemStorage = func(context.Context, []sandbox.InventoryEntry) map[string]sandboxStorage { return nil }
	return s
}

func readSystem(t *testing.T, s *Server) systemSnapshot {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/system", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing cache protection")
	}
	var snapshot systemSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestSystemInventoryOwnershipAndCache(t *testing.T) {
	s := monitoringTestServer()
	calls := 0
	s.systemCommand = func(_ context.Context, args ...string) ([]byte, error) {
		calls++
		switch args[0] {
		case "ls":
			return []byte(`{"sandboxes":[{"name":"external","status":"stopped"},{"name":"managed","agent":"opencode","status":"running"},{"name":"task-box"}]}`), nil
		case "version":
			return []byte("v0.40.1"), nil
		default:
			t.Fatal(args)
			return nil, nil
		}
	}
	s.sessions["session"] = &Session{ID: "session", Sandbox: &Sandbox{Name: "managed"}}
	s.tasks["task"] = &Task{ID: "task", Sandbox: &Sandbox{Name: "task-box"}}
	first := readSystem(t, s)
	second := readSystem(t, s)
	if calls != 2 || !first.CollectedAt.Equal(second.CollectedAt) {
		t.Fatal("snapshot was not shared/cached")
	}
	if len(first.Sandboxes) != 3 || first.Sandboxes[0].SessionID != "" || first.Sandboxes[1].SessionID != "session" || first.Sandboxes[2].TaskID != "task" {
		t.Fatalf("ownership: %+v", first.Sandboxes)
	}
	delete(s.sessions, "session")
	if readSystem(t, s).Sandboxes[1].SessionID != "" {
		t.Fatal("stale ownership")
	}
}

func TestSystemRetainsLastInventoryOnFailure(t *testing.T) {
	s := monitoringTestServer()
	s.systemCommand = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("daemon unavailable") }
	old := time.Now().Add(-time.Minute).UTC()
	s.systemCache = &systemSnapshot{CollectedAt: old, InventoryCollectedAt: &old, Sandboxes: []systemSandbox{{}}}
	result := readSystem(t, s)
	if result.SandboxError == "" || result.InventoryCollectedAt == nil || !result.InventoryCollectedAt.Equal(old) || len(result.Sandboxes) != 1 {
		t.Fatalf("%+v", result)
	}
}

func TestSystemUnavailableAndGrafanaValidation(t *testing.T) {
	s := monitoringTestServer()
	s.systemCommand = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("CLI missing") }
	result := readSystem(t, s)
	if result.Host.CPUs != 4 || result.SandboxError == "" || result.Sandboxes == nil {
		t.Fatalf("%+v", result)
	}
	for _, raw := range []string{"javascript:alert(1)", "//example.com", "https://secret@example.com", "bad"} {
		if safeGrafanaURL(raw) != "" {
			t.Fatalf("accepted %q", raw)
		}
	}
	if safeGrafanaURL("https://grafana.example.com/d/host") == "" {
		t.Fatal("rejected Grafana URL")
	}
}

func TestSystemDiagnosticsExplicitBoundedAndRateLimited(t *testing.T) {
	s := monitoringTestServer()
	calls := 0
	s.systemCommand = func(ctx context.Context, args ...string) ([]byte, error) {
		calls++
		if strings.Join(args, " ") != "diagnose --output json" {
			t.Fatalf("unsafe diagnostic args: %v", args)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing timeout")
		}
		return []byte(`{"checks":[{"status":"ok","secret":"private"}]}`), nil
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/system/diagnose", nil))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/system/diagnose", nil))
	if w.Code != http.StatusTooManyRequests || calls != 1 {
		t.Fatal("not rate limited")
	}
	s.lastDiagnose = time.Time{}
	s.systemCommand = func(context.Context, ...string) ([]byte, error) { return []byte("bad JSON"), nil }
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/system/diagnose", nil))
	if w.Code != http.StatusBadGateway {
		t.Fatal(w.Code)
	}
}
