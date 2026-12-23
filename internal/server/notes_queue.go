package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// errNoteChanged leaves a note that changed meanwhile as it is.
var errNoteChanged = errors.New("the note changed meanwhile")

// reopenQueuedNotes puts notes back to open that still wait in a stopped
// agent's queue: Claude Code takes messages while it works, but forgets those
// it didn't get to when it ends. Its conversation file has the queue. A note
// typed just before the stop may not be in there at all.
func (s *Server) reopenQueuedNotes(ctx context.Context, session *Session, threadID, kind string) {
	state := s.notesState()
	var given []*Note
	state.mu.Lock()
	for _, note := range state.notes {
		if note.Status == "sent" && note.Sent != nil && note.Sent.Session == session.ID && note.Sent.Thread == threadID {
			given = append(given, cloneNote(note))
		}
	}
	state.mu.Unlock()
	if len(given) == 0 {
		return
	}
	transcript := readTranscriptRecord(transcriptRecordPath(session.WorkspacePath, kind))
	if transcript == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	output, err := s.codexRunner()(ctx, "exec", sandboxNameFor(session), "--", "sh", "-c",
		`grep -a -e '"type":"queue-operation"' -e 'I noted ' `+terminalShellQuote(transcript)+` | tail -n 500`)
	if err != nil && len(output) > 0 {
		s.logger.Info("read the agent's queue", "session_id", session.ID, "agent", kind, "error", err)
		return
	}
	queue, seen := pendingMessages(output)
	for _, note := range given {
		has := func(message string) bool { return messageHasNote(message, note) }
		// Older ones can be missing because the conversation was cleared.
		lost := time.Since(note.Sent.At) < time.Minute && !slices.ContainsFunc(seen, has)
		if !lost && !slices.ContainsFunc(queue, has) {
			continue
		}
		_, _ = s.changeNote(note.ID, func(current *Note) error {
			if current.Status != "sent" || current.Sent == nil || !current.Sent.At.Equal(note.Sent.At) {
				return errNoteChanged
			}
			current.Status, current.Sent.Error = "open", "the agent was stopped before it got to this note; give it again"
			return nil
		})
	}
}

// messageHasNote recognizes a note in a message from notesMessage.
func messageHasNote(message string, note *Note) bool {
	if note.Screenshot && strings.Contains(message, note.ID+".png") {
		return true
	}
	return note.Comment != "" && strings.Contains(message, ". "+strings.ReplaceAll(note.Comment, "\n", "\n   ")+"\n")
}

// pendingMessages replays the queue operations in a Claude Code conversation
// file and returns what was never taken out, and every message it saw.
func pendingMessages(lines []byte) (queue, seen []string) {
	for _, line := range strings.Split(string(lines), "\n") {
		start := strings.Index(line, "{")
		if start < 0 {
			continue
		}
		var entry struct {
			Type      string `json:"type"`
			Operation string `json:"operation"`
			Content   string `json:"content"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.NewDecoder(strings.NewReader(line[start:])).Decode(&entry) != nil {
			continue
		}
		if entry.Type == "user" {
			var text string
			var blocks []struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(entry.Message.Content, &text) == nil {
				seen = append(seen, text)
			} else if json.Unmarshal(entry.Message.Content, &blocks) == nil {
				for _, block := range blocks {
					seen = append(seen, block.Text)
				}
			}
		}
		if entry.Type != "queue-operation" {
			continue
		}
		switch entry.Operation {
		case "enqueue":
			queue, seen = append(queue, entry.Content), append(seen, entry.Content)
		case "dequeue":
			if len(queue) > 0 {
				queue = queue[1:]
			}
		case "remove":
			if i := slices.Index(queue, entry.Content); i >= 0 {
				queue = slices.Delete(queue, i, i+1)
			}
		default: // such as taking all of them back into the input box
			queue = nil
		}
	}
	return queue, seen
}
