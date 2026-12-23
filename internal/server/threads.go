package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	gitpkg "anvil/internal/git"
	"anvil/internal/safefs"
	"anvil/internal/workspace"
)

// Sessions inside a workspace. The workspace's own checkout is "Main"; every
// other session gets its own git worktree and branch, so several agents can
// work in one sandbox without editing the same files. Worktrees live under
// .git/anvil-sessions/ in the workspace, which the sandbox already mounts and
// which the Main checkout never sees. Internally they are called threads to
// keep them apart from the Session type, which is the workspace.

const maxThreads = 8

type Thread struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Branch         string `json:"branch"`
	Path           string `json:"path"`
	Agent          string `json:"agent,omitempty"`
	Instruction    string `json:"instruction,omitempty"`
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
	// PullRequestURLs are the earlier ones it opened, for reviews of those.
	PullRequestURLs []string  `json:"pullRequestUrls,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	// Computed for responses; see agentActivity.
	State         string `json:"state,omitempty"`
	WaitingFor    string `json:"waitingFor,omitempty"`
	StateReported bool   `json:"stateReported,omitempty"`
	// Subagents are what its subagents are doing, while it works.
	Subagents []string `json:"subagents,omitempty"`
	// WorkingSince and OutputRate (bytes per second) are set while working.
	WorkingSince time.Time `json:"workingSince,omitempty"`
	OutputRate   float64   `json:"outputRate,omitempty"`
}

var threadSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(name string) string {
	slug := strings.Trim(threadSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	return slug
}

func threadsDir(workspacePath string) string {
	return filepath.Join(workspacePath, ".git", "anvil-sessions")
}

// runGit runs git in a workspace or one of its worktrees, without trusting
// the .git directory the sandbox can write to.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return gitpkg.Output(ctx, dir, args...)
}

// decorateThread fills in a thread's computed agent state.
func (s *Server) decorateThread(sessionID string, thread *Thread) {
	activity := s.terminalActivity(threadTerminalKey(sessionID, false, thread.ID))
	thread.State, thread.WaitingFor, thread.StateReported = activity.State, activity.WaitingFor, activity.Reported
	thread.WorkingSince, thread.OutputRate, thread.Subagents = activity.WorkingSince, activity.OutputRate, activity.Subagents
}

// agentActivity is what an agent terminal is doing, for the dashboard.
type agentActivity struct {
	// State is working, waiting (for a person), idle (running) or not-started.
	State string
	// WaitingFor is why it waits: permission, question, error, or startup for
	// a dialog Claude Code shows before its session starts.
	WaitingFor string
	// Reported is set when the agent itself said so. Otherwise the state is a
	// guess from its output: working means some in the last 90 seconds.
	Reported bool
	// WorkingSince is when the current stretch of work began; zero unless working.
	WorkingSince time.Time
	// OutputRate is recent output in bytes per second; zero unless working.
	OutputRate float64
	// Subagents are what its subagents are doing; only while working.
	Subagents []string
}

// terminalActivity reports what the agent terminal under key is doing.
func (s *Server) terminalActivity(key string) agentActivity {
	s.terminalsMu.Lock()
	process := s.terminals[key]
	s.terminalsMu.Unlock()
	if process == nil || process.hasExited() {
		return agentActivity{State: "not-started"}
	}
	report, reported := readAgentReport(process.statePath)
	now := time.Now()
	process.mu.Lock()
	defer process.mu.Unlock()
	if process.startupDialog(report, reported) {
		return agentActivity{State: "waiting", WaitingFor: "startup", Reported: true}
	}
	if reported && report.state == "waiting" && report.at.Equal(process.answered) {
		// Answered, but the agent hasn't said what it does now.
		reported = false
	}
	if reported && report.state != "working" {
		return agentActivity{State: report.state, WaitingFor: report.reason, Reported: true}
	}
	// A working agent keeps its screen moving. One that has gone quiet stopped
	// without saying so, for example when an older version was interrupted.
	if now.Sub(process.lastOutput) >= terminalWorkingWindow {
		return agentActivity{State: "idle"}
	}
	since := process.workingSince
	if reported && report.at.Before(now) {
		since = report.at
	}
	return agentActivity{State: "working", Reported: reported, WorkingSince: since, OutputRate: math.Round(process.outputRate(now)), Subagents: readSubagents(process.statePath)}
}

func threadTerminalKey(sessionID string, shell bool, threadID string) string {
	return terminalKey(sessionID, shell) + ":" + threadID
}

// threadAgentKind names the files and tmux session of a session's agent.
func threadAgentKind(threadID string) string {
	return "agent-" + threadID
}

func (s *Server) findThread(sessionID, threadID string) (*Session, *Thread) {
	session := s.sessionSnapshot(sessionID)
	if session == nil {
		return nil, nil
	}
	for i := range session.Threads {
		if session.Threads[i].ID == threadID {
			return session, &session.Threads[i]
		}
	}
	return session, nil
}

func (s *Server) listThreads(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	threads := make([]Thread, 0, len(session.Threads))
	for _, thread := range session.Threads {
		s.decorateThread(session.ID, &thread)
		threads = append(threads, thread)
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": threads, "limit": maxThreads})
}

func (s *Server) createThread(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "workspace not found")
		return
	}
	if session.WorkspacePath == "" {
		writeError(w, http.StatusConflict, "the workspace has no checkout yet")
		return
	}
	var req struct {
		Name        string `json:"name"`
		BaseBranch  string `json:"baseBranch"`
		Agent       string `json:"agent"`
		Instruction string `json:"instruction"`
		// Start starts the session's agent right away instead of when its
		// terminal is first opened.
		Start bool `json:"start"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	name := strings.Join(strings.Fields(req.Name), " ")
	if name == "" {
		name = firstLine(req.Instruction, 40)
	}
	slug := slugify(name)
	if slug == "" || slug == "main" {
		writeError(w, http.StatusBadRequest, "give the session a short name, such as fix-preview")
		return
	}
	if len(session.Threads) >= maxThreads {
		writeError(w, http.StatusConflict, fmt.Sprintf("a workspace can have at most %d extra sessions; close one first", maxThreads))
		return
	}
	for _, existing := range session.Threads {
		if existing.ID == slug {
			writeError(w, http.StatusConflict, "a session with this name already exists")
			return
		}
	}
	agent := strings.TrimSpace(req.Agent)
	if agent == "" {
		agent = session.Agent
	}
	if agent != "claude" && agent != "opencode" && agent != "gemini" && agent != "codex" {
		agent = "claude"
	}
	ctx := s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL)
	base := strings.TrimSpace(req.BaseBranch)
	if base == "" {
		current, err := runGit(ctx, session.WorkspacePath, "branch", "--show-current")
		if err != nil || strings.TrimSpace(current) == "" {
			current = "HEAD"
		}
		base = strings.TrimSpace(current)
	}
	branch := "anvil/" + slug
	path := filepath.Join(threadsDir(session.WorkspacePath), slug)
	if err := safefs.MkdirGitAll(threadsDir(session.WorkspacePath), 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "create sessions folder")
		return
	}
	s.gitOps.Lock()
	_, err := runGit(ctx, session.WorkspacePath, "worktree", "add", "-b", branch, path, base)
	if err != nil && strings.Contains(err.Error(), "already exists") {
		// The branch exists (for example from a closed session): reuse it.
		_, err = runGit(ctx, session.WorkspacePath, "worktree", "add", path, branch)
	}
	s.gitOps.Unlock()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	thread := Thread{ID: slug, Name: name, Branch: branch, Path: path, Agent: agent, Instruction: strings.TrimSpace(req.Instruction), CreatedAt: time.Now().UTC()}
	s.updateSession(session.ID, func(current *Session) { current.Threads = append(current.Threads, thread) })
	thread.State = "not-started"
	if req.Start {
		if err := s.startAgent(session.ID, thread.ID, ""); err != nil {
			s.logger.Warn("start session agent", "session_id", session.ID, "thread", thread.ID, "error", err)
		} else {
			thread.State = "idle"
		}
	}
	writeJSON(w, http.StatusCreated, thread)
}

func (s *Server) deleteThread(w http.ResponseWriter, r *http.Request) {
	session, thread := s.findThread(r.PathValue("id"), r.PathValue("thread"))
	if thread == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	s.closeThreadTerminals(session.ID, thread.ID)
	s.gitOps.Lock()
	_, err := runGit(r.Context(), session.WorkspacePath, "worktree", "remove", "--force", thread.Path)
	s.gitOps.Unlock()
	if err != nil && !strings.Contains(err.Error(), "is not a working tree") {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.updateSession(session.ID, func(current *Session) {
		kept := current.Threads[:0]
		for _, item := range current.Threads {
			if item.ID != thread.ID {
				kept = append(kept, item)
			}
		}
		current.Threads = kept
	})
	// The branch is kept, so nothing pushed or committed is lost.
	writeJSON(w, http.StatusOK, map[string]string{"branch": thread.Branch})
}

// mergeThread merges a session's branch into the workspace's Main checkout.
func (s *Server) mergeThread(w http.ResponseWriter, r *http.Request) {
	session, thread := s.findThread(r.PathValue("id"), r.PathValue("thread"))
	if thread == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	ctx := r.Context()
	if dirty, _ := runGit(ctx, thread.Path, "status", "--porcelain"); strings.TrimSpace(dirty) != "" {
		writeError(w, http.StatusConflict, "the session has uncommitted changes; ask its agent to commit them first")
		return
	}
	s.gitOps.Lock()
	defer s.gitOps.Unlock()
	out, err := runGit(ctx, session.WorkspacePath, "merge", "--no-edit", thread.Branch)
	if err != nil {
		_, _ = runGit(ctx, session.WorkspacePath, "merge", "--abort")
		message := err.Error()
		if strings.Contains(strings.ToLower(message), "conflict") {
			message = "the changes conflict with Main; nothing was merged. Resolve it in the session (merge Main into its branch) and try again"
		}
		writeError(w, http.StatusConflict, message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"output": strings.TrimSpace(out)})
}

// publishThread pushes a session's branch and opens or updates its pull request.
func (s *Server) publishThread(w http.ResponseWriter, r *http.Request) {
	if s.publisher == nil {
		writeError(w, http.StatusNotImplemented, "publishing is not configured")
		return
	}
	session, thread := s.findThread(r.PathValue("id"), r.PathValue("thread"))
	if thread == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	var req PublishSessionRequest
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json")
			return
		}
	}
	view := cloneSession(session)
	view.WorkspacePath, view.PublishBranch, view.PullRequestURL = thread.Path, thread.Branch, thread.PullRequestURL
	if req.CommitMessage == "" {
		req.CommitMessage = thread.Name
	}
	req.CreatePR = true
	if err := s.sessionForgejo(r.Context(), session, &req); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.gitOps.Lock()
	result, err := s.publisher(s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL), view, req, s.logger.With("session_id", session.ID, "thread", thread.ID))
	s.gitOps.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.updateSession(session.ID, func(current *Session) {
		for i := range current.Threads {
			if current.Threads[i].ID == thread.ID {
				current.Threads[i].addPullRequest(result.PullRequestURL)
			}
		}
	})
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) threadDiff(w http.ResponseWriter, r *http.Request) {
	_, thread := s.findThread(r.PathValue("id"), r.PathValue("thread"))
	if thread == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if s.gitClient == nil {
		writeError(w, http.StatusNotImplemented, "git is not configured")
		return
	}
	summary, err := s.gitClient.ChangeSummary(r.Context(), thread.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	diff, err := s.gitClient.ReviewDiff(r.Context(), thread.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"branch": summary, "diff": diff})
}

func (s *Server) closeThreadTerminals(sessionID, threadID string) {
	s.terminalsMu.Lock()
	var processes []*terminalProcess
	for _, shell := range []bool{false, true} {
		key := threadTerminalKey(sessionID, shell, threadID)
		if process := s.terminals[key]; process != nil {
			processes = append(processes, process)
			delete(s.terminals, key)
		}
	}
	s.terminalsMu.Unlock()
	for _, process := range processes {
		process.kill()
	}
}

// threadTerminalCommand starts a session's agent or shell in its worktree.
// Scripts go in the Main checkout's .git (a worktree's .git is a file).
func threadTerminalCommand(session *Session, id string, shell bool, thread *Thread, choice claudeChoice) *exec.Cmd {
	agent := thread.Agent
	if agent == "" {
		agent = session.Agent
	}
	if agent == "" {
		agent = "claude"
	}
	kind := threadAgentKind(thread.ID)
	var start string
	switch {
	case shell:
		kind = "shell-" + thread.ID
		start = terminalStartCommand(session, agent, true, claudeChoice{})
	case agent == "claude":
		start = claudeStartCommandWithPrompt(filepath.Join(session.WorkspacePath, ".git", workspace.AgentInstructionsFilename), thread.Instruction, claudeRemoteName(session, thread), choice.model, choice.effort)
	case agent == "codex":
		start = codexStartCommandWithPrompt(filepath.Join(session.WorkspacePath, ".git", workspace.AgentInstructionsFilename), thread.Instruction)
	default:
		start = terminalStartCommand(session, agent, false, choice)
	}
	start = "cd " + terminalShellQuote(thread.Path) + " || exit 1\n" + start
	launch := start
	if scriptPath, confPath, err := writeTerminalFiles(session.WorkspacePath, kind, start); err == nil {
		launch = terminalLaunchCommand(kind, scriptPath, confPath)
	}
	command := exec.Command("sbx", terminalExecArgs(session, id, agent, launch)...)
	command.Env = os.Environ()
	return command
}

func validThreadID(id string) error {
	if id == "" || slugify(id) != id {
		return errors.New("invalid session")
	}
	return nil
}
