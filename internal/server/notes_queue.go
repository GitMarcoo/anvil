package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"anvil/internal/safefs"
)

// errNoteChanged leaves a note that changed meanwhile as it is.
var errNoteChanged = errors.New("the note changed meanwhile")

// reopenQueuedNotes puts notes back to open that still wait in a stopped
// agent's queue: Claude Code takes messages while it works, but forgets those
// it didn't get to when it ends. Its conversation file has the queue. A note
// typed just before the stop may not be in there at all.
//
// started is when the agent started (see agentStartedAt): a restarted agent
// continues the same conversation, but not the queue in it.
func (s *Server) reopenQueuedNotes(ctx context.Context, session *Session, threadID, kind string, started time.Time) {
	s.reopenNotes(s.queuedNotes(ctx, session, threadID, kind, started))
}

// queuedNotes are the notes reopenQueuedNotes puts back.
func (s *Server) queuedNotes(ctx context.Context, session *Session, threadID, kind string, started time.Time) []*Note {
	if started.IsZero() {
		return nil // started by an older Anvil; nothing to go by
	}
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
		return nil
	}
	transcript := readTranscriptRecord(transcriptRecordPath(session.WorkspacePath, kind))
	if transcript == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	output, err := s.codexRunner()(ctx, "exec", sandboxNameFor(session), "--", "sh", "-c",
		`grep -a -e '"type":"queue-operation"' -e 'I noted ' `+terminalShellQuote(transcript)+` | tail -n 500`)
	if err != nil {
		s.logger.Info("read the agent's queue", "session_id", session.ID, "agent", kind, "error", err)
		return nil
	}
	queue, seen := pendingMessages(output, started)
	var unread []*Note
	for _, note := range given {
		has := func(message string) bool { return messageHasNote(message, note) }
		// Older ones can be missing because the conversation was cleared.
		lost := time.Since(note.Sent.At) < time.Minute && !slices.ContainsFunc(seen, has)
		if lost || slices.ContainsFunc(queue, has) {
			unread = append(unread, note)
		}
	}
	return unread
}

// reopenNotes puts notes an agent never got to back to open, unless they
// changed since they were looked up.
func (s *Server) reopenNotes(notes []*Note) {
	for _, note := range notes {
		_, _ = s.changeNote(note.ID, func(current *Note) error {
			if current.Status != "sent" || current.Sent == nil || !current.Sent.At.Equal(note.Sent.At) {
				return errNoteChanged
			}
			current.Status, current.Sent.Error = "open", "the agent was stopped before it got to this note; give it again"
			return nil
		})
	}
}

// messageHasNote recognizes a note in a message from notesMessage, which
// sendToAgent cleaned with pasteText.
func messageHasNote(message string, note *Note) bool {
	if note.Screenshot && strings.Contains(message, note.ID+".png") {
		return true
	}
	comment := note.Comment
	if note.Sent != nil && note.Sent.Comment != nil {
		comment = *note.Sent.Comment
	}
	comment = pasteText(strings.ReplaceAll(comment, "\n", "\n   "))
	return strings.TrimSpace(comment) != "" && strings.Contains(message, ". "+comment+"\n")
}

// agentStartedAt is when the agent's start script ran, or zero if unknown.
func agentStartedAt(workspacePath, kind string) time.Time {
	_, info, err := safefs.ReadGitFileInfo(agentPIDPath(workspacePath, kind), 64)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// reopenUnreadNotes does it for all agents of a workspace that is about to
// stop, while its sandbox still answers.
func (s *Server) reopenUnreadNotes(session *Session) {
	s.reopenNotes(s.unreadNotes(session))
}

// unreadNotes are the notes waiting in the queues of a workspace's agents.
func (s *Server) unreadNotes(session *Session) []*Note {
	if session.Status != "running" || session.Sandbox == nil || session.WorkspacePath == "" {
		return nil
	}
	// Not the request's: a closed browser tab shouldn't lose notes.
	ctx := context.Background()
	unread := s.queuedNotes(ctx, session, "", "agent", agentStartedAt(session.WorkspacePath, "agent"))
	for _, thread := range session.Threads {
		kind := threadAgentKind(thread.ID)
		unread = append(unread, s.queuedNotes(ctx, session, thread.ID, kind, agentStartedAt(session.WorkspacePath, kind))...)
	}
	return unread
}

// pendingMessages replays the queue operations in a Claude Code conversation
// file from started on, and returns what was never taken out, and every
// message it saw.
func pendingMessages(lines []byte, started time.Time) (queue, seen []string) {
	take := func(message string) {
		message = strings.TrimSpace(message)
		if i := slices.IndexFunc(queue, func(queued string) bool { return strings.TrimSpace(queued) == message }); i >= 0 {
			queue = slices.Delete(queue, i, i+1)
		}
	}
	for _, line := range strings.Split(string(lines), "\n") {
		start := strings.Index(line, "{")
		if start < 0 {
			continue
		}
		var entry struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
			Operation string    `json:"operation"`
			Content   string    `json:"content"`
			Message   struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.NewDecoder(strings.NewReader(line[start:])).Decode(&entry) != nil || entry.Timestamp.Before(started) {
			continue
		}
		if entry.Type == "user" {
			before := len(seen)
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
			// Read, whichever one the dequeue before it was taken for.
			for _, message := range seen[before:] {
				if message != "" { // a tool result, for one, has no text
					take(message)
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
			// It doesn't say which: messages go before notifications.
			i := slices.IndexFunc(queue, func(message string) bool {
				return !strings.HasPrefix(strings.TrimSpace(message), "<task-notification>")
			})
			if i = max(i, 0); i < len(queue) {
				queue = slices.Delete(queue, i, i+1)
			}
		case "remove", "popOne", "popAll": // the last two: back into the input box
			// Messages with a picture have no text here, neither when they
			// are queued nor when they are taken out.
			if entry.Content == "" && !slices.Contains(queue, "") {
				queue = nil
			} else {
				take(entry.Content)
			}
		default:
			queue = nil
		}
	}
	return queue, seen
}
