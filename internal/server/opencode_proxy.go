package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

type openCodeDebugResponse struct {
	AnvilSessionID     string            `json:"anvilSessionId"`
	WebURL             string            `json:"webURL"`
	OpenCodeSessionID  string            `json:"openCodeSessionId,omitempty"`
	ProjectStatus      int               `json:"projectStatus,omitempty"`
	ProjectBody        any               `json:"projectBody,omitempty"`
	SessionStatus      int               `json:"sessionStatus,omitempty"`
	SessionBody        any               `json:"sessionBody,omitempty"`
	CandidateRoutes    []string          `json:"candidateRoutes,omitempty"`
	GlobalHealthStatus int               `json:"globalHealthStatus,omitempty"`
	GlobalHealthBody   any               `json:"globalHealthBody,omitempty"`
	Errors             map[string]string `json:"errors,omitempty"`
}

func openCodeRootProxyPaths() []string {
	return []string{
		"/agent", "/agent/",
		"/api", "/api/",
		"/assets", "/assets/",
		"/command", "/command/",
		"/event", "/event/",
		"/file", "/file/",
		"/find", "/find/",
		"/global", "/global/",
		"/lsp", "/lsp/",
		"/mcp", "/mcp/",
		"/path", "/path/",
		"/project", "/project/",
		"/provider", "/provider/",
		"/server", "/server/",
		"/session", "/session/",
		"/tui", "/tui/",
		"/vcs", "/vcs/",
	}
}

func (s *Server) debugOpenCodeSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil || session.Sandbox == nil || session.Sandbox.WebURL == "" {
		writeError(w, http.StatusNotFound, "opencode web session not found")
		return
	}
	client := &http.Client{Timeout: 5 * time.Second}
	result := openCodeDebugResponse{
		AnvilSessionID:    id,
		WebURL:            session.Sandbox.WebURL,
		OpenCodeSessionID: session.Sandbox.OpenCodeSessionID,
		Errors:            map[string]string{},
	}
	result.ProjectStatus, result.ProjectBody, result.Errors["project"] = fetchOpenCodeDebugJSON(r.Context(), client, session.Sandbox.WebURL+"/project")
	result.SessionStatus, result.SessionBody, result.Errors["session"] = fetchOpenCodeDebugJSON(r.Context(), client, session.Sandbox.WebURL+"/session")
	result.GlobalHealthStatus, result.GlobalHealthBody, result.Errors["globalHealth"] = fetchOpenCodeDebugJSON(r.Context(), client, session.Sandbox.WebURL+"/global/health")
	result.CandidateRoutes = openCodeCandidateRoutes(result.SessionBody, session.Sandbox.OpenCodeSessionID)
	for key, value := range result.Errors {
		if value == "" {
			delete(result.Errors, key)
		}
	}
	if len(result.Errors) == 0 {
		result.Errors = nil
	}
	writeJSON(w, http.StatusOK, result)
}

func openCodeCandidateRoutes(sessionBody any, openCodeSessionID string) []string {
	sessions, ok := sessionBody.([]any)
	if !ok {
		return nil
	}
	for _, item := range sessions {
		session, ok := item.(map[string]any)
		if !ok || session["id"] != openCodeSessionID {
			continue
		}
		directory, _ := session["directory"].(string)
		if directory == "" {
			return nil
		}
		return []string{
			"/" + url.PathEscape(directory) + "/session/" + openCodeSessionID,
			"/" + strings.TrimPrefix(directory, "/") + "/session/" + openCodeSessionID,
		}
	}
	return nil
}

func fetchOpenCodeDebugJSON(ctx context.Context, client *http.Client, endpoint string) (int, any, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, err.Error()
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err.Error()
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err.Error()
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return resp.StatusCode, string(body), "decode json: " + err.Error()
	}
	return resp.StatusCode, decoded, ""
}

func (s *Server) proxyOpenCodeFromReferer(w http.ResponseWriter, r *http.Request) {
	id := openCodeSessionIDFromReferer(r.Header.Get("Referer"))
	if id == "" {
		id = openCodeSessionIDFromCookie(r)
	}
	if id == "" {
		id = s.anvilSessionIDFromOpenCodeRoute(r.URL.Path)
	}
	if id == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	prefix := "/opencode/" + id
	if openCodeSessionIDFromCookie(r) == id {
		prefix = ""
	}
	s.proxyOpenCodeWithID(w, r, id, prefix)
}

func (s *Server) proxyOpenCodeFromCookie(w http.ResponseWriter, r *http.Request) {
	id := openCodeSessionIDFromCookie(r)
	if id == "" {
		id = s.anvilSessionIDFromOpenCodeRoute(r.URL.Path)
	}
	if id == "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if r.URL.Path == "/" && !s.openCodeSessionHealthy(r.Context(), id) {
		clearOpenCodeSessionCookie(w)
		http.Redirect(w, r, "/ui/", http.StatusFound)
		return
	}
	s.proxyOpenCodeWithID(w, r, id, "")
}

func clearOpenCodeSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: "anvil_opencode_session", Value: "", Path: "/", MaxAge: -1, SameSite: http.SameSiteLaxMode})
}

func (s *Server) openCodeSessionHealthy(ctx context.Context, id string) bool {
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil || session.Sandbox == nil || session.Sandbox.WebURL == "" {
		return false
	}
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, session.Sandbox.WebURL+"/global/health", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		s.logger.Warn("opencode health check", "session_id", id, "error", err)
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func openCodeSessionIDFromReferer(referer string) string {
	parsed, err := url.Parse(referer)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "opencode" {
		return ""
	}
	return parts[1]
}

func openCodeSessionIDFromCookie(r *http.Request) string {
	cookie, err := r.Cookie("anvil_opencode_session")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cookie.Value)
}

func (s *Server) anvilSessionIDFromOpenCodeRoute(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for index, part := range parts {
		if part == "session" && index+1 < len(parts) {
			return s.anvilSessionIDFromOpenCodeSessionID(parts[index+1])
		}
	}
	return ""
}

func (s *Server) anvilSessionIDFromOpenCodeSessionID(openCodeSessionID string) string {
	if openCodeSessionID == "" {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, session := range s.sessions {
		if session != nil && session.Sandbox != nil && session.Sandbox.OpenCodeSessionID == openCodeSessionID {
			return id
		}
	}
	return ""
}

func (s *Server) proxyOpenCode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.URL.Path == "/opencode/"+id || r.URL.Path == "/opencode/"+id+"/" {
		http.SetCookie(w, &http.Cookie{Name: "anvil_opencode_session", Value: id, Path: "/", SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	s.proxyOpenCodeWithID(w, r, id, "/opencode/"+id)
}

func (s *Server) proxyOpenCodeWithID(w http.ResponseWriter, r *http.Request, id string, prefix string) {
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil || session.Sandbox == nil || session.Sandbox.WebURL == "" {
		writeError(w, http.StatusNotFound, "opencode web session not found")
		return
	}
	target, err := url.Parse(session.Sandbox.WebURL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "invalid opencode web url")
		return
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)
		req.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		if req.URL.Path == "" {
			req.URL.Path = "/"
		}
		req.URL.RawQuery = r.URL.RawQuery
		req.Host = target.Host
		req.Header.Del("Accept-Encoding")
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		contentType := resp.Header.Get("Content-Type")
		if !isRewritableOpenCodeResponse(contentType) {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if strings.Contains(contentType, "text/html") {
			resp.Header.Del("Content-Security-Policy")
			body = rewriteOpenCodeHTML(body, prefix)
		} else {
			body = rewriteOpenCodeCSS(body, prefix)
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", fmt.Sprint(len(body)))
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
		s.logger.Warn("opencode proxy", "session_id", id, "path", req.URL.Path, "error", err)
		if prefix == "" && req.URL.Path == "/" {
			clearOpenCodeSessionCookie(w)
			http.Redirect(w, req, "/ui/", http.StatusFound)
			return
		}
		writeError(w, http.StatusBadGateway, "opencode proxy: "+err.Error())
	}
	proxy.ServeHTTP(w, r)
}

func isRewritableOpenCodeResponse(contentType string) bool {
	return strings.Contains(contentType, "text/html") ||
		strings.Contains(contentType, "text/css")
}

func rewriteOpenCodeHTML(body []byte, prefix string) []byte {
	replacements := map[string]string{
		`href="/`:    `href="` + prefix + `/`,
		`src="/`:     `src="` + prefix + `/`,
		`content="/`: `content="` + prefix + `/`,
	}
	for old, next := range replacements {
		body = bytes.ReplaceAll(body, []byte(old), []byte(next))
	}
	return body
}

func rewriteOpenCodeCSS(body []byte, prefix string) []byte {
	body = bytes.ReplaceAll(body, []byte(`url(/`), []byte(`url(`+prefix+`/`))
	body = bytes.ReplaceAll(body, []byte(`url("/`), []byte(`url("`+prefix+`/`))
	body = bytes.ReplaceAll(body, []byte(`url('/`), []byte(`url('`+prefix+`/`))
	return body
}

func publicURL(r *http.Request, prefix string) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	if forwardedHost := r.Header.Get("X-Forwarded-Host"); forwardedHost != "" {
		return scheme + "://" + forwardedHost + prefix
	}
	return scheme + "://" + r.Host + prefix
}
