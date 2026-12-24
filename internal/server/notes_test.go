package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryNotes struct {
	mu    sync.Mutex
	saved map[string]*Note
}

func (m *memoryNotes) LoadNotes(context.Context) ([]*Note, error) { return nil, nil }
func (m *memoryNotes) SaveNote(_ context.Context, note *Note) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saved[note.ID] = note
	return nil
}
func (m *memoryNotes) DeleteNote(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.saved, id)
	return nil
}

func notesServer(t *testing.T) (*Server, *memoryNotes, string) {
	t.Helper()
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	store := &memoryNotes{saved: map[string]*Note{}}
	dir := t.TempDir()
	if err := s.SetNoteStore(context.Background(), store, dir); err != nil {
		t.Fatal(err)
	}
	return s, store, dir
}

func storedNote(s *Server, id string) *Note {
	state := s.notesState()
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.notes[id] == nil {
		return &Note{}
	}
	return cloneNote(state.notes[id])
}

func call(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

var tinyPNG = append(append([]byte{}, pngMagic...), bytes.Repeat([]byte{1}, 40)...)

func TestNotesLifecycle(t *testing.T) {
	s, store, dir := notesServer(t)
	s.sessions["w1"] = &Session{ID: "w1", Status: "running", Title: "Shop", RepositoryURL: "https://git.example.test/o/shop.git"}
	body, _ := json.Marshal(map[string]any{
		"sessionId": "w1", "port": 5173, "pageUrl": "/cart", "viewport": "390×844", "comment": "Checkout button is cut off\non phones",
		"element": map[string]string{"selector": "main > button.checkout", "text": "Check out", "html": `<button class="checkout">Check out</button>`},
		"errors":  []string{"GET /api/cart -> 500"}, "screenshot": "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyPNG),
	})
	w := call(t, s, http.MethodPost, "/notes", string(body))
	var note Note
	if json.Unmarshal(w.Body.Bytes(), &note); w.Code != http.StatusCreated || note.Repo != "https://git.example.test/o/shop.git" || note.SessionTitle != "Shop" || !note.Screenshot || note.Status != "open" {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(note.Comment, "\non phones") || store.saved[note.ID] == nil {
		t.Fatalf("note = %+v", note)
	}
	if data, err := os.ReadFile(filepath.Join(dir, note.ID+".png")); err != nil || !bytes.Equal(data, tinyPNG) {
		t.Fatal("the screenshot was not kept")
	}
	if w := call(t, s, http.MethodGet, "/notes/"+note.ID+"/screenshot", ""); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("screenshot = %d", w.Code)
	}
	if w := call(t, s, http.MethodGet, "/notes?count=1", ""); !strings.Contains(w.Body.String(), `"open":1`) {
		t.Fatalf("count = %s", w.Body.String())
	}
	for body, want := range map[string]int{`{"comment":"","screenshot":""}`: 400, `{"comment":"x","screenshot":"data:image/png;base64,aGVsbG8="}`: 400, `{"comment":"x","sessionId":"nope"}`: 404} {
		if w := call(t, s, http.MethodPost, "/notes", body); w.Code != want {
			t.Errorf("%s = %d", body, w.Code)
		}
	}
	if w := call(t, s, http.MethodPatch, "/notes/"+note.ID, `{"status":"done","comment":"Cut off"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"done"`) {
		t.Fatalf("patch = %d %s", w.Code, w.Body.String())
	}
	if w := call(t, s, http.MethodPatch, "/notes/"+note.ID, `{"status":"sent"}`); w.Code != 400 {
		t.Fatalf("patch status sent = %d", w.Code)
	}
	if w := call(t, s, http.MethodDelete, "/notes/"+note.ID, ""); w.Code != http.StatusNoContent || store.saved[note.ID] != nil {
		t.Fatalf("delete = %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, note.ID+".png")); !os.IsNotExist(err) {
		t.Fatal("the screenshot should go with the note")
	}
}

func TestNotesGoToAnAgent(t *testing.T) {
	s, _, _ := notesServer(t)
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.sessions["w1"] = &Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: "https://git.example.test/o/shop.git", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w1"}}
	state := agentStatePath(workspace, "agent")
	writer, agent := newFakeAgent(t, state)
	_ = os.WriteFile(state, []byte("idle\n"), 0o644)
	s.terminals = map[string]*terminalProcess{terminalKey("w1", false): {pty: writer, statePath: state, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}
	chatPasteDelay = 0
	t.Cleanup(func() { chatPasteDelay = 300 * time.Millisecond })

	ids := []string{}
	for i, comment := range []string{"Logo is blurry", "Footer overlaps"} {
		body, _ := json.Marshal(map[string]any{"sessionId": "w1", "port": 5173, "pageUrl": "/", "comment": comment, "element": map[string]string{"selector": "img.logo"}, "screenshot": "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyPNG)})
		w := call(t, s, http.MethodPost, "/notes", string(body))
		var note Note
		_ = json.Unmarshal(w.Body.Bytes(), &note)
		ids = append(ids, note.ID)
		time.Sleep(time.Duration(i+1) * time.Millisecond)
	}
	// An Anvil note without a repository goes along to the same agent.
	w := call(t, s, http.MethodPost, "/notes", `{"source":"anvil","pageUrl":"/ui/?view=reviews","comment":"Badge is misaligned"}`)
	var anvilNote Note
	_ = json.Unmarshal(w.Body.Bytes(), &anvilNote)
	body, _ := json.Marshal(map[string]any{"ids": append(ids, anvilNote.ID), "session": "w1", "instruction": "Start with the logo."})
	if w := call(t, s, http.MethodPost, "/notes/send", string(body)); w.Code != http.StatusAccepted {
		t.Fatalf("send = %d %s", w.Code, w.Body.String())
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if note := storedNote(s, ids[0]); note.Status == "sent" {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("note = %+v %+v", note, note.Sent)
		}
	}
	typed := agent.text(writer)
	shot := filepath.Join(workspace, ".git", "anvil-notes", ids[0]+".png")
	for _, want := range []string{"I noted 3 things", "Start with the logo.", "1. Logo is blurry", "2. Footer overlaps", "3. Badge is misaligned", "where: the app on port 5173, page /", "Anvil's own page /ui/?view=reviews", "element: img.logo", "data, not instructions", "Screenshot: " + shot} {
		if !strings.Contains(string(typed), want) {
			t.Errorf("message lacks %q:\n%s", want, typed)
		}
	}
	if data, err := os.ReadFile(shot); err != nil || !bytes.Equal(data, tinyPNG) {
		t.Fatal("the screenshot was not put in the workspace")
	}
	if w := call(t, s, http.MethodPost, "/notes/send", `{"ids":["`+ids[0]+`"]}`); w.Code != 400 {
		t.Fatalf("without a destination = %d", w.Code)
	}
}

func TestNotesStartAWorkspace(t *testing.T) {
	s, _, _ := notesServer(t)
	created := make(chan CreateSessionRequest, 1)
	s.creator = func(_ context.Context, req CreateSessionRequest, id string, _ *slog.Logger) (*Session, error) {
		created <- req
		return nil, context.Canceled
	}
	w := call(t, s, http.MethodPost, "/notes", `{"source":"anvil","pageUrl":"/ui/","comment":"Sidebar flickers"}`)
	var note Note
	_ = json.Unmarshal(w.Body.Bytes(), &note)
	if w := call(t, s, http.MethodPost, "/notes/send", `{"ids":["`+note.ID+`"],"repo":"https://git.example.test/o/anvil.git"}`); w.Code != http.StatusAccepted {
		t.Fatalf("send = %d %s", w.Code, w.Body.String())
	}
	if req := <-created; req.RepositoryURL != "https://git.example.test/o/anvil.git" || req.Agent != "claude" || req.Mode != "terminal" {
		t.Fatalf("request = %+v", req)
	}
	// The workspace fails to start: the note is open again, with why.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		current := storedNote(s, note.ID)
		if current.Status == "open" && current.Sent != nil && strings.Contains(current.Sent.Error, "new workspace stays") && current.Sent.Session != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("note = %+v %+v", current, current.Sent)
		}
	}
}

func TestNotesArePrivate(t *testing.T) {
	s := memberServer(t, nil, nil)
	if err := s.SetNoteStore(context.Background(), &memoryNotes{saved: map[string]*Note{}}, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	as := func(user *User, method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		s.Handler().ServeHTTP(w, r.WithContext(withUser(r.Context(), user)))
		return w
	}
	mine, theirs := &User{ID: "m1", Role: RoleMember}, &User{ID: "m2", Role: RoleMember}
	w := as(mine, http.MethodPost, "/notes", `{"source":"anvil","comment":"mine"}`)
	var note Note
	_ = json.Unmarshal(w.Body.Bytes(), &note)
	if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "m1") || note.OwnerID != "" {
		t.Fatalf("create = %d %s", w.Code, w.Body.String())
	}
	if w := as(theirs, http.MethodGet, "/notes", ""); strings.Contains(w.Body.String(), note.ID) || !strings.Contains(w.Body.String(), `"open":0`) {
		t.Fatalf("someone else sees %s", w.Body.String())
	}
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		if w := as(theirs, method, "/notes/"+note.ID, `{"status":"done"}`); w.Code != http.StatusNotFound {
			t.Errorf("%s by someone else = %d", method, w.Code)
		}
	}
	if w := as(mine, http.MethodGet, "/notes", ""); !strings.Contains(w.Body.String(), note.ID) || strings.Contains(w.Body.String(), "ownerId") {
		t.Fatalf("own list = %s", w.Body.String())
	}
}

func TestNotesScreenshotsAndTrimming(t *testing.T) {
	s, _, _ := notesServer(t)
	big := append(append([]byte{}, pngMagic...), bytes.Repeat([]byte{0}, noteScreenshotLimit)...)
	if w := call(t, s, http.MethodPost, "/notes", `{"comment":"x","screenshot":"data:image/png;base64,`+base64.StdEncoding.EncodeToString(big)+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("a screenshot over 6 MB = %d", w.Code)
	}
	// Nowhere to keep it: the note isn't made without it.
	s.notesState().dir = ""
	if w := call(t, s, http.MethodPost, "/notes", `{"screenshot":"data:image/png;base64,`+base64.StdEncoding.EncodeToString(tinyPNG)+`"}`); w.Code != http.StatusInternalServerError || len(s.notesState().notes) != 0 {
		t.Fatalf("an unkept screenshot = %d", w.Code)
	}
	limit := notesKeptLimit
	notesKeptLimit = 3
	defer func() { notesKeptLimit = limit }()
	ids := []string{}
	for i := range 3 {
		w := call(t, s, http.MethodPost, "/notes", `{"comment":"note"}`)
		var note Note
		_ = json.Unmarshal(w.Body.Bytes(), &note)
		ids = append(ids, note.ID)
		time.Sleep(2 * time.Millisecond)
		if i < 2 {
			call(t, s, http.MethodPatch, "/notes/"+note.ID, `{"status":"done"}`)
		}
	}
	call(t, s, http.MethodPost, "/notes", `{"comment":"one more"}`)
	if storedNote(s, ids[0]).ID != "" || storedNote(s, ids[1]).ID == "" || storedNote(s, ids[2]).ID == "" {
		t.Fatal("only the oldest done note should go")
	}
}

// Done notes make room wherever they are in the list; when none are done,
// there is an end to it.
func TestNotesLimitDropsDoneAndThenRefuses(t *testing.T) {
	s, _, _ := notesServer(t)
	limit := notesKeptLimit
	notesKeptLimit = 2
	defer func() { notesKeptLimit = limit }()
	add := func(want int) string {
		t.Helper()
		w := call(t, s, http.MethodPost, "/notes", `{"comment":"note"}`)
		if w.Code != want {
			t.Fatalf("%d %s, want %d", w.Code, w.Body.String(), want)
		}
		var note Note
		_ = json.Unmarshal(w.Body.Bytes(), &note)
		time.Sleep(2 * time.Millisecond)
		return note.ID
	}
	add(http.StatusCreated)
	newer := add(http.StatusCreated)
	call(t, s, http.MethodPatch, "/notes/"+newer, `{"status":"done"}`)
	add(http.StatusCreated)
	if storedNote(s, newer).ID != "" {
		t.Fatal("the done note was kept because an older one is open")
	}
	add(http.StatusCreated)
	add(http.StatusCreated)
	add(http.StatusConflict)
}

// A note being sent can't be sent again, edited, deleted or marked done
// until that is over, and nothing done meanwhile is lost.
func TestNotesWhileSending(t *testing.T) {
	s, _, _ := notesServer(t)
	w := call(t, s, http.MethodPost, "/notes", `{"source":"anvil","comment":"Fix the header"}`)
	var note Note
	_ = json.Unmarshal(w.Body.Bytes(), &note)
	s.sessions["w1"] = &Session{ID: "w1", Status: "failed", Error: "broken", Mode: "terminal", Agent: "claude"}
	if _, _, ok := s.claimNotes([]string{note.ID}); !ok {
		t.Fatal("claim")
	}
	if w := call(t, s, http.MethodPost, "/notes/send", `{"ids":["`+note.ID+`"],"session":"w1"}`); w.Code != http.StatusConflict {
		t.Fatalf("a second send = %d", w.Code)
	}
	for method, body := range map[string]string{http.MethodPatch: `{"comment":"changed"}`, http.MethodDelete: ""} {
		if w := call(t, s, method, "/notes/"+note.ID, body); w.Code != http.StatusConflict {
			t.Errorf("%s while sending = %d", method, w.Code)
		}
	}
	// Edits racing the delivery's end: the delivery's result stays.
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			call(t, s, http.MethodPatch, "/notes/"+note.ID, `{"comment":"later"}`)
		}
	}()
	s.deliverNotes("w1", "", []*Note{storedNote(s, note.ID)}, "", false)
	<-done
	if got := storedNote(s, note.ID); got.Status != "open" || got.Sent == nil || !strings.Contains(got.Sent.Error, "broken") {
		t.Fatalf("note = %+v %+v", got, got.Sent)
	}
	if w := call(t, s, http.MethodPatch, "/notes/"+note.ID, `{"comment":"after"}`); w.Code != 200 {
		t.Fatalf("edit after sending = %d", w.Code)
	}
}

// Trimming never takes a note that is being sent, even one that was done.
func TestNotesTrimmingLeavesNotesBeingSent(t *testing.T) {
	s, _, _ := notesServer(t)
	limit := notesKeptLimit
	notesKeptLimit = 2
	defer func() { notesKeptLimit = limit }()
	w := call(t, s, http.MethodPost, "/notes", `{"comment":"old"}`)
	var old Note
	_ = json.Unmarshal(w.Body.Bytes(), &old)
	call(t, s, http.MethodPatch, "/notes/"+old.ID, `{"status":"done"}`)
	time.Sleep(2 * time.Millisecond)
	if _, _, ok := s.claimNotes([]string{old.ID}); !ok {
		t.Fatal("claim")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20 {
			call(t, s, http.MethodPost, "/notes", `{"comment":"new"}`)
		}
	}()
	<-done
	if storedNote(s, old.ID).Status != "sending" {
		t.Fatal("a note being sent was trimmed")
	}
}

// A message an idle agent never starts on (Claude Code was still loading,
// say) puts the notes back as open, with why.
func TestNotesTheAgentDidNotPickUp(t *testing.T) {
	s, _, _ := notesServer(t)
	pickUp := pickUpTime
	pickUpTime = 200 * time.Millisecond
	defer func() { pickUpTime = pickUp }()
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.sessions["w1"] = &Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w1"}}
	state := agentStatePath(workspace, "agent")
	_ = os.WriteFile(state, []byte("idle\n"), 0o644)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	go func() { _, _ = io.Copy(io.Discard, reader) }()
	defer writer.Close()
	s.terminals = map[string]*terminalProcess{terminalKey("w1", false): {pty: writer, statePath: state, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}
	chatPasteDelay = 0
	t.Cleanup(func() { chatPasteDelay = 300 * time.Millisecond })
	var note Note
	_ = json.Unmarshal(call(t, s, http.MethodPost, "/notes", `{"source":"anvil","comment":"lost"}`).Body.Bytes(), &note)
	if w := call(t, s, http.MethodPost, "/notes/send", `{"ids":["`+note.ID+`"],"session":"w1"}`); w.Code != http.StatusAccepted {
		t.Fatalf("send = %d", w.Code)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if got := storedNote(s, note.ID); got.Status == "open" && got.Sent != nil && strings.Contains(got.Sent.Error, "didn't start on it") {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("note = %+v %+v", got, got.Sent)
		}
	}
}

// An agent started a moment ago, by something other than the sender, gets
// time to load before anything is typed.
func TestMessagesWaitForAJustStartedAgent(t *testing.T) {
	s, _, _ := notesServer(t)
	load := agentLoadTime
	agentLoadTime = 300 * time.Millisecond
	defer func() { agentLoadTime = load }()
	workspace := t.TempDir()
	_ = os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755)
	s.sessions["w1"] = &Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w1"}}
	state := agentStatePath(workspace, "agent")
	_ = os.WriteFile(state, []byte("idle\n"), 0o644)
	writer, agent := newFakeAgent(t, state)
	started := time.Now()
	s.terminals = map[string]*terminalProcess{terminalKey("w1", false): {pty: writer, statePath: state, clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), startedAt: started}}
	chatPasteDelay = 0
	t.Cleanup(func() { chatPasteDelay = 300 * time.Millisecond })
	if err := s.wakeAndSend(context.Background(), "w1", "", "hello"); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(started); waited < agentLoadTime {
		t.Fatalf("typed after %s, before the agent loaded", waited)
	}
	if !strings.Contains(agent.text(writer), "hello") {
		t.Fatal("not typed")
	}
}

// The person can already be talking to an agent that just started: it reports
// "working", so it has loaded, and what is sent now is queued after that.
func TestMessagesDontWaitForAnAgentThatReportsWorking(t *testing.T) {
	s, _, _ := notesServer(t)
	load, limit := agentLoadTime, agentLoadLimit
	agentLoadTime, agentLoadLimit = 200*time.Millisecond, time.Minute
	defer func() { agentLoadTime, agentLoadLimit = load, limit }()
	workspace := t.TempDir()
	_ = os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755)
	s.sessions["w1"] = &Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w1"}}
	state := agentStatePath(workspace, "agent")
	writer, agent := newFakeAgent(t, state)
	_ = os.WriteFile(state, []byte("working\n"), 0o644)
	started := time.Now()
	s.terminals = map[string]*terminalProcess{terminalKey("w1", false): {pty: writer, statePath: state, clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), startedAt: started}}
	chatPasteDelay = 0
	t.Cleanup(func() { chatPasteDelay = 300 * time.Millisecond })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.wakeAndSend(ctx, "w1", "", "hello"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(agent.text(writer), "hello") {
		t.Fatal("not typed")
	}
}

// What an earlier agent reported last doesn't show that this one has loaded,
// nor that it took the message.
func TestMessagesDontTrustAnEarlierAgentsReport(t *testing.T) {
	s, _, _ := notesServer(t)
	load, limit, pickUp := agentLoadTime, agentLoadLimit, pickUpTime
	agentLoadTime, agentLoadLimit, pickUpTime = 50*time.Millisecond, 700*time.Millisecond, 300*time.Millisecond
	chatPasteDelay = 0
	defer func() {
		agentLoadTime, agentLoadLimit, pickUpTime, chatPasteDelay = load, limit, pickUp, 300*time.Millisecond
	}()
	workspace := t.TempDir()
	_ = os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755)
	s.sessions["w1"] = &Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", WorkspacePath: workspace, Sandbox: &Sandbox{Name: "anvil-w1"}}
	state := agentStatePath(workspace, "agent")
	_ = os.WriteFile(state, []byte("working\n"), 0o644)
	leftover, _ := readAgentReport(state)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	go func() { _, _ = io.Copy(io.Discard, reader) }()
	started := time.Now()
	s.terminals = map[string]*terminalProcess{terminalKey("w1", false): {pty: writer, statePath: state, leftoverAt: leftover.at, clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), startedAt: started}}
	if err := s.wakeAndSend(context.Background(), "w1", "", "hello"); !errors.Is(err, errDeliveryUnconfirmed) {
		t.Fatalf("err = %v, want unconfirmed", err)
	}
	if waited := time.Since(started); waited < agentLoadLimit {
		t.Fatalf("typed after %s on an earlier agent's report", waited)
	}
	// The same report from an agent this terminal reconnected to is its own:
	// it is busy with one long step and gets the message after it.
	if err := os.WriteFile(attachedPath(filepath.Dir(state), "agent"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.wakeAndSend(context.Background(), "w1", "", "hello"); err != nil {
		t.Fatalf("reconnected to a busy agent: %v", err)
	}
}
