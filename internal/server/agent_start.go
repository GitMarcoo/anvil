package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// Starting an agent without a browser: the Anvil app (and the API) can start a
// workspace's agent, or one of its extra sessions, so it begins working and
// can be followed from the Claude or ChatGPT app without anyone opening the
// terminal in the dashboard. The agent runs in the same tmux session the
// dashboard's terminal attaches to.

var (
	errAgentSessionNotFound = errors.New("session not found")
	errAgentNotRunning      = errors.New("the workspace is not running; start it first")
	errAgentNoTerminal      = errors.New("this workspace has no agent terminal (OpenCode web workspaces start their agent with the workspace)")
)

// startAgent starts the agent of workspace id, or of its extra session thread
// when thread is not empty. prompt is the Main agent's first message; a
// thread's comes from its Instruction. Starting an agent that already runs is
// not an error.
func (s *Server) startAgent(id, thread, prompt string) error {
	session := s.sessionSnapshot(id)
	if session == nil || session.Status == "deleted" {
		return errAgentSessionNotFound
	}
	if session.Status != "running" || session.Sandbox == nil || session.WorkspacePath == "" {
		return errAgentNotRunning
	}
	var found *Thread
	if thread != "" {
		if validThreadID(thread) != nil {
			return errAgentSessionNotFound
		}
		if _, found = s.findThread(id, thread); found == nil {
			return errAgentSessionNotFound
		}
	} else if session.Mode != "terminal" {
		return errAgentNoTerminal
	}
	_, started, err := s.ensureTerminalProcess(session, id, false, found, prompt)
	if err == nil && started {
		s.touchSession(id)
	}
	return err
}

// startAgentHandler is POST /sessions/{id}/agent/start, with an optional
// {"thread": "<session id>"} body.
func (s *Server) startAgentHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Thread string `json:"thread"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json")
			return
		}
	}
	err := s.startAgent(id, strings.TrimSpace(req.Thread), "")
	switch {
	case errors.Is(err, errAgentSessionNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errAgentNotRunning), errors.Is(err, errAgentNoTerminal):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, "start agent: "+err.Error())
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "started"})
	}
}
