package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startFakeAgent runs the real start script with a stand-in agent, without a
// terminal, as an agent whose connection dropped does.
func startFakeAgent(t *testing.T, workspace, kind, command string) *exec.Cmd {
	t.Helper()
	script, _, err := writeTerminalFiles(workspace, kind, command)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		comm, _ := os.ReadFile(filepath.Join("/proc", strings.TrimSpace(readString(agentPIDPath(workspace, kind))), "comm"))
		if strings.TrimSpace(string(comm)) == "sleep" {
			return cmd
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent did not start")
		}
	}
}

func readString(path string) string {
	raw, _ := os.ReadFile(path)
	return string(raw)
}

func exited(cmd *exec.Cmd) chan struct{} {
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	return done
}

func stopTestServer(t *testing.T) (*Server, string) {
	if _, err := os.Stat("/proc/self/cwd"); err != nil {
		t.Skip("needs /proc")
	}
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := monitoringTestServer()
	s.sessions["w1"] = &Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "codex", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w1"}, Threads: []Thread{{ID: "fix-ui", Path: workspace}}}
	// Runs what would run in the sandbox.
	s.codexCommand = func(ctx context.Context, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, args[3], args[4:]...).CombinedOutput()
	}
	return s, workspace
}

func postStop(s *Server, id, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/"+id+"/agent/stop", strings.NewReader(body)))
	return w
}

func TestStopAgentEndsOnlyThatAgent(t *testing.T) {
	s, workspace := stopTestServer(t)
	mainDone := exited(startFakeAgent(t, workspace, "agent", "exec sleep 60"))
	otherDone := exited(startFakeAgent(t, workspace, "agent-fix-ui", "exec sleep 60"))
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	s.terminals = map[string]*terminalProcess{terminalKey("w1", false): {command: &exec.Cmd{}, pty: writer, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}
	if w := postStop(s, "w1", ""); w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	select {
	case <-mainDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent still runs")
	}
	if s.terminals[terminalKey("w1", false)] != nil {
		t.Fatal("the terminal is still registered")
	}
	select {
	case <-otherDone:
		t.Fatal("the other agent was stopped too")
	default:
	}
	if s.sessions["w1"].Status != "running" {
		t.Fatal("the workspace should keep running")
	}
	if w := postStop(s, "w1", `{"thread":"fix-ui"}`); w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	select {
	case <-otherDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the session's agent still runs")
	}
}

// A process id from before the sandbox restarted can belong to anything.
func TestStopAgentLeavesAReusedProcessIDAlone(t *testing.T) {
	s, workspace := stopTestServer(t)
	stranger := exec.Command("sleep", "60")
	stranger.Dir = t.TempDir()
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	defer stranger.Process.Kill()
	done := exited(stranger)
	_ = os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755)
	_ = os.WriteFile(agentPIDPath(workspace, "agent"), []byte(strconv.Itoa(stranger.Process.Pid)), 0o644)
	if w := postStop(s, "w1", ""); w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	select {
	case <-done:
		t.Fatal("stopped a process that isn't the agent")
	case <-time.After(200 * time.Millisecond):
	}
}

func TestStopAgentRefusals(t *testing.T) {
	s, _ := stopTestServer(t)
	s.sessions["asleep"] = &Session{ID: "asleep", Status: "stopped", Mode: "terminal"}
	for _, test := range []struct {
		id, body string
		want     int
	}{{"nope", "", 404}, {"w1", `{"thread":"gone"}`, 404}, {"w1", `{`, 400}, {"asleep", "", 409}} {
		if w := postStop(s, test.id, test.body); w.Code != test.want {
			t.Errorf("stop %s %s = %d, want %d", test.id, test.body, w.Code, test.want)
		}
	}
	s.codexCommand = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("no sandbox") }
	if w := postStop(s, "w1", ""); w.Code != http.StatusBadGateway {
		t.Errorf("unreachable sandbox = %d", w.Code)
	}
}
