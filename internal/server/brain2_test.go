package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"anvil/internal/config"
	"anvil/internal/secretbox"
)

const brain2TestToken = "brain2-test-token-0123456789abcdefSECRET"

type brain2Received struct {
	Auth     string
	Envelope map[string]any
}

// fakeBrain2 is the ingest service: it answers each POST with the next of
// statuses, the last one repeating.
type fakeBrain2 struct {
	mu       sync.Mutex
	got      []brain2Received
	statuses []int
	server   *httptest.Server
}

func (f *fakeBrain2) requests() []brain2Received {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]brain2Received(nil), f.got...)
}

func (f *fakeBrain2) waitFor(t *testing.T, n int) []brain2Received {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if got := f.requests(); len(got) >= n {
			return got
		}
	}
	t.Fatalf("Brain2 got %d requests, want %d", len(f.requests()), n)
	return nil
}

// brain2Fixture is a server sending to a fake Brain2, a running workspace
// whose Claude Code agent has a transcript, and a sandbox that runs the
// collector's commands on this machine, with a stand-in python3 unless real.
type brain2Fixture struct {
	s          *Server
	brain2     *fakeBrain2
	session    *Session
	transcript string
	envelope   string // what the stand-in python3 prints; empty: it exits 3
	logs       *bytes.Buffer
	calls      [][]string
	mu         sync.Mutex
}

func newBrain2Fixture(t *testing.T, real bool) *brain2Fixture {
	t.Helper()
	f := &brain2Fixture{logs: &bytes.Buffer{}}
	f.s = New(nil, slog.New(slog.NewTextHandler(syncWriter{w: f.logs}, &slog.HandlerOptions{Level: slog.LevelDebug})))
	box, err := secretbox.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	f.s.SetConnectionStore(brain2ConnectionStore{}, box, "")
	f.brain2 = &fakeBrain2{statuses: []int{http.StatusAccepted}}
	f.brain2.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zipped, err := gzip.NewReader(r.Body)
		if err != nil || r.URL.Path != "/ingest/v1/items" || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("bad request %s %s: %v", r.Method, r.URL.Path, err)
			return
		}
		var envelope map[string]any
		_ = json.NewDecoder(zipped).Decode(&envelope)
		f.brain2.mu.Lock()
		status := f.brain2.statuses[min(len(f.brain2.got), len(f.brain2.statuses)-1)]
		f.brain2.got = append(f.brain2.got, brain2Received{Auth: r.Header.Get("Authorization"), Envelope: envelope})
		f.brain2.mu.Unlock()
		w.WriteHeader(status)
		switch status {
		case http.StatusAccepted:
			_, _ = w.Write([]byte(`{"status":"archived","note":"50 Sessions/app/2026-12-22 Fix login (sess-1).md"}`))
		case http.StatusOK:
			_, _ = w.Write([]byte(`{"status":"unchanged"}`))
		default:
			_, _ = w.Write([]byte(`{"error":"no"}`))
		}
	}))
	t.Cleanup(f.brain2.server.Close)

	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(t.TempDir(), "projects", "-work-app")
	if err := os.MkdirAll(projects, 0o755); err != nil {
		t.Fatal(err)
	}
	f.transcript = filepath.Join(projects, "sess-1.jsonl")
	f.writeTranscript(t, "Fix the login")
	if err := os.WriteFile(transcriptRecordPath(workspace, "agent"), []byte(f.transcript+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.session = &Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", Title: "Fix login", RepositoryURL: "https://git.example.test/o/app.git", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w1"}, CreatedAt: time.Now()}
	f.s.sessions["w1"] = f.session
	f.envelope = `{"schema":"brain2.ingest/v1","kind":"coding_session","source":"anvil","external_id":"sess-1","metadata":{"title":"Fix login"},"messages":[{"id":"u1"}]}`

	stand := t.TempDir()
	if err := os.WriteFile(filepath.Join(stand, "python3"), []byte("#!/bin/sh\n[ -s \"$BRAIN2_FAKE\" ] || exit 3\ncat \"$BRAIN2_FAKE\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "envelope.json")
	f.s.codexCommand = func(ctx context.Context, args ...string) ([]byte, error) {
		f.mu.Lock()
		f.calls = append(f.calls, args)
		envelope := f.envelope
		f.mu.Unlock()
		if len(args) < 5 || args[0] != "exec" || args[1] != "anvil-w1" || args[3] != "sh" {
			t.Errorf("unexpected sandbox command %q", args)
			return nil, nil
		}
		command := exec.CommandContext(ctx, "sh", "-c", args[len(args)-1])
		command.Env = os.Environ()
		if !real {
			if err := os.WriteFile(fake, []byte(envelope), 0o644); err != nil {
				t.Error(err)
			}
			command.Env = append(command.Env, "PATH="+stand+":"+os.Getenv("PATH"), "BRAIN2_FAKE="+fake)
		}
		return command.CombinedOutput()
	}
	f.configure(t, `{"url":"`+f.brain2.server.URL+`/ingest","token":"`+brain2TestToken+`"}`)
	return f
}

// brain2ConnectionStore takes the audit events and token cleanups of the
// flows under test.
type brain2ConnectionStore struct{ listOnlyConnectionStore }

func (brain2ConnectionStore) AddAuditEvent(context.Context, AuditEvent) error   { return nil }
func (brain2ConnectionStore) DeleteSessionTokens(context.Context, string) error { return nil }

type syncWriter struct{ w io.Writer }

var logMu sync.Mutex

func (s syncWriter) Write(p []byte) (int, error) {
	logMu.Lock()
	defer logMu.Unlock()
	return s.w.Write(p)
}

func (f *brain2Fixture) configure(t *testing.T, body string) brain2Response {
	t.Helper()
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/brain2", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /brain2 = %d %s", w.Code, w.Body.String())
	}
	var response brain2Response
	_ = json.Unmarshal(w.Body.Bytes(), &response)
	return response
}

func (f *brain2Fixture) writeTranscript(t *testing.T, lines ...string) {
	t.Helper()
	var b strings.Builder
	for i, text := range lines {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		record, _ := json.Marshal(map[string]any{"type": role, "uuid": "m" + string(rune('a'+i)), "sessionId": "sess-1", "cwd": "/work/app", "timestamp": "2026-12-22T10:0" + string(rune('0'+i)) + ":00Z", "message": map[string]any{"role": role, "content": text}})
		b.Write(append(record, '\n'))
	}
	if err := os.WriteFile(f.transcript, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// idle reports the agent idle since at, as Claude Code's Stop hook does.
func (f *brain2Fixture) idle(t *testing.T, at time.Time) {
	t.Helper()
	path := agentStatePath(f.session.WorkspacePath, "agent")
	if err := os.WriteFile(path, []byte("idle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func (f *brain2Fixture) setEnvelope(envelope string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.envelope = envelope
}

func (f *brain2Fixture) collected() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// settle waits for the goroutines a tick starts.
func (f *brain2Fixture) settle(t *testing.T, calls int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); f.collected() < calls; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the collector ran %d times, want %d", f.collected(), calls)
		}
	}
	time.Sleep(100 * time.Millisecond)
}

func (f *brain2Fixture) last() *Brain2Delivery {
	b := f.s.brain2()
	b.mu.Lock()
	defer b.mu.Unlock()
	if settings := b.settings[""]; settings != nil && settings.Last != nil {
		copy := *settings.Last
		return &copy
	}
	return nil
}

// lastWhen waits until the last delivery is recorded and matches.
func (f *brain2Fixture) lastWhen(t *testing.T, ok func(*Brain2Delivery) bool) *Brain2Delivery {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if last := f.last(); last != nil && ok(last) {
			return last
		}
	}
	t.Fatalf("last = %+v", f.last())
	return nil
}

func TestBrain2WaitsUntilTheAgentStaysIdle(t *testing.T) {
	f := newBrain2Fixture(t, false)
	now := time.Now()
	f.idle(t, now.Add(-time.Minute))
	f.s.brain2Tick(context.Background(), now)
	if time.Sleep(100 * time.Millisecond); f.collected() != 0 {
		t.Fatal("an agent idle for a minute may get a follow-up; don't send yet")
	}
	f.s.brain2Tick(context.Background(), now.Add(3*time.Minute))
	got := f.brain2.waitFor(t, 1)
	if got[0].Auth != "Bearer "+brain2TestToken || got[0].Envelope["external_id"] != "sess-1" {
		t.Fatalf("request = %+v", got[0])
	}
	f.lastWhen(t, func(last *Brain2Delivery) bool {
		return last.Status == "archived" && strings.Contains(last.Note, "50 Sessions/app/") && last.Title == "Fix login"
	})
	// The same idle stretch is sent once.
	f.s.brain2Tick(context.Background(), now.Add(10*time.Minute))
	if time.Sleep(100 * time.Millisecond); f.collected() != 1 {
		t.Fatalf("collected %d times", f.collected())
	}
	// A new idle stretch with the same conversation isn't sent again.
	f.idle(t, now.Add(time.Minute))
	f.s.brain2Tick(context.Background(), now.Add(10*time.Minute))
	f.settle(t, 2)
	// After a follow-up it is.
	f.setEnvelope(strings.Replace(f.envelope, `"u1"`, `"u2"`, 1))
	f.idle(t, now.Add(2*time.Minute))
	f.s.brain2Tick(context.Background(), now.Add(10*time.Minute))
	f.brain2.waitFor(t, 2)
}

func TestBrain2SkipsWhatTheCollectorLeavesOut(t *testing.T) {
	f := newBrain2Fixture(t, false)
	f.setEnvelope("") // exit 3: empty, or #no-brain2
	f.idle(t, time.Now().Add(-time.Hour))
	f.s.brain2Tick(context.Background(), time.Now())
	f.settle(t, 1)
	if len(f.brain2.requests()) != 0 || f.last() != nil {
		t.Fatalf("nothing should be sent or reported: %+v", f.last())
	}
	// Output that isn't an envelope is refused.
	f.setEnvelope(`["not", "an", "object"]`)
	f.idle(t, time.Now().Add(-time.Hour+time.Second))
	f.s.brain2Tick(context.Background(), time.Now())
	f.settle(t, 2)
	f.lastWhen(t, func(last *Brain2Delivery) bool { return strings.Contains(last.Error, "not a Brain2 envelope") })
	if len(f.brain2.requests()) != 0 {
		t.Fatal("output that isn't an envelope was sent")
	}
}

func TestBrain2NeverSendsAForgottenSessionAgain(t *testing.T) {
	f := newBrain2Fixture(t, false)
	f.brain2.statuses = []int{http.StatusConflict}
	f.idle(t, time.Now().Add(-time.Hour))
	f.s.brain2Tick(context.Background(), time.Now())
	f.lastWhen(t, func(last *Brain2Delivery) bool { return last.Status == "forgotten" })
	if forgotten := f.s.brain2Response("").LeaveOut; len(forgotten) != 0 || f.s.brain2Record("", func(*Brain2Settings) {}).Forgotten[0] != "sess-1" {
		t.Fatal("the session should be remembered as forgotten")
	}
	f.setEnvelope(strings.Replace(f.envelope, `"u1"`, `"u2"`, 1))
	f.idle(t, time.Now().Add(-time.Minute*30))
	f.s.brain2Tick(context.Background(), time.Now())
	f.settle(t, 2)
	if len(f.brain2.requests()) != 1 {
		t.Fatal("a forgotten session was sent again")
	}
}

func TestBrain2RetriesAtTheNextTrigger(t *testing.T) {
	f := newBrain2Fixture(t, false)
	f.brain2.statuses = []int{http.StatusServiceUnavailable, http.StatusAccepted}
	f.idle(t, time.Now().Add(-time.Hour))
	f.s.brain2Tick(context.Background(), time.Now())
	f.lastWhen(t, func(last *Brain2Delivery) bool { return strings.Contains(last.Error, "503") })
	// Stopping the workspace is the next trigger.
	stopped := false
	f.s.SetSessionStopper(func(ctx context.Context, session *Session, logger *slog.Logger) error {
		if f.collected() != 2 {
			t.Error("the sandbox stopped before its session was collected")
		}
		stopped = true
		return nil
	})
	if err := f.s.stopper(context.Background(), f.s.sessionSnapshot("w1"), f.s.logger); err != nil || !stopped {
		t.Fatal(err)
	}
	f.brain2.waitFor(t, 2)
}

func TestBrain2SendsBeforeAWorkspaceIsDeleted(t *testing.T) {
	f := newBrain2Fixture(t, false)
	removed := make(chan int, 1)
	f.s.remover = func(context.Context, *Session, *slog.Logger) error {
		removed <- f.collected()
		return nil
	}
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/sessions/w1", nil))
	if collected := <-removed; collected != 1 {
		t.Fatalf("collected %d times before the sandbox was removed", collected)
	}
	f.brain2.waitFor(t, 1)
}

func TestBrain2LeavesOutRepositories(t *testing.T) {
	f := newBrain2Fixture(t, false)
	response := f.configure(t, `{"leaveOut":["git@git.example.test:o/app.git"]}`)
	if !response.Enabled || len(response.LeaveOut) != 1 {
		t.Fatalf("response = %+v", response)
	}
	f.idle(t, time.Now().Add(-time.Hour))
	f.s.brain2Tick(context.Background(), time.Now())
	f.s.brain2BeforeStop(context.Background(), f.session)
	if time.Sleep(100 * time.Millisecond); f.collected() != 0 || len(f.brain2.requests()) != 0 {
		t.Fatal("a repository that is left out was sent")
	}
	// Turned off: nothing either.
	f.configure(t, `{"leaveOut":[],"token":""}`)
	f.s.brain2BeforeStop(context.Background(), f.session)
	if f.collected() != 0 {
		t.Fatal("Brain2 is off without a token")
	}
}

func TestBrain2SendsTasksWhenTheyEnd(t *testing.T) {
	f := newBrain2Fixture(t, false)
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	ran := make(chan bool, 1)
	f.s.executor = func(ctx context.Context, cfg config.RunConfig, _ *slog.Logger) error {
		PrepareTaskBrain2(ctx, repo)
		_, err := os.Stat(filepath.Join(repo, ".git", "anvil-terminal", brain2Collector))
		// What the run's script leaves (see internal/runner).
		_ = os.WriteFile(filepath.Join(repo, ".git", "anvil-brain2.json"), []byte(strings.Replace(f.envelope, "sess-1", "task-run", 1)), 0o644)
		ReportTaskBrain2(ctx, repo)
		ran <- err == nil
		return nil
	}
	if _, _, err := f.s.submitTaskFor(CreateTaskRequest{RepositoryURL: "https://git.example.test/o/app.git", Task: "Fix it", Agent: "claude"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if !<-ran {
		t.Fatal("the collector was not put in the task's repository")
	}
	if got := f.brain2.waitFor(t, 1); got[0].Envelope["external_id"] != "task-run" {
		t.Fatalf("got %+v", got[0].Envelope)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "anvil-brain2.json")); !os.IsNotExist(err) {
		t.Fatal("the envelope should be removed once read")
	}
}

func TestBrain2TokenStaysOnTheServer(t *testing.T) {
	f := newBrain2Fixture(t, true)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	f.writeTranscript(t, "Deploy with ANTHROPIC_API_KEY=sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123", "Done.")
	f.idle(t, time.Now().Add(-time.Hour))
	f.s.brain2Tick(context.Background(), time.Now())
	got := f.brain2.waitFor(t, 1)[0].Envelope
	// The real collector ran in the "sandbox" and scrubbed the conversation.
	messages, _ := json.Marshal(got["messages"])
	if got["source"] != "anvil" || got["external_id"] != "sess-1" || strings.Contains(string(messages), "sk-ant-api03") || !strings.Contains(string(messages), "REDACTED") {
		t.Fatalf("envelope = %v", got)
	}
	f.s.brain2BeforeStop(context.Background(), f.session)
	time.Sleep(200 * time.Millisecond)

	// Nowhere the sandbox can see, and nowhere in the logs or settings.
	_ = filepath.Walk(filepath.Dir(f.session.WorkspacePath), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if data, _ := os.ReadFile(path); bytes.Contains(data, []byte(brain2TestToken)) {
				t.Errorf("the token is in %s", path)
			}
		}
		return nil
	})
	if data, _ := os.ReadFile(f.transcript); bytes.Contains(data, []byte(brain2TestToken)) {
		t.Error("the token is in the transcript")
	}
	f.mu.Lock()
	for _, call := range f.calls {
		if strings.Contains(strings.Join(call, " "), brain2TestToken) {
			t.Errorf("the token went to the sandbox: %q", call)
		}
	}
	f.mu.Unlock()
	logMu.Lock()
	logs := f.logs.String()
	logMu.Unlock()
	if strings.Contains(logs, brain2TestToken) {
		t.Error("the token is in the logs")
	}
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/brain2", nil))
	if strings.Contains(w.Body.String(), brain2TestToken) || !strings.Contains(w.Body.String(), `"tokenSet":true`) {
		t.Errorf("GET /brain2 = %s", w.Body.String())
	}
	stored, _ := json.Marshal(f.s.brain2().settings[""])
	if bytes.Contains(stored, []byte(brain2TestToken)) || !bytes.Contains(stored, []byte(`"token":"v1:`)) {
		t.Errorf("stored = %s", stored)
	}
}

func TestBrain2Settings(t *testing.T) {
	f := newBrain2Fixture(t, false)
	for body, want := range map[string]int{`{"url":"ftp://x"}`: 400, `{"token":"short"}`: 400, `{"leaveOut":["not a repo"]}`: 400, `{`: 400} {
		w := httptest.NewRecorder()
		f.s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/brain2", strings.NewReader(body)))
		if w.Code != want {
			t.Errorf("%s = %d %s", body, w.Code, w.Body.String())
		}
	}
	// Changing the address keeps the token.
	if response := f.configure(t, `{"url":"https://brain2.example.test/ingest/"}`); !response.TokenSet || response.URL != "https://brain2.example.test/ingest" {
		t.Fatalf("response = %+v", response)
	}
	f.s.connections.box = nil
	w := httptest.NewRecorder()
	f.s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/brain2", strings.NewReader(`{"token":"`+brain2TestToken+`"}`)))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a master key = %d", w.Code)
	}
}

func TestBrain2KeepsNothingForStoppedWorkspaces(t *testing.T) {
	f := newBrain2Fixture(t, false)
	f.idle(t, time.Now().Add(-time.Hour))
	f.s.brain2Tick(context.Background(), time.Now())
	f.brain2.waitFor(t, 1)
	f.s.updateSession("w1", func(session *Session) { session.Status = "stopped" })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		f.s.brain2Tick(context.Background(), time.Now())
		b := f.s.brain2()
		b.mu.Lock()
		left := len(b.handled) + len(b.agents)
		b.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d entries kept for a stopped workspace", left)
		}
	}
}

func TestBrain2SendsAgainToANewAddress(t *testing.T) {
	f := newBrain2Fixture(t, false)
	f.s.brain2BeforeStop(context.Background(), f.session)
	f.brain2.waitFor(t, 1)
	f.lastWhen(t, func(last *Brain2Delivery) bool { return last.Status == "archived" })
	// The same session to the same Brain2 isn't sent again, to a new one it is.
	f.s.brain2BeforeStop(context.Background(), f.session)
	if time.Sleep(100 * time.Millisecond); len(f.brain2.requests()) != 1 {
		t.Fatal("an unchanged session was sent again")
	}
	f.configure(t, `{"url":"`+f.brain2.server.URL+`/ingest/"}`)
	if len(f.brain2.requests()) != 1 {
		t.Fatal("saving the same address should change nothing")
	}
	f.configure(t, `{"token":"`+brain2TestToken+`2"}`)
	f.s.brain2BeforeStop(context.Background(), f.session)
	f.brain2.waitFor(t, 2)
}

func TestBrain2RemovesALeftoverTaskEnvelope(t *testing.T) {
	repo := t.TempDir()
	path := filepath.Join(repo, ".git", "anvil-brain2.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ReportTaskBrain2(context.Background(), repo)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("a transcript copy was left in .git")
	}
}

// A secret cut in half by the length limits is still removed.
func TestBrain2CollectorScrubsBeforeCutting(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeBrain2Collector(workspace); err != nil {
		t.Fatal(err)
	}
	key := "sk-ant-api03-" + strings.Repeat("Ab1", 20)
	command := strings.Repeat("x", 290) + " " + key
	result := strings.Repeat("y", 1990) + " " + key
	lines := []map[string]any{
		{"type": "user", "uuid": "u1", "sessionId": "s1", "cwd": "/w", "timestamp": "2026-12-22T10:00:00Z", "message": map[string]any{"role": "user", "content": "Run it"}},
		{"type": "assistant", "uuid": "a1", "sessionId": "s1", "timestamp": "2026-12-22T10:00:01Z", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{"command": command}}}}},
		{"type": "user", "uuid": "u2", "sessionId": "s1", "timestamp": "2026-12-22T10:00:02Z", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": result}}}},
	}
	var transcript bytes.Buffer
	for _, line := range lines {
		data, _ := json.Marshal(line)
		transcript.Write(append(data, '\n'))
	}
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	if err := os.WriteFile(path, transcript.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("python3", filepath.Join(workspace, ".git", "anvil-terminal", brain2Collector), "--source", "anvil", "--print", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(output, []byte("sk-ant-a")) || !bytes.Contains(output, []byte(`"anthropic-key": 2`)) {
		t.Fatalf("output = %s", output)
	}
}

// A key that crosses the end of the title is removed before the title is cut.
func TestBrain2TitleIsScrubbedBeforeItIsCut(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	line, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "sessionId": "s1", "cwd": "/w", "timestamp": "2026-12-22T10:00:00Z",
		"message": map[string]any{"role": "user", "content": strings.Repeat("x", 60) + " sk-ant-api03-" + strings.Repeat("Ab1", 20)}})
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	if err := os.WriteFile(path, append(line, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command("python3", "-B", filepath.Join("agentstate", "brain2-collect.py"), "--source", "anvil", "--print", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(output, []byte("sk-ant")) || !bytes.Contains(output, []byte("REDACTED")) {
		t.Fatalf("output = %s", output)
	}
}

func TestScrubRemovesCommonSecrets(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	scrub := func(texts []string) []string {
		input, _ := json.Marshal(texts)
		command := exec.Command("python3", "-B", "-c", "import json,sys; sys.path.insert(0,'agentstate'); import scrub; json.dump([scrub.scrub(t) for t in json.load(sys.stdin)], sys.stdout)")
		command.Stdin = bytes.NewReader(input)
		output, err := command.Output()
		var out []string
		if err != nil || json.Unmarshal(output, &out) != nil {
			t.Fatalf("%v: %s", err, output)
		}
		return out
	}
	hex := strings.Repeat("0123456789abcdef", 3)[:40]
	secrets := map[string]string{ // text → what must be gone
		"Authorization: token " + hex:               hex,
		`-H "Authorization: token ` + hex + `"`:     hex,
		`{"Authorization": "token ` + hex + `"}`:    hex,
		"git clone https://" + hex + "@host.test/x": hex,
		"https://" + hex + ":@host.test/x":          hex,
		"https://user:pw@host.test/x":               "pw@",
		`password: "Xy9;kLm2pQr8zz"`:                "kLm2",
		`password = 'it has (odd) "chars"'`:         "odd",
		`{\"password\": \"hunter2hunter2\"}`:        "hunter2",
		`{\\\"api_key\\\": \\\"hunter2hunter2\\\"}`: "hunter2",
		`{"password": "a\"b;hunter2hunter2"}`:       "hunter2",
		"DB_PASS=hunter2hunter2":                    "hunter2",
		`SMTP_PASS="hunter2 hunter2"`:               "hunter2",
		"GITEA_TOKEN=abc12345678":                   "abc12345678",
	}
	secrets[`PGPASSWORD=ab\$cdEf12\!ghij psql`] = "ghij"
	secrets[`DB_PASSWORD=hunter2secret\!tail99`] = "tail99"
	secrets[`DB_PASSWORD=hunter2\\\\tail99`] = "tail99"
	secrets[`{"command":"DB_PASSWORD=hunter2secret\nmake"}`] = "hunter2"
	secrets[strings.Repeat("long_", 60)+"password=hunter2hunter2"] = "hunter2"
	secrets["password_"+strings.Repeat("x", 100)+"=hunter2hunter2"] = "hunter2"
	texts := []string{}
	for text := range secrets {
		texts = append(texts, text)
	}
	for i, got := range scrub(texts) {
		if strings.Contains(got, secrets[texts[i]]) || !strings.Contains(got, "REDACTED") {
			t.Errorf("%s\n became %s", texts[i], got)
		}
	}
	same := []string{"ssh://git@git.example.test/o/r.git", "https://example.test/a@b", "https://git@example.test/x", "bypass=something1", "--- PASS: TestSomething1 (0.00s)", `token = os.environ["TOKEN_1"]`, "the token expires in 5 minutes", `password: ""`, `Type the password:\nplease wait`}
	for i, got := range scrub(same) {
		if got != same[i] {
			t.Errorf("%s\n became %s", same[i], got)
		}
	}
	// The rest of the text stays.
	if got := scrub([]string{`{\"command\": \"DB_PASSWORD=hunter2hunter2\", \"cwd\": \"/w\"}`})[0]; got != `{\"command\": \"DB_PASSWORD=[REDACTED:assigned-secret]\", \"cwd\": \"/w\"}` {
		t.Errorf("got %s", got)
	}
	if got := scrub([]string{`{"password": "hunter2hunter2", "user": "me"}`})[0]; got != `{"password": "[REDACTED:assigned-secret]", "user": "me"}` {
		t.Errorf("got %s", got)
	}
}

// Tool results are scrubbed in full, so none may take much longer than its
// length asks for: the collector has a time limit.
func TestScrubIsFastOnLongText(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	script := `import sys; sys.path.insert(0, 'agentstate'); import scrub
for part in ('a.', 'my_password_field-', '\\', 'password', 'password=', 'token="', 'token=\\"', "secret: 'x ", 'a://', 'password' + ' ' * 50):
    scrub.scrub(part * (100000 // len(part)))
`
	if output, err := exec.CommandContext(ctx, "python3", "-B", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}

// A send that finishes after the settings changed counts only for the
// Brain2 it went to.
func TestBrain2SentIsPerBrain2(t *testing.T) {
	f := newBrain2Fixture(t, false)
	f.s.brain2BeforeStop(context.Background(), f.session)
	f.brain2.waitFor(t, 1)
	f.lastWhen(t, func(last *Brain2Delivery) bool { return last.Status == "archived" })
	// As if the change landed while that send was on its way: the hashes
	// are not cleared.
	sealed, err := f.s.connections.box.Seal(brain2TestToken+"-new", "brain2:")
	if err != nil {
		t.Fatal(err)
	}
	f.s.brain2Record("", func(settings *Brain2Settings) { settings.Token = sealed })
	f.s.brain2BeforeStop(context.Background(), f.session)
	if got := f.brain2.waitFor(t, 2); got[1].Auth != "Bearer "+brain2TestToken+"-new" {
		t.Fatalf("auth = %q", got[1].Auth)
	}
}
