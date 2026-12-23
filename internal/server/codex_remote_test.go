package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestParseCodexPairCode(t *testing.T) {
	for output, want := range map[string]string{
		`{"manualPairingCode":"ABCD-1234","expiresIn":300}`:             "ABCD-1234",
		"Pairing code: K7Q2-9XPL\nExpires in 5 minutes":                 "K7Q2-9XPL",
		"Enter this code in ChatGPT → Remote\nmanualPairingCode = 1234": "1234",
		"Codex remote control is running":                               "",
	} {
		if got := parseCodexPairCode(output); got != want {
			t.Errorf("parseCodexPairCode(%q) = %q, want %q", output, got, want)
		}
	}
}

func TestPairCodexRemoteRunsPairInSandbox(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["work"] = &Session{ID: "work", Status: "running"}
	var gotArgs []string
	s.codexCommand = func(_ context.Context, args ...string) ([]byte, error) {
		gotArgs = args
		return []byte(`{"manualPairingCode":"ABCD-1234"}`), nil
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/codex/pair", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	var body codexPairResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Code != "ABCD-1234" {
		t.Fatalf("body = %s (%v)", w.Body.String(), err)
	}
	if joined := strings.Join(gotArgs, " "); !strings.HasPrefix(joined, "exec anvil-work -- sh -lc") || !strings.Contains(joined, "codex remote-control pair") {
		t.Fatalf("args = %q", joined)
	}
}

func TestPairCodexRemoteExplainsMissingSignIn(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["work"] = &Session{ID: "work", Status: "running"}
	s.codexCommand = func(context.Context, ...string) ([]byte, error) {
		return []byte("Error: not logged in; run codex login"), errors.New("exit status 1")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/codex/pair", nil))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "codex login --device-auth") {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	s.sessions["work"].Status = "stopped"
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/codex/pair", nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("stopped workspace: %d", w.Code)
	}
}

const codexDeviceAuthOutput = `printf 'Follow these steps to sign in with ChatGPT using device code authorization:\n\n1. Open this link in your browser and sign in to your account\n   \033[94mhttps://auth.openai.com/codex/device\033[0m\n\n2. Enter this one-time code \033[90m(expires in 15 minutes)\033[0m\n   \033[94mK7Q2-9XPLM\033[0m\n'`

func TestCodexLoginShowsDeviceCodeThenReportsSignIn(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["work"] = &Session{ID: "work", Status: "running"}
	s.codexLoginExec = func(ctx context.Context, name string) *exec.Cmd {
		if name != "anvil-work" {
			t.Errorf("sandbox = %q", name)
		}
		return exec.CommandContext(ctx, "sh", "-c", codexDeviceAuthOutput+"; sleep 0.5")
	}
	s.codexCommand = func(context.Context, ...string) ([]byte, error) { return []byte("Logged in using ChatGPT\n"), nil }
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/codex/login", nil))
	var body codexLoginResponse
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	if body.State != "pending" || body.URL != "https://auth.openai.com/codex/device" || body.Code != "K7Q2-9XPLM" {
		t.Fatalf("login = %+v", body)
	}
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/work/codex/login", nil))
	if !strings.Contains(w.Body.String(), `"state":"pending"`) {
		t.Fatalf("while waiting: %s", w.Body.String())
	}
	// codex exits once the code is entered.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		w = httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/work/codex/login", nil))
		if !strings.Contains(w.Body.String(), `"state":"pending"`) || time.Now().After(deadline) {
			break
		}
	}
	if !strings.Contains(w.Body.String(), `"state":"chatgpt"`) {
		t.Fatalf("after sign-in: %s", w.Body.String())
	}
}

func TestCodexLoginExplainsDisabledDeviceCodes(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["work"] = &Session{ID: "work", Status: "running"}
	s.codexLoginExec = func(ctx context.Context, _ string) *exec.Cmd {
		return exec.CommandContext(ctx, "sh", "-c", "echo 'Error: device code login is not enabled for this workspace' >&2; exit 1")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/codex/login", nil))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "Settings → Security") {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
}

func TestParseCodexLoginStatus(t *testing.T) {
	for output, want := range map[string]string{
		"Logged in using ChatGPT":                  "chatgpt",
		"Logged in using an API key - sk-proj-***": "api-key",
		"Not logged in":                            "signed-out",
		"sh: codex: not found":                     "unknown",
	} {
		if got := parseCodexLoginStatus(output); got != want {
			t.Errorf("parseCodexLoginStatus(%q) = %q, want %q", output, got, want)
		}
	}
}

func TestRestartCodexEndsTmuxSessionAndTerminal(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["work"] = &Session{ID: "work", Status: "running"}
	var gotArgs []string
	s.codexCommand = func(_ context.Context, args ...string) ([]byte, error) { gotArgs = args; return nil, nil }
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/codex/restart?thread=fix-ui", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	if joined := strings.Join(gotArgs, " "); !strings.Contains(joined, "exec anvil-work") || !strings.Contains(joined, "kill-session -t '=agent-fix-ui'") {
		t.Fatalf("args = %q", joined)
	}
}
