package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testTranscript = `{"type":"summary","summary":"Fix login"}
{"type":"user","uuid":"u1","timestamp":"2026-12-18T10:00:00Z","message":{"role":"user","content":"Fix the login page"}}
{"type":"user","uuid":"meta","isMeta":true,"message":{"role":"user","content":"<local-command-caveat>Caveat</local-command-caveat>"}}
{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Looking at it."}]}}
{"type":"assistant","uuid":"a2","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./...\necho done","description":"Run the tests"}}]}}
{"type":"user","uuid":"r1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"\u001b[31mFAIL\u001b[0m login_test.go","is_error":true}]}}
{"type":"assistant","uuid":"a3","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Edit","input":{"file_path":"/work/repo/login.go","old_string":"a","new_string":"b"}}]}}
{"type":"user","uuid":"r2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":[{"type":"text","text":"Updated"}]}]}}
{"type":"assistant","uuid":"side","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"subagent talk"}]}}
{"type":"user","uuid":"c1","message":{"role":"user","content":"<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args>opus</command-args>"}}
{"type":"user","uuid":"c2","message":{"role":"user","content":"<local-command-stdout>Set model to opus</local-command-stdout>"}}
{"type":"user","uuid":"i1","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}
{"type":"system","subtype":"compact_boundary","uuid":"s1"}
{"type":"assistant","uuid":"a4","message":{"role":"assistant","content":[{"type":"tool_use","id":"t3","name":"TodoWrite","input":{"todos":[{"content":"Fix it","status":"completed"},{"content":"Test it","status":"in_progress"}]}}]}}
not json
`

func TestParseClaudeTranscript(t *testing.T) {
	items := parseClaudeTranscript([]byte(testTranscript), "/work/repo")
	type want struct{ role, text, tool, summary string }
	wants := []want{
		{"user", "Fix the login page", "", ""},
		{"assistant", "Looking at it.", "", ""},
		{"tool", "", "Bash", "Run the tests"},
		{"result", "FAIL login_test.go", "", ""},
		{"tool", "", "Edit", "login.go"},
		{"result", "Updated", "", ""},
		{"user", "/model opus", "", ""},
		{"system", "Set model to opus", "", ""},
		{"system", "Interrupted", "", ""},
		{"system", "Conversation compacted", "", ""},
		{"tool", "", "TodoWrite", "2 tasks"},
	}
	if len(items) != len(wants) {
		t.Fatalf("got %d items: %+v", len(items), items)
	}
	for i, w := range wants {
		got := items[i]
		if got.Role != w.role || got.Text != w.text || got.Tool != w.tool || got.Summary != w.summary {
			t.Errorf("item %d = %+v, want %+v", i, got, w)
		}
	}
	if items[2].Detail != "go test ./...\necho done" || items[2].ToolUseID != "t1" || items[3].ToolUseID != "t1" || !items[3].IsError {
		t.Errorf("bash call and result = %+v / %+v", items[2], items[3])
	}
	if items[4].Detail != "- a\n+ b" {
		t.Errorf("edit diff = %q", items[4].Detail)
	}
	if items[10].Detail != "☑ Fix it\n◐ Test it" {
		t.Errorf("todos = %q", items[10].Detail)
	}
	if items[0].ID != "u1:0" || items[0].Time != "2026-12-18T10:00:00Z" {
		t.Errorf("first item = %+v", items[0])
	}
}

func TestTruncateChatKeepsWholeCharacters(t *testing.T) {
	got := truncateChat(strings.Repeat("é", 10), 5)
	if !strings.HasPrefix(got, "éé\n… (") {
		t.Fatalf("got %q", got)
	}
}

func TestPromptFromScreen(t *testing.T) {
	screen := "older output\n 2. not part of it\n╭────────╮\n│ Bash command                    │\n│   rm -rf build                  │\n│ Do you want to proceed?         │\n│ ❯ 1. Yes                        │\n│   2. Yes, and don't ask again   │\n│   3. No, and tell Claude what to do differently (esc) │\n╰────────╯\n"
	text, options := promptFromScreen(screen)
	if len(options) != 3 || options[0] != (chatOption{Key: "1", Label: "Yes"}) || options[2].Label != "No, and tell Claude what to do differently (esc)" {
		t.Fatalf("options = %+v", options)
	}
	if !strings.Contains(text, "rm -rf build") || strings.Contains(text, "╰") {
		t.Fatalf("screen = %q", text)
	}
	if _, options := promptFromScreen("2. only a second line\n"); len(options) != 0 {
		t.Fatalf("choices must count up from 1: %+v", options)
	}
}

func TestValidTranscriptPath(t *testing.T) {
	for path, ok := range map[string]bool{
		"/sandbox/.claude/projects/-work-repo/abc.jsonl": true,
		"relative/projects/abc.jsonl":                    false,
		"/sandbox/.claude/projects/../x.jsonl":           false,
		"/sandbox/.claude/projects/abc.json":             false,
		"/etc/passwd.jsonl":                              false,
		"/sandbox/.claude/projects/a\nb.jsonl":           false,
	} {
		if validTranscriptPath(path) != ok {
			t.Errorf("validTranscriptPath(%q) = %v", path, !ok)
		}
	}
}

func chatTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	s := monitoringTestServer()
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.sessions["work"] = &Session{ID: "work", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-work"}}
	return s, workspace
}

func TestAgentChatReadsTheTranscriptFromWhereItLeftOff(t *testing.T) {
	s, workspace := chatTestServer(t)
	file := "/sandbox/.claude/projects/-work/abc.jsonl"
	if err := os.WriteFile(transcriptRecordPath(workspace, "agent"), []byte(file+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentStatePath(workspace, "agent"), []byte("waiting permission\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","uuid":"u2","message":{"role":"user","content":"And the signup page"}}` + "\n"
	var scripts []string
	s.codexCommand = func(_ context.Context, args ...string) ([]byte, error) {
		script := args[len(args)-1]
		scripts = append(scripts, script)
		if strings.Contains(script, "capture-pane") {
			return []byte("Do you want to proceed?\n❯ 1. Yes\n  2. No\n"), nil
		}
		// Half a line at the end is left for the next read.
		return []byte("ANVIL-TRANSCRIPT 900 100 900 " + file + "\n" + line + `{"type":"user"`), nil
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/work/agent/chat?file="+file+"&offset=100", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	var got chatResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Reset || got.File != file || got.Offset != 100+int64(len(line)) || !got.More {
		t.Fatalf("position = %+v", got)
	}
	if len(got.Items) != 1 || got.Items[0].Text != "And the signup page" {
		t.Fatalf("items = %+v", got.Items)
	}
	if got.State != "waiting" || got.WaitingFor != "permission" || len(got.Options) != 2 || got.Options[1].Label != "No" {
		t.Fatalf("prompt = %+v", got)
	}
	if !strings.Contains(scripts[0], "f='"+file+"'") || !strings.Contains(scripts[0], "-le \"$size\" ]; then off=100; fi") {
		t.Fatalf("script = %s", scripts[0])
	}
}

func TestAgentChatResetsWhenTheConversationChanges(t *testing.T) {
	s, _ := chatTestServer(t)
	s.codexCommand = func(context.Context, ...string) ([]byte, error) {
		return []byte("ANVIL-TRANSCRIPT 10 0 10 /sandbox/.claude/projects/-work/new.jsonl\n"), nil
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/work/agent/chat?file=/sandbox/.claude/projects/-work/old.jsonl&offset=500", nil))
	var got chatResponse
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if !got.Reset || got.File != "/sandbox/.claude/projects/-work/new.jsonl" || got.Offset != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestAgentChatOnlyForRunningClaudeCode(t *testing.T) {
	s, _ := chatTestServer(t)
	s.sessions["codex"] = &Session{ID: "codex", Status: "running", Mode: "terminal", Agent: "codex", WorkspacePath: "/w", Sandbox: &Sandbox{}}
	s.sessions["asleep"] = &Session{ID: "asleep", Status: "stopped", Mode: "terminal", Agent: "claude", WorkspacePath: "/w"}
	s.codexCommand = func(context.Context, ...string) ([]byte, error) {
		t.Fatal("the sandbox should not be asked")
		return nil, nil
	}
	for _, id := range []string{"codex", "asleep"} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/"+id+"/agent/chat", nil))
		if w.Code != http.StatusConflict {
			t.Errorf("%s: %d %s", id, w.Code, w.Body.String())
		}
	}
}

func TestAgentInputPastesTheMessageAndPressesEnter(t *testing.T) {
	s, _ := chatTestServer(t)
	var script string
	s.codexCommand = func(_ context.Context, args ...string) ([]byte, error) {
		script = args[len(args)-1]
		return nil, nil
	}
	message := "Fix it\nand it's \"done\""
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/agent/input", strings.NewReader(`{"text":"Fix it\nand it's \"done\"\n"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(message))
	for _, part := range []string{"has-session -t '=agent:'", "printf '%s' '" + encoded + "' | base64 -d", "paste-buffer -p -d -b 'anvil-chat-agent' -t '=agent:'", "send-keys -t '=agent:' Enter"} {
		if !strings.Contains(script, part) {
			t.Errorf("script lacks %q: %s", part, script)
		}
	}
}

func TestAgentInputKeys(t *testing.T) {
	s, _ := chatTestServer(t)
	var script string
	output := ""
	s.codexCommand = func(_ context.Context, args ...string) ([]byte, error) {
		script = args[len(args)-1]
		return []byte(output), nil
	}
	send := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/agent/input", strings.NewReader(body)))
		return w
	}
	if w := send(`{"key":"2"}`); w.Code != http.StatusOK || !strings.HasSuffix(script, "send-keys -t '=agent:' 2") {
		t.Fatalf("%d %s: %s", w.Code, w.Body.String(), script)
	}
	if w := send(`{"key":"escape"}`); w.Code != http.StatusOK || !strings.HasSuffix(script, "send-keys -t '=agent:' Escape") {
		t.Fatalf("%d: %s", w.Code, script)
	}
	if w := send(`{"key":"C-c; rm -rf /"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown key: %d", w.Code)
	}
	for _, empty := range []string{`{"text":"  "}`, `{"text":"\u001b"}`} {
		if w := send(empty); w.Code != http.StatusBadRequest {
			t.Fatalf("empty message %s: %d", empty, w.Code)
		}
	}
	output = "ANVIL-NO-AGENT\n"
	if w := send(`{"text":"hello"}`); w.Code != http.StatusConflict {
		t.Fatalf("no agent: %d", w.Code)
	}
}

func TestTranscriptHookRecordsThePath(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := writeAgentStateFiles(workspace, "agent"); err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	data, _ := os.ReadFile(filepath.Join(workspace, ".git", "anvil-terminal", "agent.claude.json"))
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	if len(settings.Hooks["PostToolUse"][0].Hooks) != 1 {
		t.Fatalf("tool calls should not record the transcript: %s", data)
	}
	hooks := settings.Hooks["SessionStart"][0].Hooks
	// The state, the transcript's path, and clearing the subagents.
	if len(hooks) != 3 || !strings.Contains(hooks[2].Command, "subagents.sh") {
		t.Fatalf("SessionStart hooks = %+v", hooks)
	}
	path := "/sandbox/.claude/projects/-work/abc.jsonl"
	command := exec.Command("sh", "-c", hooks[1].Command)
	command.Stdin = strings.NewReader(`{"session_id":"abc","transcript_path":"` + path + `","cwd":"/work","hook_event_name":"SessionStart"}`)
	if out, err := command.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("hook printed %q, %v", out, err)
	}
	if got := readTranscriptRecord(transcriptRecordPath(workspace, "agent")); got != path {
		t.Fatalf("recorded %q", got)
	}
}

// Nothing in a message can end the paste, also not once parts are removed.
func TestPasteTextHasNoControlCharacters(t *testing.T) {
	for text, want := range map[string]string{
		"a\x1b[201\x1b[201~~b":      "a[201[201~~b",
		"a\u009b201~b\x03\x7f\x00c": "a201~bc",
		"one\r\ntwo\rthree\tx\n\n":  "one\ntwo\nthree\tx",
		"héllo ✓ 你好":                "héllo ✓ 你好",
	} {
		if got := pasteText(text); got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
	}
}

func TestAgentInputTypesIntoTheAgentsTerminal(t *testing.T) {
	s, _ := chatTestServer(t)
	s.codexCommand = func(context.Context, ...string) ([]byte, error) {
		t.Fatal("used sbx exec although Anvil's terminal runs the agent")
		return nil, nil
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	process := &terminalProcess{pty: writer, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}
	s.terminals = map[string]*terminalProcess{terminalKey("work", false): process}
	chatPasteDelay = 0
	t.Cleanup(func() { chatPasteDelay = 300 * time.Millisecond })
	for _, body := range []string{`{"text":"Fix it\nnow\u001b[201\u001b[201~~\n"}`, `{"key":"2"}`, `{"key":"escape"}`, `{"key":"enter"}`} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/agent/input", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
	}
	writer.Close()
	typed, _ := io.ReadAll(reader)
	if want := "\x1b[200~Fix it\nnow[201[201~~\x1b[201~\r" + "2" + "\x1b" + "\r"; string(typed) != want {
		t.Fatalf("typed %q, want %q", typed, want)
	}
}

func TestAskedQuestionsCarryTheChoices(t *testing.T) {
	items := parseClaudeTranscript([]byte(`{"type":"assistant","uuid":"q","message":{"role":"assistant","content":[{"type":"tool_use","id":"t9","name":"AskUserQuestion","input":{"questions":[{"question":"Which one?","header":"Pick","multiSelect":false,"options":[{"label":"A","description":"first"},{"label":"B"}]},{"question":"","options":[{"label":"x"}]}]}}]}}`+"\n"), "")
	if len(items) != 1 || len(items[0].Questions) != 1 {
		t.Fatalf("items %+v", items)
	}
	question := items[0].Questions[0]
	if question.Question != "Which one?" || question.Header != "Pick" || len(question.Options) != 2 || question.Options[0].Description != "first" {
		t.Fatalf("question %+v", question)
	}
}

func TestRecentScreenWithoutTmux(t *testing.T) {
	process := &terminalProcess{clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}
	process.broadcast("old frame\r\n\x1b[2K\x1b[1A\x1b[2K\x1b[G")
	process.broadcast("\x1b[1mDo you want to proceed?\x1b[0m\r\n\x1b[36m❯\x1b[39m 1. Yes\r\n  2. No\r\nprogress 10%\rprogress 100%")
	screen, options := promptFromScreen(process.recentScreen())
	if len(options) != 2 || options[0].Label != "Yes" || options[1].Label != "No" {
		t.Fatalf("options %+v from %q", options, screen)
	}
	if !strings.HasSuffix(screen, "progress 100%") {
		t.Fatalf("screen %q", screen)
	}
}

// TestChatReadsTheEndFirstAndEarlierPartsOnRequest runs the read script on a
// long conversation: the first read gives its end, reads with before give the
// rest back to the start, and every message comes once, in order.
func TestChatReadsTheEndFirstAndEarlierPartsOnRequest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "projects", "-work", "long.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var transcript strings.Builder
	const count = 3000
	for i := 0; i < count; i++ {
		// Lines of different lengths, some long, so reads start mid-line.
		fmt.Fprintf(&transcript, `{"type":"user","uuid":"m%d","message":{"role":"user","content":"message %d %s"}}`+"\n", i, i, strings.Repeat("x", (i*37)%900))
	}
	if err := os.WriteFile(path, []byte(transcript.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func(file string, offset, before int64) chatResponse {
		t.Helper()
		output, err := exec.Command("sh", "-c", transcriptReadScript(path, "/work", file, offset, chatTailLimit, before)).Output()
		if err != nil {
			t.Fatal(err)
		}
		return transcriptReadResponse(output, file, offset, before, "/work")
	}
	first := read("", 0, 0)
	if !first.Reset || first.More || first.Start == 0 || first.Offset != int64(transcript.Len()) {
		t.Fatalf("first read: reset %v more %v start %d offset %d of %d", first.Reset, first.More, first.Start, first.Offset, transcript.Len())
	}
	if last := first.Items[len(first.Items)-1].Text; !strings.HasPrefix(last, fmt.Sprintf("message %d ", count-1)) {
		t.Fatalf("first read ends with %q", last)
	}
	items := first.Items
	start := first.Start
	for reads := 0; start > 0; reads++ {
		if reads > 10 {
			t.Fatal("never reached the start")
		}
		earlier := read(first.File, first.Offset, start)
		if earlier.Start >= start || earlier.Reset {
			t.Fatalf("earlier read went from %d to %d", start, earlier.Start)
		}
		items = append(earlier.Items, items...)
		start = earlier.Start
	}
	if len(items) != count {
		t.Fatalf("%d messages, want %d", len(items), count)
	}
	for i, item := range items {
		if fields := strings.Fields(item.Text); len(fields) < 2 || fields[1] != fmt.Sprint(i) {
			t.Fatalf("message %d is %q", i, item.Text)
		}
	}
	// Reading on from the end finds nothing new, and does not reset.
	if again := read(first.File, first.Offset, 0); again.Reset || len(again.Items) != 0 {
		t.Fatalf("reading on: %+v", again)
	}
}

// Two messages to one agent are typed one after the other, never as one prompt.
func TestAgentMessagesAreTypedOneAtATime(t *testing.T) {
	s, _ := chatTestServer(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	s.terminals = map[string]*terminalProcess{terminalKey("work", false): {pty: writer, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}
	chatPasteDelay = 20 * time.Millisecond
	t.Cleanup(func() { chatPasteDelay = 300 * time.Millisecond })
	handler := s.Handler()
	var wait sync.WaitGroup
	for range 5 {
		wait.Go(func() {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sessions/work/agent/input", strings.NewReader(`{"text":"hello"}`)))
			if w.Code != http.StatusOK {
				t.Errorf("%d %s", w.Code, w.Body.String())
			}
		})
	}
	wait.Wait()
	writer.Close()
	typed, _ := io.ReadAll(reader)
	if want := strings.Repeat("\x1b[200~hello\x1b[201~\r", 5); string(typed) != want {
		t.Fatalf("typed %q", typed)
	}
}

func TestKeyedLocksGiveUpWithTheirContext(t *testing.T) {
	var locks keyedLocks
	unlock, err := locks.lock(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := locks.lock(ctx, "a"); err == nil {
		t.Fatal("locked twice")
	}
	other, err := locks.lock(t.Context(), "b")
	if err != nil {
		t.Fatal(err)
	}
	other()
	unlock()
	if len(locks.locks) != 0 {
		t.Fatalf("locks left: %v", locks.locks)
	}
}

// The state of an agent that has exited is not its last report.
func TestAgentChatSaysWhenTheAgentIsNotRunning(t *testing.T) {
	s, workspace := chatTestServer(t)
	if err := os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentStatePath(workspace, "agent"), []byte("working\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.codexCommand = func(context.Context, ...string) ([]byte, error) { return nil, nil }
	s.terminals = map[string]*terminalProcess{terminalKey("work", false): {exited: true, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/work/agent/chat", nil))
	var response chatResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.State != "not-started" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// A line longer than one read is passed over instead of read forever.
func TestTranscriptReadsPassAnOverlongLine(t *testing.T) {
	long := strings.Repeat("x", chatReadLimit)
	header := "ANVIL-TRANSCRIPT 9999999 100 9999999 /h/.claude/projects/-w/a.jsonl\n"
	response := transcriptReadResponse([]byte(header+long), "/h/.claude/projects/-w/a.jsonl", 100, 0, "/w")
	if response.Offset != 100+int64(chatReadLimit) || !response.More || response.Reset {
		t.Fatalf("offset %d more %v", response.Offset, response.More)
	}
	s := monitoringTestServer()
	s.SetTranscriptDir(t.TempDir())
	const id = "20261221-120000-abcd0123"
	s.saveTaskTranscript(id, []byte(long+long+"\n"+testTranscript))
	offset, items := int64(0), 0
	for reads := 0; ; reads++ {
		response, err := s.readStoredTranscript(id, storedTranscriptFile, offset)
		if err != nil || reads > 5 {
			t.Fatalf("read %d at %d: %v", reads, offset, err)
		}
		offset, items = response.Offset, items+len(response.Items)
		if !response.More {
			break
		}
	}
	if items == 0 {
		t.Fatal("nothing after the long line was shown")
	}
}
