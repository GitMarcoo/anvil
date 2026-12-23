package server

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestAgentReportsDecideItsState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.state")
	process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), statePath: path}
	s := &Server{terminals: map[string]*terminalProcess{"ws:agent": process}}
	began := time.Now().Add(-10 * time.Minute)
	report := func(text string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, state, waitingFor string, reported bool) agentActivity {
		t.Helper()
		got := s.terminalActivity("ws:agent")
		if got.State != state || got.WaitingFor != waitingFor || got.Reported != reported {
			t.Fatalf("%s = %+v, want %s %q reported %v", when, got, state, waitingFor, reported)
		}
		return got
	}

	process.broadcast("redraw")
	check("no report", "working", "", false)
	report("idle", began)
	check("a redraw while idle", "idle", "", true)
	report("working", began)
	if got := check("working", "working", "", true); !got.WorkingSince.Equal(began) {
		t.Fatalf("working since %v, want %v", got.WorkingSince, began)
	}
	report("waiting error", began)
	check("stopped on an error", "waiting", "error", true)

	report("waiting permission", began)
	process.noteInput("\x1b[B")
	check("after an arrow key", "waiting", "permission", true)
	process.noteInput("1")
	check("after answering", "working", "", false)
	report("waiting permission", began.Add(time.Minute))
	check("the next prompt", "waiting", "permission", true)

	report("waiting question", began.Add(2*time.Minute))
	process.noteInput("blue")
	check("typing an answer", "waiting", "question", true)
	process.noteInput("\x1b")
	check("leaving the question", "working", "", false)

	report("working", began)
	process.mu.Lock()
	process.lastOutput = time.Now().Add(-2 * terminalWorkingWindow)
	process.mu.Unlock()
	check("quiet although it said working", "idle", "", false)
}

func TestAgentReportIgnoresAnythingUnexpected(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"empty": "", "unknown": "dancing", "reason": "waiting <b>"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, ok := readAgentReport(path); ok {
			t.Errorf("%s accepted as %+v", name, got)
		}
	}
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("idle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link, pipe := filepath.Join(dir, "link"), filepath.Join(dir, "pipe")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Fatal(err)
	}
	// Opening a pipe nobody writes to must not hang.
	for _, path := range []string{"", link, pipe, dir} {
		if _, ok := readAgentReport(path); ok {
			t.Errorf("%q accepted", path)
		}
	}
	if _, ok := readAgentReport(good); !ok {
		t.Error("regular report refused")
	}
}

func TestAgentStateScriptAndClaudeHooks(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "it's 100% #1")
	if err := os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAgentStateFiles(workspace, "agent"); err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Matcher string
			Hooks   []struct{ Command string }
		}
	}
	data, err := os.ReadFile(filepath.Join(workspace, ".git", "anvil-terminal", "agent.claude.json"))
	if err != nil || json.Unmarshal(data, &settings) != nil {
		t.Fatalf("settings = %s, %v", data, err)
	}
	path := agentStatePath(workspace, "agent")
	fire := func(event string) agentReport {
		t.Helper()
		out, err := exec.Command("sh", "-c", settings.Hooks[event][0].Hooks[0].Command).CombinedOutput()
		if err != nil || len(out) != 0 {
			t.Fatalf("%s hook printed %q, %v", event, out, err)
		}
		report, _ := readAgentReport(path)
		return report
	}
	if got := fire("UserPromptSubmit"); got.state != "working" {
		t.Fatalf("after a prompt = %+v", got)
	}
	began := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, began, began); err != nil {
		t.Fatal(err)
	}
	if got := fire("PostToolUse"); !got.at.Equal(began) {
		t.Fatalf("a tool call restarted the stretch of work: %v, want %v", got.at, began)
	}
	if got := fire("PreToolUse"); got.reason != "question" {
		t.Fatalf("after a question = %+v", got)
	}
	if got := fire("Notification"); got.reason != "question" {
		t.Fatalf("the late notice replaced the question: %+v", got)
	}
	if got := fire("Stop"); got.state != "idle" {
		t.Fatalf("after stopping = %+v", got)
	}
	if got := fire("Notification"); got.reason != "permission" {
		t.Fatalf("after a permission notice = %+v", got)
	}
	// A failing hook could block the person's prompt.
	if err := os.RemoveAll(filepath.Join(workspace, ".git", "anvil-terminal")); err != nil {
		t.Fatal(err)
	}
	fire("UserPromptSubmit")
}

func TestCodexStateComesFromItsOutput(t *testing.T) {
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("perl is not installed")
	}
	path := filepath.Join(t.TempDir(), "agent.state")
	command := exec.Command("perl", "agentstate/codex.pl", path)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ output, state, reason string }{
		{strings.Repeat("text ", 200) + "\x1b]7501;state=working:app=codex\x1b\\", "working", ""},
		{"x\x1b]7501;state=blo", "working", ""},
		{"cked:app=codex:kind=permission:id=a/b\x1b\\y", "waiting", "permission"},
		{"\x1b]7501;state=new:app=codex\x07", "waiting", "permission"},
		{"\x1b]7501;state=error:app=codex\x07", "waiting", "error"},
		{"\x1b]7501;state=working:app=codex\x07\x1b]7501;state=done:app=codex\x07", "idle", ""},
	} {
		if _, err := input.Write([]byte(step.output)); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		var got agentReport
		for time.Now().Before(deadline) {
			if got, _ = readAgentReport(path); got.state == step.state && got.reason == step.reason {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if got.state != step.state || got.reason != step.reason {
			t.Fatalf("after %q = %+v, want %s %s", step.output, got, step.state, step.reason)
		}
	}
	_ = input.Close()
	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}
}

func TestTerminalFilesNeverFollowALinkOutOfTheWorkspace(t *testing.T) {
	workspacePath := filepath.Join(t.TempDir(), "repo")
	host := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspacePath, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Code in the sandbox replaced the terminal directory with a link to a
	// directory of this host.
	if err := os.Symlink(host, filepath.Join(workspacePath, ".git", "anvil-terminal")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := writeTerminalFiles(workspacePath, "agent", "claude"); err == nil {
		t.Fatal("wrote terminal files through a link")
	}
	if entries, _ := os.ReadDir(host); len(entries) != 0 {
		t.Fatalf("files appeared on the host: %v", entries)
	}
}

func TestStartupDialogShowsAsWaiting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.state")
	process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), statePath: path}
	s := &Server{terminals: map[string]*terminalProcess{"ws:agent": process}}
	check := func(when, state, waitingFor string) {
		t.Helper()
		if got := s.terminalActivity("ws:agent"); got.State != state || got.WaitingFor != waitingFor {
			t.Fatalf("%s = %+v, want %s %q", when, got, state, waitingFor)
		}
	}

	process.broadcast("\x1b[1;1HSettings Warning\r\n")
	check("starting", "working", "")
	// tmux skips blanks with cursor moves, and the line can arrive in two reads.
	process.broadcast("\x1b[2mEnter\x1b[1Cto con")
	process.broadcast("firm\x1b[0m · Esc to cancel")
	check("a settings warning", "waiting", "startup")
	process.noteInput("\x1b[B")
	check("moving between choices", "waiting", "startup")
	process.noteInput("\r")
	check("after confirming", "working", "")
	process.broadcast("x")
	check("output right after it", "working", "")

	process.broadcast("Do you trust the files in this folder?\r\nEnter to confirm · Esc to exit")
	check("a second dialog", "waiting", "startup")
	if err := os.WriteFile(path, []byte("idle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	check("the session started, the question still open", "waiting", "startup")
	process.broadcast("\r\n" + strings.Repeat("─", 100) + "\r\n❯ ")
	check("the input box is drawn", "idle", "")

	shell := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}
	shell.broadcast("Enter to confirm")
	if !shell.dialogAt.IsZero() {
		t.Fatal("a shell's output counted as a dialog")
	}
}

func TestClaudeHooksAreKnownEvents(t *testing.T) {
	known := map[string]bool{"PreToolUse": true, "PostToolUse": true, "PostToolUseFailure": true, "Notification": true, "UserPromptSubmit": true, "SessionStart": true, "SessionEnd": true, "Stop": true, "StopFailure": true, "SubagentStart": true, "SubagentStop": true, "PreCompact": true, "PostCompact": true, "PermissionRequest": true}
	hooks := claudeStateSettings("/dir", "/state", "/transcript")["hooks"].(map[string]any)
	for event := range hooks {
		if !known[event] {
			t.Errorf("Claude Code warns about the unknown hook event %q at startup", event)
		}
	}
}

// Claude Code's hooks keep the running subagents next to the agent's state;
// the session list shows them while the agent works.
func TestSubagentsAreShownWhileWorking(t *testing.T) {
	workspace := t.TempDir()
	if _, err := writeAgentStateFiles(workspace, "agent"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(workspace, ".git", "anvil-terminal")
	settings, err := os.ReadFile(filepath.Join(dir, "agent.claude.json"))
	if err != nil || !strings.Contains(string(settings), `"Agent|Task"`) || !strings.Contains(string(settings), "subagents.sh") {
		t.Fatalf("settings = %s, %v", settings, err)
	}
	file := subagentsDir(agentStatePath(workspace, "agent"))
	hook := func(action, input string) {
		t.Helper()
		command := exec.Command("sh", filepath.Join(dir, "subagents.sh"), file, action)
		command.Stdin = strings.NewReader(input)
		if out, err := command.CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatalf("hook printed %q, %v", out, err)
		}
	}
	hook("start", `{"tool_name":"Agent","tool_input":{"description":"Find the auth code","prompt":"Look for \"description\": here"},"tool_use_id":"toolu_1"}`)
	hook("start", `{"tool_name":"Agent","tool_input":{"description":"Run the tests"},"tool_use_id":"toolu_2"}`)
	hook("end", `{"tool_use_id":"toolu_1"}`)
	state := agentStatePath(workspace, "agent")
	if got := readSubagents(state); len(got) != 1 || got[0] != "Run the tests" {
		t.Fatalf("subagents = %q", got)
	}
	s := New(nil, nil)
	_ = os.WriteFile(state, []byte("working\n"), 0o644)
	s.terminals = map[string]*terminalProcess{terminalKey("w", false): {statePath: state, lastOutput: time.Now(), clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}
	if activity := s.terminalActivity(terminalKey("w", false)); activity.State != "working" || len(activity.Subagents) != 1 {
		t.Fatalf("activity = %+v", activity)
	}
	hook("reset", `{}`)
	if got := readSubagents(state); len(got) != 0 {
		t.Fatalf("after Stop = %q", got)
	}
	// Whatever the sandbox writes there is cut down to short printable text,
	// and a link out of the workspace isn't followed.
	_ = os.MkdirAll(file, 0o755)
	_ = os.WriteFile(filepath.Join(file, "toolu_9"), []byte(strings.Repeat("y", 300)+"\x1b[31m"), 0o644)
	_ = os.WriteFile(filepath.Join(file, "not an id"), []byte("x"), 0o644)
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, []byte("secret"), 0o644)
	_ = os.Symlink(secret, filepath.Join(file, "toolu_link"))
	if got := readSubagents(state); len(got) != 1 || len([]rune(got[0])) > 81 || strings.ContainsRune(got[0], 0x1b) {
		t.Fatalf("subagents = %q", got)
	}
	_ = os.RemoveAll(file)
	_ = os.Symlink(t.TempDir(), file)
	if got := readSubagents(state); len(got) != 0 {
		t.Fatalf("followed a linked folder: %q", got)
	}
}

// Parallel subagents' hooks run at once; none of their entries is lost.
func TestSubagentHooksTakeTurns(t *testing.T) {
	workspace := t.TempDir()
	if _, err := writeAgentStateFiles(workspace, "agent"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(workspace, ".git", "anvil-terminal")
	file := subagentsDir(agentStatePath(workspace, "agent"))
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			command := exec.Command("sh", filepath.Join(dir, "subagents.sh"), file, "start")
			command.Stdin = strings.NewReader(fmt.Sprintf(`{"tool_input":{"description":"job %d"},"tool_use_id":"toolu_%d"}`, i, i))
			_ = command.Run()
		}()
	}
	wg.Wait()
	if got := readSubagents(agentStatePath(workspace, "agent")); len(got) != maxSubagents {
		t.Fatalf("%d subagents kept, want the last %d of 12", len(got), maxSubagents)
	}
	if entries, _ := os.ReadDir(file); len(entries) != 12 {
		t.Fatalf("%d entries after 12 parallel starts", len(entries))
	}
}

// With many entries, the newest by time are shown, whatever the folder order.
func TestSubagentsShowTheNewest(t *testing.T) {
	workspace := t.TempDir()
	state := agentStatePath(workspace, "agent")
	dir := subagentsDir(state)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := range 60 {
		path := filepath.Join(dir, fmt.Sprintf("toolu_%02d", i))
		_ = os.WriteFile(path, []byte(fmt.Sprintf("job %02d", i)), 0o644)
		at := now.Add(time.Duration(i-60) * time.Minute)
		_ = os.Chtimes(path, at, at)
	}
	got := readSubagents(state)
	if len(got) != maxSubagents || got[0] != "job 52" || got[maxSubagents-1] != "job 59" {
		t.Fatalf("subagents = %q", got)
	}
}

// Claude Code 2.1.357 asks this after its session started and reported idle.
// Everything typed meanwhile is lost, so it must show as waiting.
func TestQuestionAfterTheSessionStarted(t *testing.T) {
	question, err := os.ReadFile("testdata/claude-auto-mode-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "agent.state")
	start := func(output string) (*Server, *terminalProcess) {
		process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), statePath: path}
		for len(output) > 0 { // in pieces, as a terminal is read
			n := min(len(output), 50)
			process.broadcast(output[:n])
			output = output[n:]
		}
		return &Server{terminals: map[string]*terminalProcess{"ws:agent": process}}, process
	}
	if err := os.WriteFile(path, []byte("idle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, process := start("an earlier conversation\r\n" + string(question))
	if got := s.terminalActivity("ws:agent"); got.State != "waiting" || got.WaitingFor != "startup" {
		t.Fatalf("with the question open = %+v", got)
	}
	process.noteInput("x")
	process.broadcast("Not answered yet · ↑/↓ to choose · esc to decline")
	if got := s.terminalActivity("ws:agent"); got.State != "waiting" {
		t.Fatalf("after a key that doesn't answer it = %+v", got)
	}
	process.noteInput("\x1b")
	process.broadcast("❯ ")
	if got := s.terminalActivity("ws:agent"); got.State != "idle" {
		t.Fatalf("after answering = %+v", got)
	}
	// A conversation that only quotes the question goes on after it.
	s, _ = start(string(question) + "\r\n● That is the question Claude Code shows at startup, and why the message got lost.\r\n────────\r\n❯ \r\n────────\r\n  auto mode on (shift+tab to cycle)")
	if got := s.terminalActivity("ws:agent"); got.State != "idle" {
		t.Fatalf("with the question only quoted = %+v", got)
	}
}

func TestClaudeStartsWithAutoModeAsTheDefault(t *testing.T) {
	workspace := t.TempDir()
	setup, err := writeAgentStateFiles(workspace, "agent")
	if err != nil {
		t.Fatal(err)
	}
	for help, want := range map[string]string{`--settings <file> --permission-mode "auto"`: "agent.claude-auto.json", `--settings <file>`: "agent.claude.json"} {
		script := setup + "anvil_claude_help=" + terminalShellQuote(help) + "\nset --\n" + claudeStateSetup + "\nprintf '%s' \"$2\""
		out, err := exec.Command("sh", "-c", script).Output()
		if err != nil || filepath.Base(string(out)) != want {
			t.Fatalf("with help %q: settings %q, %v; want %s", help, out, err, want)
		}
		data, _ := os.ReadFile(string(out))
		if strings.Contains(string(data), `"defaultMode":"auto"`) != strings.Contains(want, "auto") || !strings.Contains(string(data), "state.sh") {
			t.Fatalf("%s = %s", want, data)
		}
	}
}

// Moving between the choices redraws only those, and the logo moves by
// itself; both are recorded from Claude Code. The question stays open.
func TestMovingBetweenAQuestionsChoices(t *testing.T) {
	question, err := os.ReadFile("testdata/claude-auto-mode-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	var moves []string
	data, err := os.ReadFile("testdata/claude-auto-mode-moves.json")
	if err != nil || json.Unmarshal(data, &moves) != nil || len(moves) < 3 {
		t.Fatalf("moves: %v", err)
	}
	path := filepath.Join(t.TempDir(), "agent.state")
	if err := os.WriteFile(path, []byte("idle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), statePath: path}
	s := &Server{terminals: map[string]*terminalProcess{"ws:agent": process}}
	process.broadcast(string(question))
	for range 50 {
		process.broadcast("\x1b[H█▟\x1b[7G█▟\x1b[37;3H")
	}
	for range 5 {
		for i, move := range moves {
			process.noteInput([]string{"\x1b[B", "\x1bOA", "\t"}[i%3])
			process.broadcast(move)
			if got := s.terminalActivity("ws:agent"); got.State != "waiting" || got.WaitingFor != "startup" {
				t.Fatalf("after moving = %+v", got)
			}
		}
	}
	process.noteInput("\r")
	process.broadcast("❯ ")
	if got := s.terminalActivity("ws:agent"); got.State != "idle" {
		t.Fatalf("after answering = %+v", got)
	}
}

// Once the agent has worked, a reply that ends like a question is a reply.
func TestAReplyIsNotAStartupQuestion(t *testing.T) {
	reply := "The script prints: Press Enter to continue.\r\n✻ Worked for 12s"
	for _, looked := range []bool{true, false} {
		path := filepath.Join(t.TempDir(), "agent.state")
		report := func(state string, ago time.Duration) {
			t.Helper()
			if err := os.WriteFile(path, []byte(state+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_ = os.Chtimes(path, time.Now(), time.Now().Add(-ago))
		}
		process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), statePath: path}
		s := &Server{terminals: map[string]*terminalProcess{"ws:agent": process}}
		report("idle", time.Minute)
		process.broadcast("❯ ")
		if looked { // the dashboard may or may not ask in between
			s.terminalActivity("ws:agent")
		}
		report("working", 30*time.Second)
		process.broadcast(reply)
		report("idle", 0)
		if got := s.terminalActivity("ws:agent"); got.State != "idle" {
			t.Fatalf("looked at before = %v: %+v", looked, got)
		}
		process.broadcast(reply)
		if got := s.terminalActivity("ws:agent"); got.State != "idle" {
			t.Fatalf("drawn again = %+v", got)
		}
	}
}

// The report of the agent before this one is still there until the start
// script runs. Looking at the agent meanwhile must not end its startup.
func TestALeftoverReportDoesNotEndStartup(t *testing.T) {
	question, err := os.ReadFile("testdata/claude-auto-mode-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{"idle", "working", "waiting permission"} {
		path := filepath.Join(t.TempDir(), "agent.state")
		if err := os.WriteFile(path, []byte(old+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(path, time.Now(), time.Now().Add(-time.Hour))
		leftover, _ := readAgentReport(path)
		process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), statePath: path, leftoverAt: leftover.at}
		s := &Server{terminals: map[string]*terminalProcess{"ws:agent": process}}
		waiting := func(when string) {
			t.Helper()
			if got := s.terminalActivity("ws:agent"); got.State != "waiting" || got.WaitingFor != "startup" {
				t.Fatalf("old %q, %s = %+v", old, when, got)
			}
		}
		s.terminalActivity("ws:agent")
		process.broadcast("Do you trust the files in this folder?\r\nenter to confirm · esc to cancel")
		waiting("before the old report is removed")
		process.noteInput("\r")
		_ = os.Remove(path)
		s.terminalActivity("ws:agent")
		if err := os.WriteFile(path, []byte("idle\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		process.broadcast(string(question))
		waiting("after the session started")
	}
}

// Gemini CLI and older versions never report. A line like a question's only
// counts for them while nothing much follows it.
func TestAgentsThatNeverReportAreNotStuckWaiting(t *testing.T) {
	process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), statePath: filepath.Join(t.TempDir(), "agent.state")}
	s := &Server{terminals: map[string]*terminalProcess{"ws:agent": process}}
	process.broadcast("Press Enter to continue.")
	if got := s.terminalActivity("ws:agent"); got.State != "waiting" {
		t.Fatalf("a question = %+v", got)
	}
	process.broadcast(strings.Repeat("more output ", 20))
	if got := s.terminalActivity("ws:agent"); got.State != "working" {
		t.Fatalf("with more output after it = %+v", got)
	}
}
