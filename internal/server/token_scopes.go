package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// An access token without scopes acts as its account everywhere. One with
// scopes only reaches the routes listed here, so a program that starts tasks
// can't read keys, change settings or make itself a better token.

const (
	ScopeRead     = "read"
	ScopeTasks    = "tasks"
	ScopeSessions = "sessions"
)

var tokenScopes = []string{ScopeRead, ScopeTasks, ScopeSessions}

// fullAccessWarning comes with a new token that has no scopes.
const fullAccessWarning = "This token has full access: it can do everything your account can, including reading keys, changing settings and making new tokens. For a program that needs less, create a token with scopes (read, tasks, sessions)."

var (
	scopeAnyRoutes = []string{
		"GET /healthz", "GET /openapi.json", "GET /me", "GET /config", "GET /repositories",
		"GET /workspace-templates", "GET /events",
	}
	scopeTaskReads = []string{
		"GET /tasks", "GET /tasks/{id}", "GET /tasks/{id}/events", "GET /tasks/{id}/chat",
	}
	scopeSessionReads = []string{
		"GET /sessions", "GET /sessions/{id}", "GET /sessions/{id}/diff", "GET /sessions/{id}/branches",
		"GET /sessions/{id}/usage", "GET /sessions/{id}/agent/chat", "GET /sessions/{id}/agent/link",
		"GET /sessions/{id}/agent/messages/{message}",
		"GET /sessions/{id}/threads", "GET /sessions/{id}/threads/{thread}/diff",
	}
	scopeRoutes = map[string][]string{
		ScopeRead:  slices.Concat(scopeTaskReads, scopeSessionReads),
		ScopeTasks: slices.Concat(scopeTaskReads, []string{"POST /tasks", "POST /tasks/{id}/cancel"}),
		ScopeSessions: slices.Concat(scopeSessionReads, []string{
			"POST /sessions", "POST /sessions/{id}/restart", "POST /sessions/{id}/stop", "POST /sessions/{id}/sleep",
			"POST /sessions/{id}/keep-awake", "POST /sessions/{id}/publish",
			"POST /sessions/{id}/agent/start", "POST /sessions/{id}/agent/stop", "POST /sessions/{id}/agent/input", "POST /sessions/{id}/agent/messages",
			"POST /sessions/{id}/threads", "POST /sessions/{id}/threads/{thread}/publish",
		}),
	}
	// scopeMuxes match a request the way the API's own mux does.
	scopeMuxes = func() map[string]*http.ServeMux {
		muxes := map[string]*http.ServeMux{}
		for scope, routes := range scopeRoutes {
			muxes[scope] = http.NewServeMux()
			for _, route := range slices.Concat(scopeAnyRoutes, routes) {
				muxes[scope].Handle(route, http.NotFoundHandler())
			}
		}
		return muxes
	}()
)

// normalizeScopes returns the scopes in a fixed order; none means full access.
func normalizeScopes(scopes []string) ([]string, error) {
	for _, scope := range scopes {
		if !slices.Contains(tokenScopes, scope) {
			return nil, fmt.Errorf("unknown scope %q; use %s, or none for full access", scope, strings.Join(tokenScopes, ", "))
		}
	}
	var out []string
	for _, scope := range tokenScopes {
		if slices.Contains(scopes, scope) {
			out = append(out, scope)
		}
	}
	return out, nil
}

// scopesAllow reports whether a token with scopes may make the request. A
// scope this version doesn't know allows nothing.
func scopesAllow(scopes []string, r *http.Request) bool {
	if len(scopes) == 0 {
		return true
	}
	for _, scope := range scopes {
		if mux := scopeMuxes[scope]; mux != nil {
			if _, pattern := mux.Handler(r); pattern != "" {
				return true
			}
		}
	}
	return false
}

type tokenScopesKey struct{}

// limitToScopes marks a request as made with a scoped token. Some routes are
// passed to a workspace's preview or OpenCode by their Referer or cookie, which
// a scope doesn't cover, so those headers are dropped.
func limitToScopes(r *http.Request, scopes []string) *http.Request {
	r = r.Clone(context.WithValue(r.Context(), tokenScopesKey{}, scopes))
	r.Header.Del("Referer")
	r.Header.Del("Cookie")
	return r
}

// scopesCover reports whether the request may see what scope covers, for the
// event stream, which carries both tasks and sessions.
func scopesCover(ctx context.Context, scope string) bool {
	scopes, _ := ctx.Value(tokenScopesKey{}).([]string)
	return len(scopes) == 0 || slices.Contains(scopes, ScopeRead) || slices.Contains(scopes, scope)
}
