package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type queueTest struct {
	*Server
	t          *testing.T
	workspace  string
	transcript string
}

// newQueueTest is a workspace whose Main agent has a conversation file.
func newQueueTest(t *testing.T) *queueTest {
	s, workspace := stopTestServer(t)
	_ = s.SetNoteStore(t.Context(), &memoryNotes{saved: map[string]*Note{}}, t.TempDir())
	q := &queueTest{Server: s, t: t, workspace: workspace, transcript: filepath.Join(t.TempDir(), "projects", "p", "c.jsonl")}
	_ = os.MkdirAll(filepath.Dir(q.transcript), 0o755)
	_ = os.WriteFile(q.transcript, nil, 0o644)
	_ = os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755)
	_ = os.WriteFile(transcriptRecordPath(workspace, "agent"), []byte(q.transcript), 0o644)
	return q
}

// start is the start script recording its process id at that time.
func (q *queueTest) start(at time.Time) {
	path := agentPIDPath(q.workspace, "agent")
	_ = os.WriteFile(path, []byte("1"), 0o644)
	_ = os.Chtimes(path, at, at)
}

func (q *queueTest) give(id, comment string, at time.Time) *Note {
	note := &Note{ID: id, Comment: comment, Status: "sent", Sent: &NoteSent{Session: "w1", At: at}}
	q.notesState().notes[id] = note
	return note
}

func (q *queueTest) write(lines ...string) {
	file, _ := os.OpenFile(q.transcript, os.O_APPEND|os.O_WRONLY, 0)
	defer file.Close()
	_, _ = file.WriteString(strings.Join(lines, ""))
}

func (q *queueTest) want(status string, ids ...string) {
	q.t.Helper()
	for _, id := range ids {
		if got := storedNote(q.Server, id); got.Status != status {
			q.t.Errorf("%s = %q, want %q (%+v)", id, got.Status, status, got.Sent)
		}
	}
}

func (q *queueTest) stop() {
	q.t.Helper()
	if w := postStop(q.Server, "w1", ""); w.Code != http.StatusOK {
		q.t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
}

func queueTestLine(at time.Time, entry map[string]any) string {
	entry["timestamp"] = at.UTC()
	line, _ := json.Marshal(entry)
	return string(line) + "\n"
}

func queueLine(at time.Time, operation, content string) string {
	return queueTestLine(at, map[string]any{"type": "queue-operation", "operation": operation, "content": content})
}

func userLine(at time.Time, content any) string {
	return queueTestLine(at, map[string]any{"type": "user", "message": map[string]any{"content": content}})
}

func TestPendingMessages(t *testing.T) {
	now := time.Now()
	lines := queueLine(now.Add(-time.Hour), "enqueue", "lost at an earlier stop") +
		queueLine(now, "enqueue", "a") + queueLine(now, "enqueue", "b") + queueLine(now, "enqueue", "c") + "noise\n" +
		queueLine(now, "dequeue", "") + queueLine(now, "remove", "c")
	if got, _ := pendingMessages([]byte(lines), now.Add(-time.Minute)); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("pending = %q", got)
	}
}

func TestPendingMessagesFollowsClaudeCodesQueue(t *testing.T) {
	now := time.Now()
	const notification = "<task-notification>\ndone\n</task-notification>"
	in := func(content string) string { return queueLine(now, "enqueue", content) }
	for name, test := range map[string]struct {
		lines string
		want  []string
	}{
		"a note goes before a notification":     {in(notification) + in("note") + queueLine(now, "dequeue", ""), []string{notification}},
		"what was read isn't waiting":           {in("other") + in("note") + queueLine(now, "dequeue", "") + userLine(now, "\n\nnote"), nil},
		"one taken back leaves the others":      {in("a") + in("b") + queueLine(now, "popOne", "b"), []string{"a"}},
		"all taken back, one entry each":        {in("a") + in("b") + queueLine(now, "popAll", "a") + queueLine(now, "popAll", "b"), nil},
		"all taken back, without their text":    {in("a") + in("b") + queueLine(now, "popAll", ""), nil},
		"one without text leaves the note":      {in("") + in("note") + queueLine(now, "remove", ""), []string{"note"}},
		"a tool result takes nothing":           {in("") + in("note") + userLine(now, []map[string]string{{"type": "tool_result"}}) + queueLine(now, "remove", ""), []string{"note"}},
		"an unknown operation clears the lot":   {in("a") + queueLine(now, "something", "x"), nil},
		"dequeue with only a notification left": {in(notification) + queueLine(now, "dequeue", ""), nil},
	} {
		if got, _ := pendingMessages([]byte(test.lines), now.Add(-time.Minute)); !slices.Equal(got, test.want) {
			t.Errorf("%s: pending = %q, want %q", name, got, test.want)
		}
	}
}

func TestStopAgentReopensNotesItDidNotRead(t *testing.T) {
	q, now := newQueueTest(t), time.Now()
	q.start(now.Add(-2 * time.Hour))
	message := func(note *Note) string { return notesMessage([]*Note{note}, nil, "") }
	q.give("late", "typed just before the stop", now)
	q.give("old", "from before /clear", now.Add(-time.Hour))
	direct, blocks := q.give("direct", "to an idle agent", now), q.give("blocks", "with a picture", now)
	read, waiting := q.give("read", "first", now), q.give("waiting", "second\nwith a line", now.Add(-10*time.Minute))
	q.write(userLine(now, message(direct)), userLine(now, []map[string]string{{"type": "text", "text": message(blocks)}}),
		queueLine(now, "enqueue", message(read)), queueLine(now, "dequeue", ""), queueLine(now, "enqueue", message(waiting)))
	q.stop()
	q.want("sent", "direct", "blocks", "read", "old")
	q.want("open", "late", "waiting")
	if got := storedNote(q.Server, "waiting"); !strings.Contains(got.Sent.Error, "stopped before") {
		t.Errorf("reason = %q", got.Sent.Error)
	}
}

// The agent has the comment from before an edit.
func TestStopAgentRecognizesNotesEditedAfterSending(t *testing.T) {
	q, now := newQueueTest(t), time.Now()
	q.start(now.Add(-2 * time.Hour))
	message := func(note *Note) string { return notesMessage([]*Note{note}, nil, "") }
	read, waiting := q.give("read", "first", now), q.give("waiting", "second", now.Add(-10*time.Minute))
	q.write(userLine(now, message(read)), queueLine(now, "enqueue", message(waiting)))
	for _, id := range []string{"read", "waiting"} {
		for _, comment := range []string{"edited", "edited again"} {
			r := httptest.NewRequest(http.MethodPatch, "/notes/"+id, strings.NewReader(`{"comment":"`+comment+`"}`))
			r.SetPathValue("id", id)
			w := httptest.NewRecorder()
			q.updateNote(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("edit: %d %s", w.Code, w.Body.String())
			}
		}
	}
	q.stop()
	q.want("sent", "read")
	q.want("open", "waiting")
	if got := storedNote(q.Server, "waiting").Comment; got != "edited again" {
		t.Errorf("comment = %q", got)
	}
}

// The agent gets a message without control characters; the note keeps them.
func TestStopAgentRecognizesNotesWithControlCharacters(t *testing.T) {
	for name, comment := range map[string]string{
		"escape":          "esc\x1b[31mred",
		"carriage return": "bad\rcr\nnext",
		"at the end":      "end\n\x1b",
	} {
		t.Run(name, func(t *testing.T) {
			q, now := newQueueTest(t), time.Now()
			q.start(now.Add(-2 * time.Hour))
			message := func(note *Note) string { return pasteText(notesMessage([]*Note{note}, nil, "")) }
			read, waiting := q.give("read", comment, now), q.give("waiting", "second "+comment, now.Add(-10*time.Minute))
			onlyControl := q.give("control", "\x1b", now.Add(-10*time.Minute))
			q.write(userLine(now, message(read)), queueLine(now, "enqueue", message(waiting)))
			q.stop()
			q.want("sent", "read", onlyControl.ID)
			q.want("open", "waiting")
		})
	}
}

// A restarted agent continues the conversation file, with the queue that was
// lost at the stop still in it.
func TestNoteGivenAgainAfterAStopStaysGiven(t *testing.T) {
	q, now := newQueueTest(t), time.Now()
	q.start(now.Add(-time.Hour))
	note := q.give("n", "fix the button", now.Add(-30*time.Minute))
	message := notesMessage([]*Note{note}, nil, "")
	q.write(queueLine(now.Add(-30*time.Minute), "enqueue", message))
	q.stop()
	q.want("open", "n")
	q.start(now.Add(-20 * time.Minute))
	q.give("n", "fix the button", now.Add(-10*time.Minute))
	other := q.give("m", "another", now.Add(-5*time.Minute))
	q.write(userLine(now.Add(-10*time.Minute), message),
		queueLine(now.Add(-5*time.Minute), "enqueue", notesMessage([]*Note{other}, nil, "")), queueLine(now.Add(-4*time.Minute), "dequeue", ""))
	q.stop()
	q.want("sent", "n", "m")
}

func TestUnreadNotesStayWhenTheQueueCannotBeRead(t *testing.T) {
	q := newQueueTest(t)
	q.start(time.Now().Add(-time.Hour))
	q.give("n", "just given", time.Now())
	q.codexCommand = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("no sandbox") }
	q.reopenUnreadNotes(q.sessionSnapshot("w1"))
	q.want("sent", "n")
}

func TestSleepReopensUnreadNotes(t *testing.T) {
	q, now := newQueueTest(t), time.Now()
	q.start(now.Add(-time.Hour))
	note := q.give("n", "waiting", now.Add(-5*time.Minute))
	q.write(queueLine(now.Add(-5*time.Minute), "enqueue", notesMessage([]*Note{note}, nil, "")))
	q.stopper = func(context.Context, *Session, *slog.Logger) error { return nil }
	q.putToSleep(t.Context(), q.sessionSnapshot("w1"), false)
	q.want("open", "n")
}

// A workspace used while its agents' queues are read stays awake, and so its
// agent still gets to the notes.
func TestSleepThatIsCalledOffLeavesNotesGiven(t *testing.T) {
	t.Setenv("ANVIL_IDLE_TIMEOUT", "30m")
	q, now := newQueueTest(t), time.Now()
	q.start(now.Add(-time.Hour))
	note := q.give("n", "waiting", now.Add(-5*time.Minute))
	q.write(queueLine(now.Add(-5*time.Minute), "enqueue", notesMessage([]*Note{note}, nil, "")))
	q.stopper = func(context.Context, *Session, *slog.Logger) error { t.Error("stopped"); return nil }
	q.activity().started = now.Add(-time.Hour)
	read, reads := q.codexCommand, 0
	q.codexCommand = func(ctx context.Context, args ...string) ([]byte, error) {
		reads++
		q.touchSession("w1")
		return read(ctx, args...)
	}
	q.putToSleep(t.Context(), q.sessionSnapshot("w1"), true)
	if reads == 0 {
		t.Fatal("the queue was not read")
	}
	q.want("sent", "n")
}
