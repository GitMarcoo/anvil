package server

import (
	"net/http"
	"strings"
)

func (s *Server) routeProxyRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ui" || strings.HasPrefix(r.URL.Path, "/ui/") {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/opencode/") || strings.HasPrefix(r.URL.Path, "/terminal/") || strings.HasPrefix(r.URL.Path, "/preview/") {
			next.ServeHTTP(w, r)
			return
		}
		if id, port, ok := previewSessionFromReferer(r.Header.Get("Referer")); ok {
			s.proxyPreviewFromReferer(w, r, id, port)
			return
		}
		if r.URL.Path == "/" && openCodeSessionIDFromCookie(r) != "" {
			s.proxyOpenCodeFromCookie(w, r)
			return
		}
		if isOpenCodeCookieRoute(r) {
			s.proxyOpenCodeFromCookie(w, r)
			return
		}
		if s.isOpenCodeRootProxyRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isOpenCodeCookieRoute(r *http.Request) bool {
	if openCodeSessionIDFromCookie(r) == "" {
		return false
	}
	for _, prefix := range []string{"/ui", "/opencode", "/sessions", "/tasks", "/events", "/schedules", "/settings", "/system", "/anvil", "/config", "/repositories", "/healthz", "/openapi.json", "/auth", "/me", "/admin", "/workspace-templates", "/broker", "/integrations", "/pr-reviews", "/notes", "/brain2", "/webhooks", "/environments"} {
		if r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/") {
			return false
		}
	}
	return true
}

func (s *Server) isOpenCodeRootProxyRequest(r *http.Request) bool {
	referer := r.Header.Get("Referer")
	if openCodeSessionIDFromReferer(referer) == "" && openCodeSessionIDFromCookie(r) == "" {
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
