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
	"regexp"
	"strings"
	"time"
)

// Placeholder titles: OpenCode's defaults, and "Anvil session", which older
// Anvil versions gave every chat and which therefore never got a real title.
var openCodeDefaultTitlePattern = regexp.MustCompile(`^(New session|Child session|Anvil session)(\s+-\s+.*)?$`)

type retryTransport struct {
	base http.RoundTripper
}

type openCodeSessionSummary struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Directory string `json:"directory"`
	Time      struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
	} `json:"time"`
}

func (t retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err == nil || !canRetryOpenCodeRequest(req) || !isTransientOpenCodeProxyError(err) {
		return resp, err
	}
	retryReq := req.Clone(req.Context())
	return t.base.RoundTrip(retryReq)
}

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
	session := s.sessionSnapshot(id)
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
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	s.proxyOpenCodeWithID(w, r, id, "")
}

func clearOpenCodeSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: "anvil_opencode_session", Value: "", Path: "/", MaxAge: -1, SameSite: http.SameSiteLaxMode})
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

func (s *Server) proxyOpenCode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.URL.Path == "/opencode/"+id || r.URL.Path == "/opencode/"+id+"/" {
		clearOpenCodeSessionCookie(w)
		http.Redirect(w, r, "/ui/?session="+url.QueryEscape(id), http.StatusFound)
		return
	}
	s.proxyOpenCodeWithID(w, r, id, "/opencode/"+id)
}

func latestOpenCodeSessionSummary(ctx context.Context, webURL string, workspacePath string) (openCodeSessionSummary, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(webURL, "/")+"/session", nil)
	if err != nil {
		return openCodeSessionSummary{}, err
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return openCodeSessionSummary{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return openCodeSessionSummary{}, fmt.Errorf("list sessions: status %s", resp.Status)
	}
	var sessions []openCodeSessionSummary
	if err := json.NewDecoder(resp.Body).Decode(&sessions); err != nil {
		return openCodeSessionSummary{}, err
	}
	var latest openCodeSessionSummary
	found := false
	for _, session := range sessions {
		if session.Directory != workspacePath {
			continue
		}
		if !found || sessionTime(session) > sessionTime(latest) {
			latest = session
			found = true
		}
	}
	if !found {
		return openCodeSessionSummary{}, nil
	}
	return latest, nil
}

func sessionTime(session openCodeSessionSummary) int64 {
	if session.Time.Updated != 0 {
		return session.Time.Updated
	}
	return session.Time.Created
}

func openCodeSessionTitle(ctx context.Context, webURL string, workspacePath string) (string, error) {
	summary, err := latestOpenCodeSessionSummary(ctx, webURL, workspacePath)
	if err != nil {
		return "", err
	}
	if !openCodeDefaultTitlePattern.MatchString(summary.Title) {
		return summary.Title, nil
	}
	if summary.ID == "" {
		return "", nil
	}
	// No generated title yet: name the session after its first request.
	return titleFromFirstMessage(ctx, webURL, summary.ID)
}

func titleFromFirstMessage(ctx context.Context, webURL string, conversationID string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(webURL, "/")+"/session/"+url.PathEscape(conversationID)+"/message", nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("list messages: status %s", resp.Status)
	}
	var messages []struct {
		Info struct {
			Role string `json:"role"`
		} `json:"info"`
		Parts []struct {
			Type      string `json:"type"`
			Text      string `json:"text"`
			Synthetic bool   `json:"synthetic"`
		} `json:"parts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&messages); err != nil {
		return "", err
	}
	for _, message := range messages {
		if message.Info.Role != "user" {
			continue
		}
		for _, part := range message.Parts {
			if part.Type == "text" && !part.Synthetic && strings.TrimSpace(part.Text) != "" {
				return firstLine(strings.Join(strings.Fields(part.Text), " "), 60), nil
			}
		}
	}
	return "", nil
}

func shouldRefreshOpenCodeTitle(title string) bool {
	title = strings.TrimSpace(title)
	return title == "" || openCodeDefaultTitlePattern.MatchString(title)
}

func (s *Server) scheduleOpenCodeTitleRefresh(session *Session) {
	if session == nil || session.Sandbox == nil || session.Sandbox.WebURL == "" || session.WorkspacePath == "" {
		return
	}
	id := session.ID
	now := time.Now()
	s.mu.Lock()
	if s.titleRefreshPending[id] || s.titleRefreshAfter[id].After(now) {
		s.mu.Unlock()
		return
	}
	s.titleRefreshPending[id] = true
	s.titleRefreshAfter[id] = now.Add(30 * time.Second)
	copy := cloneSession(session)
	s.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		title, err := openCodeSessionTitle(ctx, copy.Sandbox.WebURL, copy.WorkspacePath)
		s.mu.Lock()
		delete(s.titleRefreshPending, id)
		s.mu.Unlock()
		if err != nil {
			s.logger.Debug("resolve OpenCode title", "session_id", id, "error", err)
			return
		}
		if title == "" {
			return
		}
		s.updateSession(id, func(current *Session) {
			if current.Status != "deleted" && shouldRefreshOpenCodeTitle(current.Title) {
				current.Title = title
			}
		})
	}()
}

func (s *Server) proxyOpenCodeWithID(w http.ResponseWriter, r *http.Request, id string, prefix string) {
	session := s.sessionSnapshot(id)
	if session != nil && !s.canAccessSession(r, id) {
		session = nil
	}
	if session != nil {
		s.touchSession(id)
	}
	if session == nil || session.Sandbox == nil || session.Sandbox.WebURL == "" {
		if prefix == "" {
			clearOpenCodeSessionCookie(w)
			http.Redirect(w, r, "/ui/", http.StatusFound)
			return
		}
		writeError(w, http.StatusNotFound, "opencode web session not found")
		return
	}
	target, err := url.Parse(session.Sandbox.WebURL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "invalid opencode web url")
		return
	}
	if r.Method == http.MethodGet && isOpenCodeRootPath(r.URL.Path, prefix) {
		s.serveOpenCodeRoot(w, r, id, target)
		return
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = openCodeProxyTransport()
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
		if strings.Contains(contentType, "text/html") && isOpenCodeRootPath(r.URL.Path, prefix) {
			resp.Header.Del("Content-Security-Policy")
			resp.Header.Del("X-Frame-Options")
			return nil
		}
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
			resp.Header.Del("X-Frame-Options")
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
		if prefix == "" && isConnectionRefused(err) {
			clearOpenCodeSessionCookie(w)
			http.Redirect(w, req, "/ui/", http.StatusFound)
			return
		}
		writeError(w, http.StatusBadGateway, "opencode proxy: "+err.Error())
	}
	proxy.ServeHTTP(w, r)
}

func isConnectionRefused(err error) bool {
	return strings.Contains(err.Error(), "connection refused")
}

func (s *Server) serveOpenCodeRoot(w http.ResponseWriter, r *http.Request, id string, target *url.URL) {
	body, header, status, err := fetchOpenCodeRoot(r.Context(), target)
	if err != nil {
		s.logger.Warn("opencode root", "session_id", id, "error", err)
		writeError(w, http.StatusBadGateway, "opencode proxy: "+err.Error())
		return
	}
	for key, values := range header {
		if strings.EqualFold(key, "Content-Security-Policy") || strings.EqualFold(key, "X-Frame-Options") || strings.EqualFold(key, "Content-Length") {
			continue
		}
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func fetchOpenCodeRoot(ctx context.Context, target *url.URL) ([]byte, http.Header, int, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		body, header, status, err := fetchOpenCodeRootOnce(ctx, target)
		if err == nil {
			return body, header, status, nil
		}
		lastErr = err
		if !isTransientOpenCodeProxyError(err) {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 150 * time.Millisecond)
	}
	return nil, nil, 0, lastErr
}

func fetchOpenCodeRootOnce(ctx context.Context, target *url.URL) ([]byte, http.Header, int, error) {
	endpoint := *target
	endpoint.Path = "/"
	endpoint.RawQuery = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, nil, 0, err
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("User-Agent", "anvil-opencode-proxy")
	req.Header.Set("Connection", "close")
	client := &http.Client{Transport: openCodeProxyTransport(), Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, 0, err
	}
	return body, resp.Header.Clone(), resp.StatusCode, nil
}

func isOpenCodeRootPath(path string, prefix string) bool {
	trimmed := strings.TrimPrefix(path, prefix)
	return trimmed == "" || trimmed == "/"
}

// sandboxProxyTransport is shared by every sandbox proxy. Retryable requests
// (GET, HEAD, OPTIONS) reuse connections, avoiding a new TCP connection through
// the sandbox port forwarder for each asset and API read; a reused connection
// that went stale fails with an error retryTransport retries once. Other
// methods cannot be replayed safely, so they keep using fresh connections.
var sandboxProxyTransport = newSandboxProxyTransport()

type methodSplitTransport struct {
	pooled  http.RoundTripper
	oneShot http.RoundTripper
}

func (t methodSplitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if canRetryOpenCodeRequest(req) {
		return t.pooled.RoundTrip(req)
	}
	return t.oneShot.RoundTrip(req)
}

func newSandboxProxyTransport() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return retryTransport{base: http.DefaultTransport}
	}
	pooled := base.Clone()
	pooled.ForceAttemptHTTP2 = false
	pooled.MaxIdleConnsPerHost = 8
	pooled.IdleConnTimeout = 10 * time.Second
	oneShot := base.Clone()
	oneShot.ForceAttemptHTTP2 = false
	oneShot.DisableKeepAlives = true
	return retryTransport{base: methodSplitTransport{pooled: pooled, oneShot: oneShot}}
}

func openCodeProxyTransport() http.RoundTripper {
	return sandboxProxyTransport
}

func canRetryOpenCodeRequest(req *http.Request) bool {
	return req.Method == http.MethodGet || req.Method == http.MethodHead || req.Method == http.MethodOptions
}

func isTransientOpenCodeProxyError(err error) bool {
	message := err.Error()
	return strings.Contains(message, "connection reset by peer") ||
		strings.Contains(message, "server closed idle connection") ||
		strings.Contains(message, "EOF")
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
