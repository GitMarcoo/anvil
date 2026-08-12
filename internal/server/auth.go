package server

import (
	"net/http"
	"strings"
)

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ui" || strings.HasPrefix(r.URL.Path, "/ui/") {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/opencode/") {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/" && openCodeSessionIDFromCookie(r) != "" {
			s.proxyOpenCodeFromCookie(w, r)
			return
		}
		if s.isOpenCodeRootProxyRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		if s.token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if got == "" || got != s.token {
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) isOpenCodeRootProxyRequest(r *http.Request) bool {
	referer := r.Header.Get("Referer")
	if openCodeSessionIDFromReferer(referer) == "" && openCodeSessionIDFromCookie(r) == "" && s.anvilSessionIDFromOpenCodeRoute(r.URL.Path) == "" {
		return false
	}
	if r.URL.Path == "/config" && strings.Contains(referer, "/ui/") {
		return false
	}
	path := r.URL.Path
	for _, prefix := range []string{"/agent", "/api", "/assets", "/command", "/config", "/event", "/file", "/find", "/global", "/lsp", "/mcp", "/path", "/project", "/provider", "/server", "/session", "/tui", "/vcs"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}
