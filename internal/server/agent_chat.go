package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"anvil/internal/integrations"
)

// Agent chat: talking to the OpenCode server of an agent-chat (opencode-web)
// workspace directly, for the MCP tools and integrations. Callers check that
// the person may use the session first.

var openCodeAPIClient = &http.Client{Transport: openCodeProxyTransport(), Timeout: 30 * time.Second}

type openCodeConversation struct {
	ID        string `json:"id"`
	Directory string `json:"directory"`
	Time      struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
	} `json:"time"`
}

type openCodeMessage struct {
	Info struct {
		Role string `json:"role"`
		// Finish is why the step ended; "tool-calls" means the turn goes on.
		Finish string `json:"finish"`
		Time   struct {
			Created   int64 `json:"created"`
			Completed int64 `json:"completed"`
		} `json:"time"`
	} `json:"info"`
	Parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
		Tool string `json:"tool"`
	} `json:"parts"`
}

// chatSession returns a running agent-chat session.
func (s *Server) chatSession(sessionID string) (*Session, error) {
	session := s.sessionSnapshot(sessionID)
	if session == nil || session.Status == "deleted" {
		return nil, fmt.Errorf("session %s not found", sessionID)
	}
	if session.Mode != "opencode-web" || session.Status != "running" || session.Sandbox == nil || session.Sandbox.WebURL == "" {
		return nil, fmt.Errorf("session %s is not a running OpenCode chat session (status %s, mode %s)", sessionID, session.Status, session.Mode)
	}
	return session, nil
}

// openCodeCall sends one request to the session's OpenCode server, scoped to
// the workspace's directory, and decodes the reply into out when given.
func (s *Server) openCodeCall(ctx context.Context, session *Session, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	endpoint := strings.TrimRight(session.Sandbox.WebURL, "/") + path + "?directory=" + url.QueryEscape(session.WorkspacePath)
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	s.touchSession(session.ID)
	resp, err := openCodeAPIClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("status 404: %s: %w", strings.TrimSpace(string(data)), integrations.ErrNotFound)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// latestConversation returns the workspace's most recent conversation,
// creating one when there is none and create is set.
func (s *Server) latestConversation(ctx context.Context, sessionID string, create bool) (string, error) {
	session, err := s.chatSession(sessionID)
	if err != nil {
		return "", err
	}
	var conversations []openCodeConversation
	if err := s.openCodeCall(ctx, session, http.MethodGet, "/session", nil, &conversations); err != nil {
		return "", fmt.Errorf("list conversations: %w", err)
	}
	var latest *openCodeConversation
	for i := range conversations {
		c := &conversations[i]
		if c.Directory != session.WorkspacePath {
			continue
		}
		if latest == nil || max(c.Time.Updated, c.Time.Created) > max(latest.Time.Updated, latest.Time.Created) {
			latest = c
		}
	}
	if latest != nil {
		return latest.ID, nil
	}
	if !create {
		return "", fmt.Errorf("session %s has no conversation yet", sessionID)
	}
	return s.newConversation(ctx, sessionID, "")
}

func (s *Server) newConversation(ctx context.Context, sessionID, title string) (string, error) {
	session, err := s.chatSession(sessionID)
	if err != nil {
		return "", err
	}
	body := map[string]any{}
	if title != "" {
		body["title"] = title
	}
	var created openCodeConversation
	if err := s.openCodeCall(ctx, session, http.MethodPost, "/session", body, &created); err != nil {
		return "", fmt.Errorf("create conversation: %w", err)
	}
	if created.ID == "" {
		return "", fmt.Errorf("create conversation: OpenCode returned no id")
	}
	return created.ID, nil
}

// sendAgentMessage starts the agent on text without waiting for its reply.
// An empty model uses the session's model.
func (s *Server) sendAgentMessage(ctx context.Context, sessionID, conversationID, text, model string) error {
	session, err := s.chatSession(sessionID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(model) == "" {
		model = session.Model
	}
	body := map[string]any{"parts": []map[string]string{{"type": "text", "text": text}}}
	if provider, id, ok := strings.Cut(model, "/"); ok && provider != "" && id != "" {
		body["model"] = map[string]string{"providerID": provider, "modelID": id}
	}
	if err := s.openCodeCall(ctx, session, http.MethodPost, "/session/"+url.PathEscape(conversationID)+"/prompt_async", body, nil); err != nil {
		return fmt.Errorf("send message: %w", err)
	}
	return nil
}

func (s *Server) agentMessages(ctx context.Context, sessionID, conversationID string) ([]openCodeMessage, error) {
	session, err := s.chatSession(sessionID)
	if err != nil {
		return nil, err
	}
	var messages []openCodeMessage
	if err := s.openCodeCall(ctx, session, http.MethodGet, "/session/"+url.PathEscape(conversationID)+"/message", nil, &messages); err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	return messages, nil
}

func (s *Server) abortAgent(ctx context.Context, sessionID, conversationID string) error {
	session, err := s.chatSession(sessionID)
	if err != nil {
		return err
	}
	if err := s.openCodeCall(ctx, session, http.MethodPost, "/session/"+url.PathEscape(conversationID)+"/abort", nil, nil); err != nil {
		return fmt.Errorf("stop agent: %w", err)
	}
	return nil
}

// messageText joins a message's text parts.
func messageText(message openCodeMessage) string {
	var texts []string
	for _, part := range message.Parts {
		if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
			texts = append(texts, strings.TrimSpace(part.Text))
		}
	}
	return strings.Join(texts, "\n\n")
}

// lastAssistantReply returns the latest assistant message's text, and
// whether that message has finished.
func lastAssistantReply(messages []openCodeMessage) (string, bool) {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Info.Role != "assistant" {
			continue
		}
		if text := messageText(messages[i]); text != "" {
			return text, messages[i].Info.Time.Completed > 0
		}
	}
	return "", false
}

// turnFinished reports whether the agent's turn has ended: the last message
// is a completed assistant step that didn't stop to call tools.
func turnFinished(messages []openCodeMessage) bool {
	if len(messages) == 0 {
		return false
	}
	last := messages[len(messages)-1]
	return last.Info.Role == "assistant" && last.Info.Time.Completed > 0 && last.Info.Finish != "tool-calls"
}

type openCodeEvent struct {
	Type       string          `json:"type"`
	Properties json.RawMessage `json:"properties"`
}

type openCodeEventProperties struct {
	SessionID string `json:"sessionID"`
	Status    *struct {
		Type string `json:"type"`
	} `json:"status"`
	Error *struct {
		Name string `json:"name"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	} `json:"error"`
	Part *struct {
		SessionID string `json:"sessionID"`
	} `json:"part"`
	Info *struct {
		SessionID string `json:"sessionID"`
	} `json:"info"`
}

// conversationID is the conversation an event belongs to, wherever OpenCode puts it.
func (p openCodeEventProperties) conversationID() string {
	switch {
	case p.SessionID != "":
		return p.SessionID
	case p.Part != nil && p.Part.SessionID != "":
		return p.Part.SessionID
	case p.Info != nil:
		return p.Info.SessionID
	}
	return ""
}

// agentEvent turns an OpenCode event into a busy, idle or error event for
// the conversation; ok is false for anything else.
func agentEvent(event openCodeEvent, conversationID string) (integrations.AgentEvent, bool, bool) {
	var props openCodeEventProperties
	_ = json.Unmarshal(event.Properties, &props)
	ours := props.conversationID() == conversationID
	if !ours {
		return integrations.AgentEvent{}, false, false
	}
	switch event.Type {
	case "session.idle":
		return integrations.AgentEvent{Type: integrations.EventIdle}, true, true
	case "session.status":
		if props.Status == nil {
			return integrations.AgentEvent{}, false, true
		}
		if props.Status.Type == "idle" {
			return integrations.AgentEvent{Type: integrations.EventIdle}, true, true
		}
		return integrations.AgentEvent{Type: integrations.EventBusy}, true, true
	case "session.error":
		text := "The agent stopped with an error."
		if props.Error != nil {
			switch {
			case props.Error.Data.Message != "":
				text = props.Error.Data.Message
			case props.Error.Name == "MessageAbortedError":
				text = "The agent was stopped."
			case props.Error.Name != "":
				text = props.Error.Name
			}
		}
		return integrations.AgentEvent{Type: integrations.EventError, Text: text}, true, true
	}
	return integrations.AgentEvent{}, false, true
}

// agentEvents streams the conversation's busy, idle and error events. It
// reconnects when the stream drops, and closes the channel when ctx ends or
// the workspace is no longer running. The conversation's own events count as
// workspace use, so a working agent keeps its sandbox awake.
func (s *Server) agentEvents(ctx context.Context, sessionID, conversationID string) (<-chan integrations.AgentEvent, error) {
	if _, err := s.chatSession(sessionID); err != nil {
		return nil, err
	}
	events := make(chan integrations.AgentEvent, 16)
	go func() {
		defer close(events)
		send := func(event integrations.AgentEvent) bool {
			select {
			case events <- event:
				return true
			case <-ctx.Done():
				return false
			}
		}
		reconnected := false
		for ctx.Err() == nil {
			session, err := s.chatSession(sessionID)
			if err != nil {
				return
			}
			if reconnected {
				// Events sent while disconnected are lost; a finished reply means idle.
				if messages, err := s.agentMessages(ctx, sessionID, conversationID); err == nil {
					if turnFinished(messages) && !send(integrations.AgentEvent{Type: integrations.EventIdle}) {
						return
					}
				}
			}
			s.streamOpenCodeEvents(ctx, session, func(event openCodeEvent) bool {
				converted, ok, ours := agentEvent(event, conversationID)
				if ours {
					s.touchSession(sessionID)
				}
				return !ok || send(converted)
			})
			reconnected = true
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()
	return events, nil
}

// streamOpenCodeEvents reads the session's /event stream until it ends, ctx
// ends or handle returns false.
func (s *Server) streamOpenCodeEvents(ctx context.Context, session *Session, handle func(openCodeEvent) bool) {
	endpoint := strings.TrimRight(session.Sandbox.WebURL, "/") + "/event?directory=" + url.QueryEscape(session.WorkspacePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := (&http.Client{Transport: openCodeProxyTransport()}).Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 8<<20)
	var data strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data:") {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			continue
		}
		if line != "" || data.Len() == 0 {
			continue
		}
		var event openCodeEvent
		err := json.Unmarshal([]byte(data.String()), &event)
		data.Reset()
		if err == nil && !handle(event) {
			return
		}
	}
}
