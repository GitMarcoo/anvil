package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"anvil/internal/sandbox"
)

type previewPortCacheEntry struct {
	hostPorts map[string]string
	expiresAt time.Time
	// complete is true when hostPorts came from a full `sbx ports` query.
	// Entries started by rememberHostPort only hold the ports learned so far,
	// so listing every preview port must not trust them.
	complete bool
}

// Published ports only change through Anvil (create, publish, restart, stop),
// and those paths invalidate the cache, so entries can live long.
const previewPortCacheTTL = 30 * time.Minute

func (s *Server) listPreviewPorts(w http.ResponseWriter, r *http.Request) {
	session, ok := s.previewSession(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" || session.Sandbox == nil {
		writeJSON(w, http.StatusOK, map[string][]int{"ports": {}})
		return
	}

	hostPorts, err := s.publishedHostPorts(r.Context(), session, "")
	if err != nil {
		writeError(w, http.StatusBadGateway, "resolve sandbox ports: "+err.Error())
		return
	}
	ports := sandboxPorts(session.Sandbox.PublishedPorts)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var available []int
	for _, port := range ports {
		hostPort := hostPorts[strconv.Itoa(port)]
		if hostPort == "" {
			continue
		}
		wg.Add(1)
		go func(port int, hostPort string) {
			defer wg.Done()
			if previewPortResponds(r.Context(), hostPort) {
				mu.Lock()
				available = append(available, port)
				mu.Unlock()
			}
		}(port, hostPort)
	}
	wg.Wait()
	sort.Ints(available)
	writeJSON(w, http.StatusOK, map[string][]int{"ports": available})
}

func previewPortResponds(ctx context.Context, hostPort string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 900*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, "http://127.0.0.1:"+hostPort+"/", nil)
	if err != nil {
		return false
	}
	client := &http.Client{
		Timeout: time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusBadGateway
}

func (s *Server) proxyPreview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	port := r.PathValue("port")
	prefix := "/preview/" + id + "/" + port
	s.proxyPreviewWithID(w, r, id, port, prefix)
}

func (s *Server) proxyPreviewFromReferer(w http.ResponseWriter, r *http.Request, id string, port string) {
	s.proxyPreviewWithID(w, r, id, port, "")
}

func (s *Server) proxyPreviewWithID(w http.ResponseWriter, r *http.Request, id string, port string, prefix string) {
	session, ok := s.previewSession(id)
	if !ok || session.Sandbox == nil || !s.canAccessSession(r, id) {
		writeError(w, http.StatusNotFound, "preview session not found")
		return
	}
	s.touchSession(id)
	sandboxPort, err := strconv.Atoi(port)
	if err != nil || sandboxPort < 1 || sandboxPort > 65535 || !hasPublishedSandboxPort(session.Sandbox.PublishedPorts, sandboxPort) {
		writeError(w, http.StatusNotFound, "preview port is not published for this session")
		return
	}
	if session.Status != "running" {
		writeError(w, http.StatusConflict, "preview session is not running")
		return
	}
	hostPorts, err := s.publishedHostPorts(r.Context(), session, strconv.Itoa(sandboxPort))
	if err != nil {
		writeError(w, http.StatusBadGateway, "resolve sandbox ports: "+err.Error())
		return
	}
	hostPort := hostPorts[strconv.Itoa(sandboxPort)]
	if hostPort == "" {
		writeError(w, http.StatusNotFound, "preview port is not published")
		return
	}
	target, err := url.Parse("http://127.0.0.1:" + hostPort)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "invalid preview target")
		return
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = openCodeProxyTransport()
	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)
		path := strings.TrimPrefix(r.URL.Path, prefix)
		if path == "" {
			path = "/"
		}
		req.URL.Path = path
		req.URL.RawPath = ""
		req.URL.RawQuery = r.URL.RawQuery
		req.Host = target.Host
		req.Header.Del("Accept-Encoding")
		withoutAnvilSignIn(req)
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if location := resp.Header.Get("Location"); prefix != "" && port != sandbox.VSCodePort && strings.HasPrefix(location, "/") {
			resp.Header.Set("Location", prefix+location)
		}
		contentType := resp.Header.Get("Content-Type")
		if strings.Contains(contentType, "text/html") {
			resp.Header.Del("Content-Security-Policy")
			resp.Header.Del("X-Frame-Options")
		}
		if !shouldRewritePreviewResponse(port, prefix, contentType) {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		body = rewritePreviewRootPaths(body, prefix)
		if strings.Contains(contentType, "text/html") {
			body = withPreviewErrorRecorder(body)
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		s.logger.Warn("application preview proxy", "session_id", id, "port", sandboxPort, "path", r.URL.Path, "error", err)
		writeError(w, http.StatusBadGateway, "application preview: "+err.Error())
	}
	proxy.ServeHTTP(w, r)
}

func isRewritablePreviewResponse(contentType string) bool {
	return strings.Contains(contentType, "text/html") || strings.Contains(contentType, "text/css") || strings.Contains(contentType, "javascript")
}

// withoutAnvilSignIn removes the caller's Anvil sign-in from a request
// proxied into a sandbox: code there must never get the session cookie or an
// access token, which would let it act as the person.
func withoutAnvilSignIn(req *http.Request) {
	if strings.HasPrefix(req.Header.Get("Authorization"), "Bearer "+accessTokenPrefix) {
		req.Header.Del("Authorization")
	}
	cookies := req.Cookies()
	req.Header.Del("Cookie")
	for _, cookie := range cookies {
		if cookie.Name != sessionCookieName {
			req.AddCookie(cookie)
		}
	}
}

func shouldRewritePreviewResponse(port string, prefix string, contentType string) bool {
	return prefix != "" && port != sandbox.VSCodePort && isRewritablePreviewResponse(contentType)
}

func rewritePreviewRootPaths(body []byte, prefix string) []byte {
	var rewritten bytes.Buffer
	rewritten.Grow(len(body) + len(prefix))
	for i := 0; i < len(body); i++ {
		if (body[i] == '"' || body[i] == '\'' || body[i] == '`') && i+1 < len(body) && body[i+1] == '/' && (i+2 >= len(body) || body[i+2] != '/') {
			rewritten.WriteByte(body[i])
			rewritten.WriteString(prefix)
			continue
		}
		rewritten.WriteByte(body[i])
	}
	body = rewritten.Bytes()
	for _, pair := range [][2]string{
		{`url(/`, `url(` + prefix + `/`},
		{`src=/`, `src=` + prefix + `/`},
		{`href=/`, `href=` + prefix + `/`},
		{`action=/`, `action=` + prefix + `/`},
	} {
		body = bytes.ReplaceAll(body, []byte(pair[0]), []byte(pair[1]))
	}
	return body
}

func (s *Server) previewSession(id string) (*Session, bool) {
	session := s.sessionSnapshot(id)
	if session == nil || session.Status == "deleted" {
		return nil, false
	}
	return session, true
}

// publishedHostPorts returns sandbox port -> host port mappings, cached per
// session. A non-empty wantPort missing from the cache forces a refresh, which
// covers ports published after the cache was filled (such as the editor).
func (s *Server) publishedHostPorts(ctx context.Context, session *Session, wantPort string) (map[string]string, error) {
	if session == nil || session.Sandbox == nil {
		return nil, fmt.Errorf("sandbox not found")
	}
	now := time.Now()
	s.mu.RLock()
	cached, ok := s.previewPortCache[session.ID]
	if ok && cached.expiresAt.After(now) && ((wantPort == "" && cached.complete) || (wantPort != "" && cached.hostPorts[wantPort] != "")) {
		s.mu.RUnlock()
		return cached.hostPorts, nil
	}
	s.mu.RUnlock()

	name := session.Sandbox.Name
	if name == "" {
		name = "anvil-" + session.ID
	}
	portsCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	output, err := sandbox.RunCLI(portsCtx, "ports", name)
	if err != nil {
		return nil, fmt.Errorf("list docker sandbox ports: %w: %s", err, strings.TrimSpace(string(output)))
	}
	hostPorts := sandbox.ParseHostPorts(string(output))
	if len(hostPorts) == 0 {
		// Nothing parsed (sbx noise or a sandbox still starting): don't pin
		// an empty map for the whole TTL.
		return hostPorts, nil
	}
	s.mu.Lock()
	s.previewPortCache[session.ID] = previewPortCacheEntry{hostPorts: hostPorts, expiresAt: now.Add(previewPortCacheTTL), complete: true}
	s.mu.Unlock()
	return hostPorts, nil
}

// rememberHostPort adds a mapping learned outside a port query (for example from
// sbx output) to the session's cached ports.
func (s *Server) rememberHostPort(id, sandboxPort, hostPort string) {
	if hostPort == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.previewPortCache[id]
	if !ok || entry.expiresAt.Before(time.Now()) {
		entry = previewPortCacheEntry{hostPorts: map[string]string{}, expiresAt: time.Now().Add(previewPortCacheTTL)}
	}
	ports := make(map[string]string, len(entry.hostPorts)+1)
	for key, value := range entry.hostPorts {
		ports[key] = value
	}
	ports[sandboxPort] = hostPort
	entry.hostPorts = ports
	s.previewPortCache[id] = entry
}

func sandboxPorts(specs []string) []int {
	seen := map[int]bool{}
	var ports []int
	for _, spec := range specs {
		port, ok := sandboxPortFromSpec(spec)
		if !ok || seen[port] {
			continue
		}
		seen[port] = true
		ports = append(ports, port)
	}
	return ports
}

func hasPublishedSandboxPort(specs []string, wanted int) bool {
	for _, port := range sandboxPorts(specs) {
		if port == wanted {
			return true
		}
	}
	return false
}

func sandboxPortFromSpec(spec string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(spec), ":")
	if len(parts) == 0 {
		return 0, false
	}
	port := strings.TrimSuffix(parts[len(parts)-1], "/tcp")
	if protocolIndex := strings.IndexByte(port, '/'); protocolIndex >= 0 {
		port = port[:protocolIndex]
	}
	value, err := strconv.Atoi(port)
	return value, err == nil && value > 0 && value <= 65535
}

func validPort(value string) bool {
	port, err := strconv.Atoi(value)
	return err == nil && port > 0 && port <= 65535
}

func previewSessionFromReferer(referer string) (string, string, bool) {
	parsed, err := url.Parse(referer)
	if err != nil {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "preview" || !validPort(parts[2]) {
		return "", "", false
	}
	return parts[1], parts[2], true
}
