package server

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func queueLine(operation, content string) string {
	line, _ := json.Marshal(map[string]string{"operation": operation, "content": content})
	return `{"type":"queue-operation",` + string(line[1:]) + "\n"
}

func TestPendingMessages(t *testing.T) {
	lines := queueLine("enqueue", "a") + queueLine("enqueue", "b") + queueLine("enqueue", "c") + "noise\n" +
		queueLine("dequeue", "") + queueLine("remove", "c")
	if got, _ := pendingMessages([]byte(lines)); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("pending = %q", got)
	}
}

func TestStopAgentReopensNotesItDidNotRead(t *testing.T) {
	if _, err := exec.LookPath("grep"); err != nil {
		t.Skip("no grep")
	}
	s, workspace := stopTestServer(t)
	_ = s.SetNoteStore(t.Context(), &memoryNotes{saved: map[string]*Note{}}, t.TempDir())
	sent := func(id, comment string) *Note {
		note := &Note{ID: id, Comment: comment, Status: "sent", Sent: &NoteSent{Session: "w1", At: time.Now().UTC()}}
		s.notesState().notes[id] = note
		return note
	}
	typedLate, old := sent("note-late", "typed just before the stop"), sent("note-old", "from before /clear")
	old.Sent.At = old.Sent.At.Add(-time.Hour)
	direct := sent("note-direct", "to an idle agent")
	user, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": notesMessage([]*Note{direct}, nil, "")}})
	read, waiting := sent("note-read", "first"), sent("note-waiting", "second\nwith a line")
	transcript := filepath.Join(t.TempDir(), "projects", "p", "c.jsonl")
	_ = os.MkdirAll(filepath.Dir(transcript), 0o755)
	_ = os.WriteFile(transcript, []byte(string(user)+"\n"+
		queueLine("enqueue", notesMessage([]*Note{read}, nil, ""))+queueLine("dequeue", "")+
		queueLine("enqueue", notesMessage([]*Note{waiting}, nil, ""))), 0o644)
	_ = os.MkdirAll(filepath.Join(workspace, ".git", "anvil-terminal"), 0o755)
	_ = os.WriteFile(transcriptRecordPath(workspace, "agent"), []byte(transcript), 0o644)
	if w := postStop(s, "w1", ""); w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body.String())
	}
	for _, id := range []string{"note-read", "note-direct", old.ID} {
		if got := storedNote(s, id); got.Status != "sent" {
			t.Errorf("%s = %q, want sent", id, got.Status)
		}
	}
	if got := storedNote(s, typedLate.ID); got.Status != "open" {
		t.Errorf("note typed just before the stop = %q", got.Status)
	}
	if got := storedNote(s, "note-waiting"); got.Status != "open" || !strings.Contains(got.Sent.Error, "stopped before") {
		t.Errorf("waiting note = %q %+v", got.Status, got.Sent)
	}
}
