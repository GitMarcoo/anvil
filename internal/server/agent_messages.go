package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"anvil/internal/safefs"
	taskpkg "anvil/internal/task"
)

// POST /sessions/{id}/agent/messages sends an agent a message whatever state
// its workspace is in: Anvil wakes the workspace and starts the agent first.
// It works the same for Claude Code and OpenCode chat. With reply set, the
// agent is asked to write its answer to a file, which the message then returns.

const (
	agentReplyLimit   = 256 * 1024
	agentMessagesKept = 24 * time.Hour
)

// AgentMessage is a message to an agent and what became of it.
type AgentMessage struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	Thread    string `json:"thread,omitempty"`
	// Status is sending, sent, replied, unconfirmed (typed, but the agent
	// didn't start on it in time; it may still) or failed.
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	Reply     string    `json:"reply,omitempty"`
	CreatedAt time.Time `json:"createdAt,omitzero"`
}

type agentMessageLog struct {
	mu       sync.Mutex
	messages map[string]*AgentMessage
}

func (l *agentMessageLog) add(message AgentMessage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.messages == nil {
		l.messages = map[string]*AgentMessage{}
	}
	for id, old := range l.messages {
		if time.Since(old.CreatedAt) > agentMessagesKept {
			delete(l.messages, id)
		}
	}
	l.messages[message.ID] = &message
}

func (l *agentMessageLog) finish(id string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	message := l.messages[id]
	if message == nil {
		return
	}
	message.Status = "sent"
	if err != nil {
		message.Status, message.Error = "failed", err.Error()
		if errors.Is(err, errDeliveryUnconfirmed) {
			message.Status = "unconfirmed"
		}
	}
}

func (l *agentMessageLog) get(id string) (AgentMessage, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if message := l.messages[id]; message != nil {
		return *message, true
	}
	return AgentMessage{}, false
}

func agentReplyPath(workspacePath, messageID string) string {
	return filepath.Join(workspacePath, ".git", "anvil-reply-"+messageID)
}

func (s *Server) sendAgentMessageHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Thread string `json:"thread"`
		Text   string `json:"text"`
		Reply  bool   `json:"reply"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*chatInputLimit)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		writeError(w, http.StatusBadRequest, "text is required")
		return
	}
	if len(text) > chatInputLimit {
		writeError(w, http.StatusRequestEntityTooLarge, "the message is too long")
		return
	}
	id := r.PathValue("id")
	thread := strings.TrimSpace(req.Thread)
	session := s.sessionSnapshot(id)
	if session == nil || session.Status == "deleted" {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	reachable := session.Mode == "opencode-web" || (session.Mode == "terminal" && session.Agent == "claude")
	if thread != "" {
		_, found := s.findThread(id, thread)
		if found == nil {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		// As in chatTargetIn: a session without its own agent has the workspace's.
		agent := found.Agent
		if agent == "" {
			agent = session.Agent
		}
		reachable = agent == "claude" || agent == ""
	}
	if !reachable {
		writeError(w, http.StatusConflict, "messages can only be sent to Claude Code and to OpenCode chat workspaces")
		return
	}
	messageID, err := taskpkg.NewID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create message")
		return
	}
	if req.Reply {
		if session.WorkspacePath == "" {
			writeError(w, http.StatusConflict, "the workspace is still being created")
			return
		}
		text += fmt.Sprintf("\n\nWhen you are done, write your answer to this message to the file %s. Nobody reads your reply here.", agentReplyPath(session.WorkspacePath, messageID))
	}
	message := AgentMessage{ID: messageID, SessionID: id, Thread: thread, Status: "sending", CreatedAt: time.Now().UTC()}
	s.agentMessageLog.add(message)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sessionRestoreTimeout+5*time.Minute)
		defer cancel()
		err := s.messageAgent(ctx, id, thread, text)
		if err != nil {
			s.logger.Warn("message agent", "session_id", id, "message_id", messageID, "error", err)
		}
		s.agentMessageLog.finish(messageID, err)
	}()
	writeJSON(w, http.StatusAccepted, message)
}

// messageAgent delivers text to a workspace's agent, waking it if needed.
func (s *Server) messageAgent(ctx context.Context, sessionID, thread, text string) error {
	session := s.sessionSnapshot(sessionID)
	if session == nil {
		return errAgentSessionNotFound
	}
	if session.Mode != "opencode-web" || thread != "" {
		return s.wakeAndSend(ctx, sessionID, thread, text)
	}
	if _, err := s.wakeSession(ctx, sessionID); err != nil {
		return err
	}
	conversation, err := s.latestConversation(ctx, sessionID, true)
	if err != nil {
		return err
	}
	return s.sendAgentMessage(ctx, sessionID, conversation, text, "")
}

func (s *Server) getAgentMessageHandler(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	id := r.PathValue("message")
	if session == nil || session.Status == "deleted" || !taskpkg.ValidID(id) {
		writeError(w, http.StatusNotFound, "message not found")
		return
	}
	message, known := s.agentMessageLog.get(id)
	if known && message.SessionID != session.ID {
		writeError(w, http.StatusNotFound, "message not found")
		return
	}
	reply, written, err := s.readAgentReply(session, id)
	switch {
	case err != nil:
		// A reply that can't be read stays so; say why instead of failing.
		message.ID, message.SessionID, message.Status, message.Error, message.Reply = id, session.ID, "failed", err.Error(), ""
		if !known {
			message.CreatedAt = written
		}
	case reply != "":
		// The file outlives a restart of Anvil, which forgets the message.
		message.ID, message.SessionID, message.Status, message.Error, message.Reply = id, session.ID, "replied", "", reply
		if !known {
			message.CreatedAt = written
		}
	case !known:
		writeError(w, http.StatusNotFound, "message not found; Anvil may have restarted since it was sent")
		return
	}
	writeJSON(w, http.StatusOK, message)
}

// readAgentReply returns the agent's reply and when it was written, or ""
// while there is none yet.
func (s *Server) readAgentReply(session *Session, messageID string) (string, time.Time, error) {
	if session.WorkspacePath == "" {
		return "", time.Time{}, nil
	}
	path := agentReplyPath(session.WorkspacePath, messageID)
	data, info, err := safefs.ReadGitFileInfo(path, agentReplyLimit)
	if err != nil {
		stat, statErr := safefs.Stat(session.WorkspacePath, filepath.Join(".git", filepath.Base(path)))
		if statErr != nil {
			return "", time.Time{}, nil // not written yet
		}
		return "", stat.ModTime().UTC(), errors.New("the agent's reply can't be read: " + err.Error())
	}
	if time.Since(info.ModTime()) < agentReplySettle {
		return "", time.Time{}, nil // may still be being written
	}
	return strings.TrimSpace(string(data)), info.ModTime().UTC(), nil
}

// agentReplySettle is how long a reply must be unchanged before it is read.
var agentReplySettle = 2 * time.Second
