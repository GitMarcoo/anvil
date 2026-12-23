package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"time"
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

// stopAgentHandler is POST /sessions/{id}/agent/stop, with an optional
// {"thread": "<session id>"} body. It ends that agent and nothing else: the
// sandbox, the other agents, the files and the conversation stay, and starting
// it again continues where it was.
func (s *Server) stopAgentHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Thread string `json:"thread"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json")
			return
		}
	}
	err := s.stopAgent(r.Context(), r.PathValue("id"), strings.TrimSpace(req.Thread))
	switch {
	case errors.Is(err, errAgentSessionNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errAgentNotRunning), errors.Is(err, errAgentNoTerminal):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeError(w, http.StatusBadGateway, err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "stopped"})
	}
}

func (s *Server) stopAgent(ctx context.Context, id, thread string) error {
	session := s.sessionSnapshot(id)
	if session == nil || session.Status == "deleted" {
		return errAgentSessionNotFound
	}
	if session.Status != "running" || session.Sandbox == nil || session.WorkspacePath == "" {
		return errAgentNotRunning
	}
	key, kind, dir, agent := terminalKey(id, false), "agent", session.WorkspacePath, session.Agent
	if thread != "" {
		if validThreadID(thread) != nil {
			return errAgentSessionNotFound
		}
		_, found := s.findThread(id, thread)
		if found == nil {
			return errAgentSessionNotFound
		}
		key, kind, dir = threadTerminalKey(id, false, thread), threadAgentKind(thread), found.Path
		if found.Agent != "" {
			agent = found.Agent
		}
	} else if session.Mode != "terminal" {
		return errAgentNoTerminal
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	startedAt := agentStartedAt(session.WorkspacePath, kind)
	// Taken before stopping, so an agent that is started meanwhile is left alone.
	s.terminalsMu.Lock()
	process := s.terminals[key]
	s.terminalsMu.Unlock()
	_, err := s.codexRunner()(ctx, "exec", sandboxNameFor(session), "--", "sh", "-c", stopAgentScript(session.WorkspacePath, kind, dir))
	if err != nil {
		return errors.New("could not stop the agent in its sandbox: " + err.Error())
	}
	if process != nil {
		s.terminalsMu.Lock()
		if s.terminals[key] == process {
			delete(s.terminals, key)
		}
		s.terminalsMu.Unlock()
		process.kill()
	}
	s.reopenQueuedNotes(context.WithoutCancel(ctx), session, thread, kind, startedAt)
	if (agent == "claude" || agent == "") && s.brain2Target(session.OwnerID, session.RepositoryURL) != nil {
		go s.brain2Send(context.Background(), session, kind)
	}
	return nil
}

func agentPIDPath(workspacePath, kind string) string {
	return filepath.Join(workspacePath, ".git", "anvil-terminal", kind+".pid")
}

// stopAgentScript ends an agent in its sandbox. Closing Anvil's terminal is
// not enough: without tmux the agent runs on when only the connection to it
// goes. The start script leaves its process id, which the agent takes over; it
// only counts while that process works in the agent's folder, as the file can
// be from before the sandbox restarted. Claude Code agents from before that
// file are found by their settings file.
//
// Only processes that ran at the start are signalled: the agent can be started
// again while the old one is still shutting down.
func stopAgentScript(workspacePath, kind, dir string) string {
	// [.] keeps the pattern from matching this script itself.
	settings := filepath.Join(workspacePath, ".git", "anvil-terminal", kind) + "[.]claude"
	return `f=` + terminalShellQuote(agentPIDPath(workspacePath, kind)) + `; old=$(head -c 10 "$f" 2>/dev/null | tr -cd 0-9); p=$old; d=$(cd ` + terminalShellQuote(dir) + ` 2>/dev/null && pwd -P); ` +
		`{ [ -n "$p" ] && [ "$p" -gt 1 ] && [ "$(readlink "/proc/$p/cwd" 2>/dev/null)" = "$d" ]; } || p=; ` +
		`all="$p $(pgrep -f -- ` + terminalShellQuote(settings) + ` 2>/dev/null | tr '\n' ' ')"; ` +
		`tmux -L anvil kill-session -t ` + tmuxSession(kind) + ` 2>/dev/null; ` +
		`left() { for q in $all; do kill -0 "$q" 2>/dev/null && return 0; done; return 1; }; ` +
		`for q in $all; do kill "$q" 2>/dev/null; done; ` +
		`for i in 1 2 3 4 5 6 7 8 9 10; do left || break; sleep 0.5; done; ` +
		`for q in $all; do kill -9 "$q" 2>/dev/null; done; ` +
		`if [ "$(head -c 10 "$f" 2>/dev/null | tr -cd 0-9)" = "$old" ]; then rm -f "$f" ` + terminalShellQuote(agentStatePath(workspacePath, kind)) + `; fi; true`
}
