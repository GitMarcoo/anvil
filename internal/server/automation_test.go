package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"anvil/internal/config"
)

func request(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func TestTaskLabelsAndOutput(t *testing.T) {
	executor := func(ctx context.Context, cfg config.RunConfig, _ *slog.Logger) error {
		if !cfg.ReturnOutput {
			t.Error("the run was not asked for its output")
		}
		ReportTaskResult(ctx, TaskResult{Status: "no_changes", Output: `{"verdict":"approve"}`})
		return nil
	}
	s := New(executor, nil)
	w := request(t, s, http.MethodPost, "/tasks", `{"repo":"https://git.example.test/o/r.git","task":"look","returnOutput":true,"labels":{"smith/review":"42"}}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d: %s", w.Code, w.Body)
	}
	var task Task
	_ = json.Unmarshal(w.Body.Bytes(), &task)
	for deadline := time.Now().Add(5 * time.Second); s.taskSnapshot(task.ID).Status != "completed"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the task did not finish")
		}
	}
	_ = json.Unmarshal(request(t, s, http.MethodGet, "/tasks/"+task.ID, "").Body.Bytes(), &task)
	if task.Output != `{"verdict":"approve"}` || task.Labels["smith/review"] != "42" {
		t.Fatalf("task = %+v", task)
	}
	for query, want := range map[string]int{"": 1, "?label=smith/review": 1, "?label=smith/review=42": 1, "?label=smith/review=4": 0, "?label=smith/review&label=other": 0} {
		var list struct{ Tasks []Task }
		_ = json.Unmarshal(request(t, s, http.MethodGet, "/tasks"+query, "").Body.Bytes(), &list)
		if len(list.Tasks) != want {
			t.Errorf("GET /tasks%s returned %d tasks, want %d", query, len(list.Tasks), want)
		}
		if want == 1 && list.Tasks[0].Output != "" {
			t.Error("the list carries the output")
		}
	}
	if w := request(t, s, http.MethodGet, "/tasks?label=%20", ""); w.Code != http.StatusBadRequest {
		t.Errorf("an invalid filter = %d, want 400", w.Code)
	}
	if w := request(t, s, http.MethodPost, "/tasks", `{"repo":"https://git.example.test/o/r.git","task":"x","labels":{"no spaces":"x"}}`); w.Code != http.StatusBadRequest {
		t.Errorf("an invalid label = %d, want 400", w.Code)
	}
}

func TestTaskOnPullRequest(t *testing.T) {
	pull := testPull{Number: 7, URL: "https://git.example.test/o/r/pulls/7", State: "open"}
	pull.HeadRef.Ref, pull.BaseRef.Ref = "feature/login", "main"
	pull.HeadRef.Repo.FullName, pull.BaseRef.Repo.FullName = "o/r", "o/r"
	defaultBranch := "main"
	forgejo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/pulls/7"):
			_ = json.NewEncoder(w).Encode(pull)
		case strings.HasSuffix(r.URL.Path, "/repos/o/r"):
			_ = json.NewEncoder(w).Encode(map[string]string{"default_branch": defaultBranch})
		default:
			http.NotFound(w, r)
		}
	}))
	defer forgejo.Close()
	t.Setenv("ANVIL_FORGEJO_URL", forgejo.URL)
	t.Setenv("ANVIL_FORGEJO_TOKEN", "token")
	runs := make(chan config.RunConfig, 1)
	s := New(func(_ context.Context, cfg config.RunConfig, _ *slog.Logger) error { runs <- cfg; return nil }, nil)
	submit := func(extra string) (int, string) {
		w := request(t, s, http.MethodPost, "/tasks", `{"repo":"https://git.example.test/o/r.git","task":"x"`+extra+`}`)
		return w.Code, w.Body.String()
	}

	if code, body := submit(`,"pullRequest":7`); code != http.StatusAccepted {
		t.Fatalf("read only: %d %s", code, body)
	}
	if cfg := <-runs; cfg.ContinueBranch != "feature/login" || cfg.BaseBranch != "main" || cfg.AllowPushBranch != "" {
		t.Fatalf("read only run = %+v", cfg)
	}
	if code, body := submit(`,"pullRequest":7,"createPR":true`); code != http.StatusAccepted {
		t.Fatalf("push: %d %s", code, body)
	}
	if cfg := <-runs; cfg.AllowPushBranch != "feature/login" || cfg.ExistingPullRequestURL != pull.URL {
		t.Fatalf("push run = %+v", cfg)
	}
	// Naming a branch yourself never allows pushing to it.
	if code, body := submit(`,"continueBranch":"feature/login","createPR":true,"allowPushBranch":"feature/login"`); code != http.StatusAccepted {
		t.Fatalf("own branch: %d %s", code, body)
	}
	if cfg := <-runs; cfg.AllowPushBranch != "" {
		t.Fatalf("a request allowed pushing to %q", cfg.AllowPushBranch)
	}

	if code, _ := submit(`,"pullRequest":8`); code != http.StatusNotFound {
		t.Errorf("unknown pull request = %d, want 404", code)
	}
	if code, _ := submit(`,"pullRequest":7,"continueBranch":"other"`); code != http.StatusBadRequest {
		t.Errorf("two branches = %d, want 400", code)
	}
	defaultBranch = "feature/login"
	if code, _ := submit(`,"pullRequest":7,"createPR":true`); code != http.StatusForbidden {
		t.Errorf("pushing to the default branch = %d, want 403", code)
	}
	defaultBranch = "trunk"
	pull.HeadRef.Ref = "main"
	if code, _ := submit(`,"pullRequest":7,"createPR":true`); code != http.StatusForbidden {
		t.Errorf("pushing to a protected branch = %d, want 403", code)
	}
	pull.HeadRef.Ref, pull.HeadRef.Repo.FullName = "feature/login", "someone/r"
	if code, _ := submit(`,"pullRequest":7`); code != http.StatusConflict {
		t.Errorf("a fork = %d, want 409", code)
	}
	pull.HeadRef.Repo.FullName, pull.State = "o/r", "closed"
	if code, _ := submit(`,"pullRequest":7`); code != http.StatusConflict {
		t.Errorf("a closed pull request = %d, want 409", code)
	}
}

// eventReader reads GET /events as user, who is nil without accounts.
func eventReader(t *testing.T, s *Server, query, lastID string, user *User, scopes ...string) (next func() Event, stop func()) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), tokenScopesKey{}, scopes)
		s.eventsHandler(w, r.WithContext(withUser(ctx, user)))
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/events"+query, nil)
	req.Header.Set("Last-Event-ID", lastID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(resp.Body)
	return func() Event {
			t.Helper()
			for lines.Scan() {
				if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
					var event Event
					if err := json.Unmarshal([]byte(data), &event); err != nil {
						t.Fatal(err)
					}
					return event
				}
			}
			t.Fatal("the stream ended")
			return Event{}
		}, func() {
			cancel()
			_ = resp.Body.Close()
			server.Close()
		}
}

func TestEventsStreamAndResume(t *testing.T) {
	s := New(nil, nil)
	next, stop := eventReader(t, s, "", "", nil)
	ready := next()
	if ready.Type != "ready" || ready.ID == "" {
		t.Fatalf("first event = %+v", ready)
	}
	s.setSession(&Session{ID: "a", Status: "creating", Labels: map[string]string{"smith": "1"}})
	s.updateSession("a", func(session *Session) { session.Status = "running" })
	s.updateSession("a", func(session *Session) { session.Title = "not an event" })
	s.updateSession("a", func(session *Session) { session.addPullRequest("https://git.example.test/o/r/pulls/7") })
	s.setTask(&Task{ID: "t", Status: "queued"})
	s.emitTaskEvent("t", "task.queued", "queued", "queued", "Task accepted", nil)
	created := next()
	if created.Type != "session.created" || created.Session == nil || created.Session.SessionID != "a" {
		t.Fatalf("created = %+v", created)
	}
	if event := next(); event.Type != "session.status" || event.Session.Status != "running" {
		t.Fatalf("status = %+v", event)
	}
	if event := next(); event.Type != "session.pull_request" || event.Session.PullRequestURL == "" {
		t.Fatalf("pull request = %+v", event)
	}
	if event := next(); event.Type != "task.queued" || event.Task == nil || event.Task.TaskID != "t" {
		t.Fatalf("task = %+v", event)
	}
	stop()

	// Coming back continues after the last event seen.
	next, stop = eventReader(t, s, "?label=smith", created.ID, nil)
	if first, second := next(), next(); first.Type != "ready" || second.Session == nil || second.Session.Status != "running" {
		t.Fatalf("resumed with %+v, %+v", first, second)
	}
	stop()
	// An id from before a restart, or one no longer kept, says so.
	for _, old := range []string{"old-3", "nonsense"} {
		next, stop = eventReader(t, s, "", old, nil)
		if event := next(); event.Type != "reset" {
			t.Fatalf("resuming from %q = %+v", old, event)
		}
		stop()
	}
	for range eventLogSize + 1 {
		s.events.publish(Event{Type: "x"})
	}
	if _, _, known := s.events.position(created.ID); known {
		t.Fatal("an event that is no longer kept can be resumed from")
	}
	if events, _, missed, _ := s.events.next(1); !missed || len(events) != 0 {
		t.Fatalf("a slow reader missed = %v with %d events", missed, len(events))
	}
}

func TestEventsShowOnlyWhatTheReaderMaySee(t *testing.T) {
	s := memberServer(t, nil, nil)
	member := &User{ID: "m1", Role: RoleMember}
	next, stop := eventReader(t, s, "", "", member, ScopeTasks)
	defer stop()
	next()
	s.setTask(&Task{ID: "theirs", OwnerID: "m2", Status: "queued"})
	s.emitTaskEvent("theirs", "task.queued", "queued", "queued", "", nil)
	s.setSession(&Session{ID: "a", OwnerID: "m1", Status: "running"})
	s.setTask(&Task{ID: "mine", OwnerID: "m1", Status: "queued"})
	s.emitTaskEvent("mine", "task.queued", "queued", "queued", "", nil)
	if event := next(); event.Task == nil || event.Task.TaskID != "mine" {
		t.Fatalf("a member with a tasks token first saw %+v", event)
	}
}

func TestAgentStateEvents(t *testing.T) {
	hub := &eventHub{}
	working := agentActivity{State: "working"}
	if hub.agentChanged("k", agentActivity{State: "not-started"}) {
		t.Error("an agent that never started is news")
	}
	if !hub.agentChanged("k", working) || hub.agentChanged("k", working) {
		t.Error("starting to work must be news once")
	}
	if !hub.agentChanged("k", agentActivity{State: "waiting", WaitingFor: "question"}) || !hub.agentChanged("k", agentActivity{State: "waiting", WaitingFor: "permission"}) {
		t.Error("waiting for something else must be news")
	}
	if !hub.agentChanged("k", agentActivity{State: "not-started"}) || len(hub.agentStates) != 0 {
		t.Error("a stopped agent must be news and forgotten")
	}
}

func TestTokenScopes(t *testing.T) {
	for _, test := range []struct {
		scopes string
		method string
		path   string
		want   bool
	}{
		{"", "DELETE", "/sessions/a", true},
		{"tasks", "POST", "/tasks", true},
		{"tasks", "GET", "/tasks/a/events", true},
		{"tasks", "GET", "/events", true},
		{"tasks", "GET", "/sessions", false},
		{"tasks", "POST", "/sessions", false},
		{"read", "GET", "/sessions/a", true},
		{"read", "GET", "/tasks/a", true},
		{"read", "POST", "/tasks", false},
		{"read", "POST", "/sessions/a/agent/messages", false},
		{"sessions", "POST", "/sessions/a/agent/messages", true},
		{"sessions", "DELETE", "/sessions/a", false},
		{"sessions", "GET", "/sessions/a/editor", false},
		{"sessions", "GET", "/terminal/a", false},
		{"sessions", "GET", "/opencode/a/x", false},
		{"sessions tasks read", "POST", "/me/tokens", false},
		{"sessions tasks read", "GET", "/me/connections", false},
		{"sessions tasks read", "GET", "/settings", false},
		{"sessions tasks read", "POST", "/anvil/mcp", false},
		{"sessions tasks read", "POST", "/auth/app-session", false},
		{"sessions tasks read", "GET", "/admin/users", false},
		{"from-a-newer-version", "GET", "/tasks", false},
	} {
		if got := scopesAllow(strings.Fields(test.scopes), httptest.NewRequest(test.method, test.path, nil)); got != test.want {
			t.Errorf("scopes %q, %s %s = %v, want %v", test.scopes, test.method, test.path, got, test.want)
		}
	}
	// Every listed route must be one the API has.
	routes, err := os.ReadFile("routes.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range slices.Concat(scopeAnyRoutes, scopeRoutes[ScopeRead], scopeRoutes[ScopeTasks], scopeRoutes[ScopeSessions]) {
		if !strings.Contains(string(routes), `"`+route+`"`) {
			t.Errorf("%s is not a route", route)
		}
	}
}

func TestAgentMessageIsDeliveredAndAnswered(t *testing.T) {
	settle := agentReplySettle
	agentReplySettle = 0
	defer func() { agentReplySettle = settle }()

	s := monitoringTestServer()
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sent := make(chan string, 1)
	openCode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/session" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode([]map[string]string{{"id": "c1", "directory": workspace}})
		case r.URL.Path == "/session/c1/prompt_async":
			var body struct{ Parts []struct{ Text string } }
			_ = json.NewDecoder(r.Body).Decode(&body)
			sent <- body.Parts[0].Text
		default:
			http.NotFound(w, r)
		}
	}))
	defer openCode.Close()
	s.sessions["web"] = &Session{ID: "web", Status: "running", Mode: "opencode-web", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-web", WebURL: openCode.URL}}

	w := request(t, s, http.MethodPost, "/sessions/web/agent/messages", `{"text":"Is this right?","reply":true}`)
	var message AgentMessage
	_ = json.Unmarshal(w.Body.Bytes(), &message)
	if w.Code != http.StatusAccepted || message.Status != "sending" {
		t.Fatalf("%d: %s", w.Code, w.Body)
	}
	replyFile := agentReplyPath(workspace, message.ID)
	select {
	case text := <-sent:
		if !strings.HasPrefix(text, "Is this right?") || !strings.Contains(text, replyFile) {
			t.Fatalf("the agent got %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the message was not sent")
	}
	read := func(status string) AgentMessage {
		t.Helper()
		var got AgentMessage
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			got = AgentMessage{}
			_ = json.Unmarshal(request(t, s, http.MethodGet, "/sessions/web/agent/messages/"+message.ID, "").Body.Bytes(), &got)
			if got.Status == status {
				return got
			}
		}
		t.Fatalf("message = %+v, want status %s", got, status)
		return got
	}
	read("sent")
	if err := os.WriteFile(replyFile, []byte("Yes.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := read("replied"); got.Reply != "Yes." {
		t.Fatalf("reply = %+v", got)
	}
	// The reply is still there after a restart, which forgets the message.
	s.agentMessageLog.messages = nil
	if got := read("replied"); got.Reply != "Yes." || got.CreatedAt.IsZero() {
		t.Fatalf("reply after a restart = %+v", got)
	}
	// A reply that can't be read makes the message fail, and says why.
	if err := os.WriteFile(replyFile, bytes.Repeat([]byte("x"), agentReplyLimit+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, http.MethodGet, "/sessions/web/agent/messages/"+message.ID, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"failed"`) || !strings.Contains(w.Body.String(), "can't be read") || strings.Contains(w.Body.String(), "0001-01-01") {
		t.Fatalf("a reply that is too large = %d %s", w.Code, w.Body)
	}
	if w := request(t, s, http.MethodPost, "/sessions/web/agent/messages", `{"text":"hi","thread":"nope"}`); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "thread not found") {
		t.Fatalf("an unknown thread = %d %s", w.Code, w.Body)
	}

	for path, want := range map[string]int{"/sessions/web/agent/messages/20260101-000000-abcdef01": 404, "/sessions/web/agent/messages/..%2Fconfig": 404, "/sessions/none/agent/messages/" + message.ID: 404} {
		if w := request(t, s, http.MethodGet, path, ""); w.Code != want {
			t.Errorf("GET %s = %d, want %d", path, w.Code, want)
		}
	}
	// A reply that is a link out of the workspace is never followed.
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, []byte("secret"), 0o600)
	_ = os.Remove(replyFile)
	if err := os.Symlink(secret, replyFile); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, http.MethodGet, "/sessions/web/agent/messages/"+message.ID, ""); strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("followed a link: %s", w.Body)
	}
}

func TestAgentMessageSaysWhyItFailed(t *testing.T) {
	s := monitoringTestServer()
	s.sessions["codex"] = &Session{ID: "codex", Status: "running", Mode: "terminal", Agent: "codex", WorkspacePath: t.TempDir(), Sandbox: &Sandbox{Name: "anvil-codex"}}
	if w := request(t, s, http.MethodPost, "/sessions/codex/agent/messages", `{"text":"hello"}`); w.Code != http.StatusConflict {
		t.Fatalf("messaging Codex = %d, want 409", w.Code)
	}
	s.sessions["broken"] = &Session{ID: "broken", Status: "failed", Error: "no space left", Mode: "terminal", Agent: "claude", WorkspacePath: t.TempDir()}
	var message AgentMessage
	_ = json.Unmarshal(request(t, s, http.MethodPost, "/sessions/broken/agent/messages", `{"text":"hello"}`).Body.Bytes(), &message)
	for deadline := time.Now().Add(5 * time.Second); message.Status == "sending"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("still sending")
		}
		_ = json.Unmarshal(request(t, s, http.MethodGet, "/sessions/broken/agent/messages/"+message.ID, "").Body.Bytes(), &message)
	}
	if message.Status != "failed" || !strings.Contains(message.Error, "no space left") {
		t.Fatalf("message = %+v", message)
	}
}

// The first reader only hears about agents that change after it connects,
// and agents nobody watched are seeded again for the next one.
func TestAgentEventsStartFromNow(t *testing.T) {
	check := agentStateCheck
	agentStateCheck = 20 * time.Millisecond
	defer func() { agentStateCheck = check }()
	s := New(nil, nil)
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := agentStatePath(workspace, "agent")
	setState := func(text string) {
		t.Helper()
		if err := os.WriteFile(state, []byte(text+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setState("idle")
	s.sessions["w"] = &Session{ID: "w", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspace}
	s.terminals = map[string]*terminalProcess{terminalKey("w", false): {statePath: state, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}

	next, stop := eventReader(t, s, "", "", nil)
	if ready := next(); ready.Type != "ready" {
		t.Fatalf("first = %+v", ready)
	}
	setState("waiting question")
	if event := next(); event.Type != "session.agent" || event.Session.AgentState != "waiting" {
		t.Fatalf("the first agent event should be the change, got %+v", event)
	}
	stop()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		s.events.mu.Lock()
		readers := s.events.readers
		s.events.mu.Unlock()
		if readers == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d readers left", readers)
		}
	}
	// Nobody watched the agent meanwhile: a new first reader starts from
	// what it is now, not from what the last one saw.
	setState("idle")
	next, stop = eventReader(t, s, "", "", nil)
	defer stop()
	next()
	setState("waiting permission")
	if event := next(); event.Type != "session.agent" || event.Session.AgentWaitingFor != "permission" {
		t.Fatalf("after coming back = %+v", event)
	}
}

// Readers that come and go at once never run two watchers.
func TestEventReadersComingAndGoing(t *testing.T) {
	hub := &eventHub{}
	var mu sync.Mutex
	running, most := 0, 0
	watch := func(stop <-chan struct{}) {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		<-stop
		time.Sleep(time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
	}
	for range 50 {
		remove := hub.addReader(func() {}, watch)
		remove()
	}
	hub.addReader(func() {}, watch)()
	time.Sleep(20 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if most != 1 {
		t.Fatalf("%d watchers ran at once", most)
	}
}

func TestAgentStatesOfGoneAgentsAreForgotten(t *testing.T) {
	hub := &eventHub{}
	hub.agentChanged("gone", agentActivity{State: "idle"})
	hub.agentChanged("here", agentActivity{State: "idle"})
	hub.forgetAgentsExcept(map[string]bool{"here": true})
	if _, gone := hub.agentStates["gone"]; gone || len(hub.agentStates) != 1 {
		t.Fatalf("states = %+v", hub.agentStates)
	}
}

// A task can't send the server's token to an address of its own.
func TestTaskCannotSendTheServersTokenElsewhere(t *testing.T) {
	t.Setenv("ANVIL_FORGEJO_URL", "https://git.example.test")
	t.Setenv("ANVIL_FORGEJO_TOKEN", "server-token")
	runs := make(chan config.RunConfig, 1)
	s := New(func(_ context.Context, cfg config.RunConfig, _ *slog.Logger) error { runs <- cfg; return nil }, nil)
	w := request(t, s, http.MethodPost, "/tasks", `{"repo":"https://git.example.test/o/r.git","task":"x","createPR":true,"forgejoURL":"https://evil.example.test"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	w = request(t, s, http.MethodPost, "/tasks", `{"repo":"https://git.example.test/o/r.git","task":"x","forgejoURL":"https://evil.example.test"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if cfg := <-runs; cfg.ForgejoToken != "" {
		t.Fatal("the run got the server's token for another address")
	}
}

func TestUnconfirmedMessageIsNotFailed(t *testing.T) {
	var log agentMessageLog
	log.add(AgentMessage{ID: "a", CreatedAt: time.Now()})
	log.finish("a", errDeliveryUnconfirmed)
	if message, _ := log.get("a"); message.Status != "unconfirmed" || message.Error == "" {
		t.Fatalf("message = %+v", message)
	}
}
