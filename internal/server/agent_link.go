package server

import (
	"context"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

// claudeAppSessionsURL lists Remote Control sessions in the Claude app (and on
// claude.ai/code in a browser).
const claudeAppSessionsURL = "https://claude.ai/code"

var claudeSessionURLPattern = regexp.MustCompile(`https://claude\.ai/code/[A-Za-z0-9_-]+(?:\?[^\s"'<>]*)?`)

// claudeRemoteName is the title of a workspace's Remote Control session in the
// Claude app: "Anvil · <workspace>", plus the session name for extra sessions.
func claudeRemoteName(session *Session, thread *Thread) string {
	name := strings.TrimSpace(session.Title)
	if name == "" {
		name = strings.TrimSuffix(path.Base(strings.TrimRight(strings.TrimSpace(session.RepositoryURL), "/")), ".git")
	}
	if name == "" || name == "." || name == "/" {
		name = session.ID
	}
	if thread != nil && strings.TrimSpace(thread.Name) != "" {
		name += " · " + strings.TrimSpace(thread.Name)
	}
	name = strings.Join(strings.Fields(name), " ")
	if runes := []rune(name); len(runes) > 60 {
		name = string(runes[:59]) + "…"
	}
	return "Anvil · " + name
}

// lastClaudeSessionURL finds the most recent claude.ai session link in a
// terminal's text. Claude Code shows it when Remote Control connects or when
// /remote-control is opened; lines wrapped by the terminal are joined first.
func lastClaudeSessionURL(text string) string {
	matches := claudeSessionURLPattern.FindAllString(text, -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.TrimRight(matches[len(matches)-1], ".,;)")
}

type agentLink struct {
	Agent string `json:"agent"`
	// Name is the session's title in the agent's app.
	Name string `json:"name,omitempty"`
	// URL opens this session in the app when Anvil could find its link;
	// ListURL opens the app's session list.
	URL     string `json:"url,omitempty"`
	ListURL string `json:"listUrl,omitempty"`
}

// agentLinkHandler tells the dashboard and the Anvil app where a session can be
// continued: the Claude app for Claude Code (Remote Control), the ChatGPT app
// for Codex (paired with a code, see pairCodexRemote).
func (s *Server) agentLinkHandler(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	agent, kind := session.Agent, "agent"
	var thread *Thread
	if threadID := r.URL.Query().Get("thread"); threadID != "" {
		if validThreadID(threadID) != nil {
			writeError(w, http.StatusBadRequest, "invalid session")
			return
		}
		_, found := s.findThread(session.ID, threadID)
		if found == nil {
			writeError(w, http.StatusNotFound, "session not found")
			return
		}
		thread, kind = found, "agent-"+threadID
		if found.Agent != "" {
			agent = found.Agent
		} else if agent == "" {
			agent = "claude"
		}
	}
	switch agent {
	case "codex":
		writeJSON(w, http.StatusOK, agentLink{Agent: "codex"})
		return
	case "claude":
	default:
		writeError(w, http.StatusConflict, "this session's agent has no app to continue in")
		return
	}
	link := agentLink{Agent: "claude", Name: claudeRemoteName(session, thread), ListURL: claudeAppSessionsURL}
	if session.Status == "running" {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		output, err := s.codexRunner()(ctx, "exec", sandboxNameFor(session), "--", "sh", "-c", "tmux -L anvil capture-pane -p -J -S -5000 -t "+terminalShellQuote(kind)+" 2>/dev/null; true")
		if err == nil {
			link.URL = lastClaudeSessionURL(string(output))
		}
	}
	writeJSON(w, http.StatusOK, link)
}
