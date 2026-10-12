package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const agentAPIRequestsPath = ".anvil/api-requests.json"
const maxAgentAPIRequestsSize = 1 << 20

type AgentAPIRequest struct {
	Name    string            `json:"name"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
}

type agentAPIRequestManifest struct {
	Version  int               `json:"version,omitempty"`
	Requests []AgentAPIRequest `json:"requests"`
}

func (s *Server) getSessionAPIRequests(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if !canPublishSession(session) {
		writeError(w, http.StatusConflict, "session workspace is not available")
		return
	}
	manifestDir := filepath.Join(session.WorkspacePath, ".anvil")
	dirInfo, err := os.Lstat(manifestDir)
	if os.IsNotExist(err) {
		writeJSON(w, http.StatusOK, map[string]any{"requests": []AgentAPIRequest{}})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "inspect agent API requests directory: "+err.Error())
		return
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		writeError(w, http.StatusUnprocessableEntity, ".anvil must be a regular directory")
		return
	}
	path := filepath.Join(session.WorkspacePath, agentAPIRequestsPath)
	fileInfo, err := os.Lstat(path)
	if os.IsNotExist(err) {
		writeJSON(w, http.StatusOK, map[string]any{"requests": []AgentAPIRequest{}})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "inspect agent API requests: "+err.Error())
		return
	}
	if !fileInfo.Mode().IsRegular() || fileInfo.Mode()&os.ModeSymlink != 0 {
		writeError(w, http.StatusUnprocessableEntity, ".anvil/api-requests.json must be a regular file")
		return
	}
	file, err := os.Open(path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "open agent API requests: "+err.Error())
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxAgentAPIRequestsSize+1))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read agent API requests: "+err.Error())
		return
	}
	if len(data) > maxAgentAPIRequestsSize {
		writeError(w, http.StatusRequestEntityTooLarge, "agent API requests file exceeds 1 MB")
		return
	}
	var manifest agentAPIRequestManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid .anvil/api-requests.json: "+err.Error())
		return
	}
	if manifest.Version != 0 && manifest.Version != 1 {
		writeError(w, http.StatusUnprocessableEntity, "unsupported agent API requests file version")
		return
	}
	if len(manifest.Requests) > 100 {
		writeError(w, http.StatusUnprocessableEntity, "agent API requests file may contain at most 100 requests")
		return
	}
	names := make(map[string]bool, len(manifest.Requests))
	for i := range manifest.Requests {
		request := &manifest.Requests[i]
		request.Method = strings.ToUpper(strings.TrimSpace(request.Method))
		if strings.TrimSpace(request.Name) == "" || len(request.Name) > 120 {
			writeError(w, http.StatusUnprocessableEntity, "each request needs a name of at most 120 characters")
			return
		}
		if names[request.Name] {
			writeError(w, http.StatusUnprocessableEntity, "agent API request names must be unique")
			return
		}
		names[request.Name] = true
		if !validAgentAPIRequestMethod(request.Method) {
			writeError(w, http.StatusUnprocessableEntity, "request "+request.Name+" has an unsupported HTTP method")
			return
		}
		if !strings.HasPrefix(request.Path, "/") || strings.HasPrefix(request.Path, "//") || len(request.Path) > 2048 {
			writeError(w, http.StatusUnprocessableEntity, "request "+request.Name+" needs a relative path beginning with /")
			return
		}
		if len(request.Body) > 0 && !json.Valid(request.Body) {
			writeError(w, http.StatusUnprocessableEntity, "request "+request.Name+" has an invalid JSON body")
			return
		}
	}
	if manifest.Requests == nil {
		manifest.Requests = []AgentAPIRequest{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": manifest.Requests})
}

func validAgentAPIRequestMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}
