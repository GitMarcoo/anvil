package server

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/net/websocket"
)

func TestTerminalExecArgsProvidesOpenCodeConfigToInteractiveShell(t *testing.T) {
	t.Setenv("ANVIL_OPENAI_API_KEY", "test-secret-not-in-args")
	t.Setenv("OPENAI_API_KEY", "")
	session := &Session{ID: "session-1", Agent: "opencode", Model: "openai/gpt-5.5", WorkspacePath: "/workspace/repo"}
	args := terminalExecArgs(session, session.ID, session.Agent, "if command -v bash; then exec bash -l; fi")
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "test-secret-not-in-args") || !strings.Contains(joined, "--env OPENAI_API_KEY") {
		t.Fatalf("API key should be passed by variable name, not in process arguments: %#v", args)
	}
	for _, want := range []string{
		"OPENCODE_CONFIG_CONTENT=",
		`"model":"openai/gpt-5.5"`,
		"/workspace/repo/.git/ANVIL_AGENT_INSTRUCTIONS.md",
		"-it anvil-session-1 -- sh -lc",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("terminal args %q do not contain %q", joined, want)
		}
	}
}

func TestTerminalExecArgsUsesConfiguredDefaultModel(t *testing.T) {
	t.Setenv("ANVIL_MODEL", "openai/gpt-5.4")
	session := &Session{ID: "session-1", Agent: "opencode", WorkspacePath: "/workspace/repo"}
	args := terminalExecArgs(session, session.ID, session.Agent, "exec bash -l")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, `"model":"openai/gpt-5.4"`) {
		t.Fatalf("terminal args did not include ANVIL_MODEL: %s", joined)
	}
}

func TestTerminalExecArgsEnablesRequestedJVMDebugEnvironment(t *testing.T) {
	session := &Session{ID: "session-1", Agent: "shell", WorkspacePath: "/workspace/repo", DebugEnabled: true}
	args := terminalExecArgs(session, session.ID, session.Agent, "exec bash -l")
	if !strings.Contains(strings.Join(args, " "), "--env ANVIL_JDWP=1") {
		t.Fatalf("debug-enabled terminal args = %#v", args)
	}
}

func TestClaudeTerminalGetsAnvilInstructions(t *testing.T) {
	session := &Session{ID: "session-1", Agent: "claude", WorkspacePath: "/workspace/repo", Title: "Bob's fix"}
	command := terminalStartCommand(session, "claude", false, claudeChoice{"claude-opus-5-6", "medium"})
	for _, want := range []string{"exec claude", "--remote-control", `anvil_rc_name='Anvil · Bob'\''s fix'`, `--remote-control "$anvil_rc_name"`, "--remote-control-session-name-prefix", "--permission-mode auto", "--append-system-prompt", "/workspace/repo/.git/ANVIL_AGENT_INSTRUCTIONS.md", "--continue"} {
		if !strings.Contains(command, want) {
			t.Errorf("claude start command %q does not contain %q", command, want)
		}
	}
	if shell := terminalStartCommand(session, "claude", true, claudeChoice{}); strings.Contains(shell, "claude") {
		t.Errorf("shell terminal should not start claude: %q", shell)
	}
}

func TestCodexTerminalGetsAnvilInstructionsAndRemoteControl(t *testing.T) {
	workspacePath := t.TempDir()
	if err := os.MkdirAll(workspacePath+"/.git", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workspacePath+"/.git/ANVIL_AGENT_INSTRUCTIONS.md", []byte("# Rules\nDon't push to \"main\".\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	session := &Session{ID: "session-1", Agent: "codex", WorkspacePath: workspacePath}
	command := terminalStartCommand(session, "codex", false, claudeChoice{})
	for _, want := range []string{"exec codex", "codex remote-control start", "resume --last", `developer_instructions="# Rules\nDon'\''t push to \"main\".\n"`} {
		if !strings.Contains(command, want) {
			t.Errorf("codex start command %q does not contain %q", command, want)
		}
	}
	if withTask := codexStartCommandWithPrompt(workspacePath+"/.git/missing.md", "fix the build"); !strings.Contains(withTask, "set -- 'fix the build'") || strings.Contains(withTask, "developer_instructions") {
		t.Errorf("codex start command with a task = %q", withTask)
	}
}

func TestTerminalProcessReplaysOutputToReconnectingClient(t *testing.T) {
	process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}
	first, replay := process.attach()
	if replay != "" {
		t.Fatalf("new process replay = %q", replay)
	}
	process.broadcast("hello ")
	if got := <-first.output; got != "hello " {
		t.Fatalf("attached client got %q", got)
	}
	process.detach(first)
	process.broadcast("world")
	second, replay := process.attach()
	if replay != "hello world" {
		t.Fatalf("reconnect replay = %q, want output written while detached too", replay)
	}
	process.finish("bye" + terminalExitedMarker)
	if got := <-second.output; !strings.Contains(got, terminalExitedMarker) {
		t.Fatalf("exit notice = %q", got)
	}
	if _, open := <-second.output; open {
		t.Fatal("client channel should close when the process exits")
	}
}

func TestAppendScrollbackKeepsNewestOutputFromLineStart(t *testing.T) {
	buffer := appendScrollback(nil, strings.Repeat("a", terminalScrollbackLimit-2)+"\n")
	buffer = appendScrollback(buffer, "xx\nnewest")
	if string(buffer) != "xx\nnewest" {
		t.Fatalf("scrollback = %q, want the old partial line dropped", string(buffer))
	}
}

func TestTerminalHidesSBXRefreshLockWarning(t *testing.T) {
	input := "WARN: docker hub refresh lock held by another process: context deadline exceeded\r\nagent@box:~/repo$ "
	if got := stripSBXTerminalNoise(input); got != "agent@box:~/repo$ " {
		t.Fatalf("stripSBXTerminalNoise = %q", got)
	}
	if got := stripSBXTerminalNoise("plain output\r\n"); got != "plain output\r\n" {
		t.Fatalf("unrelated output changed: %q", got)
	}
}

func TestTerminalLaunchReattachesToTmuxSession(t *testing.T) {
	workspace := t.TempDir()
	scriptPath, confPath, err := writeTerminalFiles(workspace, "agent", "exec claude")
	if err != nil {
		t.Fatal(err)
	}
	command := terminalLaunchCommand("agent", scriptPath, confPath)
	for _, want := range []string{"new-session -A -s agent", "-L anvil", "/tmp/anvil-terminal-agent.pid", `kill "$anvil_old_pid"`} {
		if !strings.Contains(command, want) {
			t.Errorf("launch command %q does not contain %q", command, want)
		}
	}
	script, err := os.ReadFile(scriptPath)
	if err != nil || !strings.Contains(string(script), "exec claude") || !strings.Contains(string(script), workspace) {
		t.Fatalf("start script = %q, %v", script, err)
	}
	conf, err := os.ReadFile(confPath)
	if err != nil || !strings.Contains(string(conf), "escape-time 0") {
		t.Fatalf("tmux config = %q, %v", conf, err)
	}
}

func TestTerminalHidesColoredAndSplitRefreshLockWarning(t *testing.T) {
	if got := stripSBXTerminalNoise("$ \x1b[33mWARN\x1b[0m: docker hub refresh lock held by another process: context deadline exceeded\r\nnext"); got != "$ next" {
		t.Fatalf("colored warning not stripped: %q", got)
	}
	var f sbxNoiseFilter
	got := f.filter("agent@box:~/repo$ WARN: docker hub ref")
	got += f.filter("resh lock held by another process: context deadline exceeded\r\nls\r\n")
	if got != "agent@box:~/repo$ ls\r\n" {
		t.Fatalf("split warning not stripped: %q", got)
	}
	var g sbxNoiseFilter
	if got := g.filter("Working on it W"); got != "Working on it W" {
		t.Fatalf("short tail held back: %q", got)
	}
}

func TestTerminalActivityTracksWorkingStretchAndRate(t *testing.T) {
	process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}
	s := &Server{terminals: map[string]*terminalProcess{"ws:agent": process}}

	if got := s.terminalActivity("missing"); got.State != "not-started" {
		t.Fatalf("missing terminal state = %q, want not-started", got.State)
	}

	process.broadcast(strings.Repeat("x", 1000))
	first := s.terminalActivity("ws:agent")
	if first.State != "working" || first.WorkingSince.IsZero() || first.OutputRate <= 0 {
		t.Fatalf("after output = %+v, want working with a start time and a rate", first)
	}
	process.broadcast("more")
	if again := s.terminalActivity("ws:agent"); !again.WorkingSince.Equal(first.WorkingSince) {
		t.Fatalf("working stretch restarted on continued output: %v then %v", first.WorkingSince, again.WorkingSince)
	}

	// After a quiet spell the agent is idle, and the next output starts a new stretch.
	process.mu.Lock()
	process.lastOutput = time.Now().Add(-2 * terminalWorkingWindow)
	process.mu.Unlock()
	if idle := s.terminalActivity("ws:agent"); idle.State != "idle" || !idle.WorkingSince.IsZero() || idle.OutputRate != 0 {
		t.Fatalf("after quiet = %+v, want idle with no start time or rate", idle)
	}
	process.broadcast("back")
	if resumed := s.terminalActivity("ws:agent"); !resumed.WorkingSince.After(first.WorkingSince) {
		t.Fatalf("new stretch start %v is not after %v", resumed.WorkingSince, first.WorkingSince)
	}
}

func TestTerminalOutputRateDecays(t *testing.T) {
	now := time.Now()
	process := &terminalProcess{activity: 400, activityAt: now}
	if got := process.outputRate(now.Add(terminalActivityHalfLife)); got < 199 || got > 201 {
		t.Fatalf("rate after one half-life = %v, want 200", got)
	}
}

func TestWatchingATerminalNeverTouchesIt(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer ptmx.Close()
	defer tty.Close()
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.setSession(&Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: t.TempDir(), Sandbox: &Sandbox{Name: "anvil-w1"}})
	web := httptest.NewServer(srv.Handler())
	defer web.Close()
	watch := func() *websocket.Conn {
		ws, err := websocket.Dial("ws"+strings.TrimPrefix(web.URL, "http")+"/terminal/w1?watch=true", "", web.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
		return ws
	}
	receive := func(ws *websocket.Conn) string {
		var got string
		if err := websocket.Message.Receive(ws, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	// An agent that isn't running stays that way.
	ws := watch()
	if got := receive(ws); got != terminalExitedMarker {
		t.Fatalf("watching a stopped agent sent %q", got)
	}
	ws.Close()
	if len(srv.terminals) != 0 {
		t.Fatal("watching started the agent")
	}

	process := &terminalProcess{key: "w1:agent", pty: ptmx, size: terminalDefaultSize, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}
	process.broadcast("hello")
	srv.terminalsMu.Lock()
	srv.terminals = map[string]*terminalProcess{"w1:agent": process}
	srv.terminalsMu.Unlock()
	if err := pty.Setsize(ptmx, &terminalDefaultSize); err != nil {
		t.Fatal(err)
	}

	ws = watch()
	defer ws.Close()
	if got := receive(ws); got != terminalSizeMarker(terminalDefaultSize)+"hello" {
		t.Fatalf("replay = %q", got)
	}
	if srv.hasAttachedTerminal("w1") {
		t.Fatal("a watcher keeps the sandbox awake")
	}
	for _, message := range []string{`{"type":"resize","cols":40,"rows":10}`, `{"type":"input","data":"rm -rf\n"}`} {
		if err := websocket.Message.Send(ws, message); err != nil {
			t.Fatal(err)
		}
	}
	// Someone typing in the full terminal resizes it; the watcher follows. Its
	// own messages above were sent first, so they would show up by now.
	process.resize(pty.Winsize{Cols: 90, Rows: 20})
	if got := receive(ws); got != terminalSizeMarker(pty.Winsize{Cols: 90, Rows: 20}) {
		t.Fatalf("after resize got %q", got)
	}
	process.broadcast("more")
	if got := receive(ws); got != "more" {
		t.Fatalf("live output = %q", got)
	}
	if rows, cols, err := pty.Getsize(ptmx); err != nil || rows != 20 || cols != 90 {
		t.Fatalf("size = %dx%d, %v", cols, rows, err)
	}
	_ = tty.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if n, err := tty.Read(make([]byte, 64)); err == nil {
		t.Fatalf("a watcher typed %d bytes into the terminal", n)
	}
}
