package server

import (
	"encoding/json"
	"net/http"
	"strings"
)

type sessionBranchRequest struct {
	Name string `json:"name"`
}

type sessionCommitPushRequest struct {
	Message string `json:"message"`
}

func (s *Server) getSessionBranches(w http.ResponseWriter, r *http.Request) {
	session, ok := s.gitWorkspace(w, r)
	if !ok {
		return
	}
	s.gitOps.Lock()
	defer s.gitOps.Unlock()
	state, err := s.gitClient.Branches(s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL), session.WorkspacePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list git branches: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) getSessionDiff(w http.ResponseWriter, r *http.Request) {
	session, ok := s.gitWorkspace(w, r)
	if !ok {
		return
	}
	s.gitOps.Lock()
	defer s.gitOps.Unlock()
	summary, err := s.gitClient.ChangeSummary(r.Context(), session.WorkspacePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "summarize workspace changes: "+err.Error())
		return
	}
	diff, err := s.gitClient.ReviewDiff(r.Context(), session.WorkspacePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read workspace diff: "+err.Error())
		return
	}
	if len(diff) > 1_000_000 {
		diff = diff[:1_000_000] + "\n… diff truncated at 1 MB …"
	}
	writeJSON(w, http.StatusOK, map[string]any{"branch": summary, "diff": diff})
}

func (s *Server) createSessionBranch(w http.ResponseWriter, r *http.Request) {
	var req sessionBranchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeError(w, http.StatusBadRequest, "branch name is required")
		return
	}
	session, ok := s.gitWorkspace(w, r)
	if !ok {
		return
	}
	s.gitOps.Lock()
	defer s.gitOps.Unlock()
	if err := s.gitClient.CreateBranch(s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL), session.WorkspacePath, req.Name); err != nil {
		writeError(w, http.StatusConflict, "create branch: "+err.Error())
		return
	}
	state, err := s.gitClient.Branches(s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL), session.WorkspacePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list git branches: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) switchSessionBranch(w http.ResponseWriter, r *http.Request) {
	var req sessionBranchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeError(w, http.StatusBadRequest, "branch name is required")
		return
	}
	session, ok := s.gitWorkspace(w, r)
	if !ok {
		return
	}
	s.gitOps.Lock()
	defer s.gitOps.Unlock()
	if err := s.gitClient.SwitchBranch(s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL), session.WorkspacePath, req.Name); err != nil {
		writeError(w, http.StatusConflict, "switch branch: "+err.Error())
		return
	}
	state, err := s.gitClient.Branches(s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL), session.WorkspacePath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list git branches: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, state)
}

func (s *Server) pullSessionDefaultBranch(w http.ResponseWriter, r *http.Request) {
	session, ok := s.gitWorkspace(w, r)
	if !ok {
		return
	}
	s.gitOps.Lock()
	defer s.gitOps.Unlock()
	state, output, err := s.gitClient.PullDefaultBranch(s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL), session.WorkspacePath)
	if err != nil {
		writeError(w, http.StatusConflict, "pull default branch: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": state, "output": output})
}

func (s *Server) commitAndPushSessionBranch(w http.ResponseWriter, r *http.Request) {
	var req sessionCommitPushRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		writeError(w, http.StatusBadRequest, "commit message is required")
		return
	}
	session, ok := s.gitWorkspace(w, r)
	if !ok {
		return
	}
	s.gitOps.Lock()
	defer s.gitOps.Unlock()
	result, err := s.gitClient.CommitAndPush(s.gitContext(r.Context(), session.OwnerID, session.ID, session.RepositoryURL), session.WorkspacePath, req.Message)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) gitWorkspace(w http.ResponseWriter, r *http.Request) (*Session, bool) {
	if s.gitClient == nil {
		writeError(w, http.StatusNotImplemented, "git branch management is not configured")
		return nil, false
	}
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return nil, false
	}
	if !canPublishSession(session) {
		writeError(w, http.StatusConflict, "session workspace is not available")
		return nil, false
	}
	return session, true
}
