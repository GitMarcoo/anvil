package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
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

// tmux takes "agent" for a session called "agent-fix-ui" when it is the only
// one that starts that way.
func TestStopAgentDoesNotReachAnotherAgentsTmuxSession(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	s, _ := stopTestServer(t)
	dir, err := os.MkdirTemp("/tmp", "atmux") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("TMUX_TMPDIR", dir)
	tmux := func(args ...string) error {
		return exec.Command("tmux", append([]string{"-L", "anvil"}, args...)...).Run()
	}
	if err := tmux("-f", "/dev/null", "new-session", "-d", "-s", "agent-fix-ui", "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer tmux("kill-server")
	if w := postStop(s, "w1", ""); w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	if tmux("has-session", "-t", "=agent-fix-ui") != nil {
		t.Fatal("stopping Main ended the session's agent")
	}
	if w := postStop(s, "w1", `{"thread":"fix-ui"}`); w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	if tmux("has-session", "-t", "=agent-fix-ui") == nil {
		t.Fatal("the session's agent still runs")
	}
}

// The agent can be started again before the stop script is done.
func TestStopAgentKeepsATerminalStartedMeanwhile(t *testing.T) {
	s, _ := stopTestServer(t)
	terminal := func() *terminalProcess {
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { reader.Close(); writer.Close() })
		return &terminalProcess{command: &exec.Cmd{}, pty: writer, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}
	}
	key, fresh := terminalKey("w1", false), terminal()
	s.terminals = map[string]*terminalProcess{key: terminal()}
	s.codexCommand = func(context.Context, ...string) ([]byte, error) {
		s.terminalsMu.Lock()
		s.terminals[key] = fresh
		s.terminalsMu.Unlock()
		return nil, nil
	}
	if w := postStop(s, "w1", ""); w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	if s.terminals[key] != fresh {
		t.Fatal("the new terminal was removed")
	}
	if _, err := fresh.pty.Write([]byte("x")); err != nil {
		t.Fatal("the new terminal was closed")
	}
}

// While the old agent shuts down, a new one can start with the same settings
// file and process id file.
func TestStopAgentScriptSparesANewAgent(t *testing.T) {
	_, workspace := stopTestServer(t)
	settings := filepath.Join(workspace, ".git", "anvil-terminal", "agent.claude.json")
	_ = os.MkdirAll(filepath.Dir(settings), 0o755)
	start := func(script string) (*exec.Cmd, chan struct{}) {
		cmd := exec.Command("sh", "-c", script, settings)
		cmd.Dir = workspace
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		_ = os.WriteFile(agentPIDPath(workspace, "agent"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
		return cmd, exited(cmd)
	}
	_, oldDone := start(`trap 'sleep 1.5; exit 0' TERM; while :; do sleep 0.1; done`)
	time.Sleep(300 * time.Millisecond)
	stop := exec.Command("sh", "-c", stopAgentScript(workspace, "agent", workspace))
	if err := stop.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	fresh, freshDone := start(`while :; do sleep 0.1; done`)
	if err := stop.Wait(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-oldDone:
	case <-time.After(time.Second):
		t.Fatal("the old agent still runs")
	}
	select {
	case <-freshDone:
		t.Fatal("the new agent was stopped")
	case <-time.After(300 * time.Millisecond):
	}
	if got := readString(agentPIDPath(workspace, "agent")); got != strconv.Itoa(fresh.Process.Pid) {
		t.Fatalf("process id file = %q", got)
	}
}

// A stopped agent's last report goes with it, so it doesn't look like working.
func TestStopAgentScriptRemovesTheState(t *testing.T) {
	_, workspace := stopTestServer(t)
	state := agentStatePath(workspace, "agent")
	_ = os.MkdirAll(filepath.Dir(state), 0o755)
	_ = os.WriteFile(state, []byte("working\n"), 0o644)
	_ = os.WriteFile(agentPIDPath(workspace, "agent"), []byte("999999"), 0o644)
	if out, err := exec.Command("sh", "-c", stopAgentScript(workspace, "agent", workspace)).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, reported := readAgentReport(state); reported {
		t.Fatal("the stopped agent still reports working")
	}
}

// Connecting to a running agent leaves a marker; starting one doesn't.
func TestLaunchCommandMarksARunningAgent(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	_, workspace := stopTestServer(t)
	dir, err := os.MkdirTemp("/tmp", "atmux")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TERM", "xterm-256color")
	defer exec.Command("tmux", "-L", "anvil", "kill-server").Run()
	script, conf, err := writeTerminalFiles(workspace, "agent", "exec sleep 60")
	if err != nil {
		t.Fatal(err)
	}
	marker := attachedPath(filepath.Dir(script), "agent")
	for _, wantMarker := range []bool{false, true} {
		terminal, err := pty.Start(exec.Command("sh", "-c", terminalLaunchCommand("agent", script, conf)))
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = io.Copy(io.Discard, terminal) }()
		time.Sleep(1500 * time.Millisecond)
		if _, err := os.Stat(marker); (err == nil) != wantMarker {
			t.Fatalf("marker = %v, want %v", err == nil, wantMarker)
		}
		_ = terminal.Close()
		time.Sleep(200 * time.Millisecond)
	}
}
