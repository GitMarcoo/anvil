package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anvil/internal/forge"
	gitpkg "anvil/internal/git"
	"anvil/internal/sandbox"
	"anvil/internal/secretbox"
)

// Keys & connections: each user's model keys, git hosts, MCP servers and tool
// tokens. Secrets are sealed with the master key and never returned by the API.

const (
	ConnectionModel = "model"
	ConnectionGit   = "git"
	ConnectionMCP   = "mcp"
	ConnectionEnv   = "env"
)

var gitProviders = []string{"forgejo", "gitea", "github", "gitlab"}

type GitPermissions struct {
	Push              bool     `json:"push"`
	MergeRequests     bool     `json:"mergeRequests"`
	Comments          bool     `json:"comments"`
	Merge             bool     `json:"merge"`
	Tags              bool     `json:"tags"`
	ProtectedBranches []string `json:"protectedBranches"`
}

func defaultGitPermissions() *GitPermissions {
	return &GitPermissions{Push: true, MergeRequests: true, Comments: true, ProtectedBranches: []string{"main", "master"}}
}

type Connection struct {
	ID             string          `json:"id"`
	OwnerID        string          `json:"-"`
	Kind           string          `json:"kind"`
	Provider       string          `json:"provider"`
	Name           string          `json:"name"`
	BaseURL        string          `json:"baseUrl,omitempty"`
	AuthType       string          `json:"authType"`
	Username       string          `json:"username,omitempty"`
	EnvName        string          `json:"envName,omitempty"`
	Last4          string          `json:"last4,omitempty"`
	Scope          []string        `json:"scope,omitempty"`
	Permissions    *GitPermissions `json:"permissions,omitempty"`
	Detail         string          `json:"detail,omitempty"`
	SignInProvider string          `json:"signInProvider,omitempty"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	LastUsedAt     time.Time       `json:"lastUsedAt,omitempty"`
	TokenExpiresAt time.Time       `json:"tokenExpiresAt,omitempty"`
	SecretSealed   string          `json:"-"`
	RefreshSealed  string          `json:"-"`
}

type AuditEvent struct {
	ID           int64     `json:"id"`
	UserID       string    `json:"-"`
	SessionID    string    `json:"sessionId,omitempty"`
	ConnectionID string    `json:"connectionId,omitempty"`
	Action       string    `json:"action"`
	Detail       string    `json:"detail,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
}

type ConnectionStore interface {
	ListConnections(ctx context.Context, ownerID string) ([]*Connection, error)
	GetConnection(ctx context.Context, ownerID string, id string) (*Connection, error)
	SaveConnection(ctx context.Context, connection *Connection) error
	DeleteConnection(ctx context.Context, ownerID string, id string) error
	TouchConnection(ctx context.Context, id string, at time.Time) error
	AddAuditEvent(ctx context.Context, event AuditEvent) error
	ListAuditEvents(ctx context.Context, ownerID string, connectionID string, limit int) ([]AuditEvent, error)

	SaveSessionToken(ctx context.Context, tokenHash string, sessionID string, userID string, createdAt time.Time) error
	SessionTokenByHash(ctx context.Context, tokenHash string) (sessionID string, userID string, err error)
	DeleteSessionTokens(ctx context.Context, sessionID string) error
}

type connectionState struct {
	store      ConnectionStore
	box        *secretbox.Box
	boxError   string
	httpClient *http.Client

	// sshHosts remembers which other host names (usually the SSH name, such
	// as git.example.com next to forgejo.example.com) a git connection serves.
	sshHostsMu sync.Mutex
	sshHosts   map[string]sshHostCheck
}

type sshHostCheck struct {
	serves    bool
	checkedAt time.Time
}

// sshHostRecheck is how long a "not served here" answer is trusted.
const sshHostRecheck = 10 * time.Minute

// SetConnectionStore enables Keys & connections. box may be nil when the
// master key is missing or storing credentials is turned off; boxError then
// tells the user why.
func (s *Server) SetConnectionStore(store ConnectionStore, box *secretbox.Box, boxError string) {
	s.connections = &connectionState{store: store, box: box, boxError: boxError, httpClient: &http.Client{Timeout: 20 * time.Second}}
}

func (s *Server) connectionsReady() bool {
	return s.connections != nil && s.connections.box != nil
}

func (s *Server) audit(ctx context.Context, event AuditEvent) {
	if s.connections == nil {
		return
	}
	event.CreatedAt = time.Now().UTC()
	if err := s.connections.store.AddAuditEvent(ctx, event); err != nil {
		s.logger.Warn("record audit event", "action", event.Action, "error", err)
	}
}

func lastFour(secret string) string {
	if len(secret) <= 4 {
		return strings.Repeat("•", len(secret))
	}
	return secret[len(secret)-4:]
}

var envNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)

type connectionRequest struct {
	Kind        string          `json:"kind"`
	Provider    string          `json:"provider"`
	Name        string          `json:"name"`
	BaseURL     string          `json:"baseUrl"`
	Token       string          `json:"token"`
	EnvName     string          `json:"envName"`
	Scope       []string        `json:"scope"`
	Permissions *GitPermissions `json:"permissions"`
}

func normalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
		return "", errors.New("enter a URL starting with https:// (or http://)")
	}
	return raw, nil
}

func normalizePermissions(p *GitPermissions) *GitPermissions {
	if p == nil {
		return defaultGitPermissions()
	}
	out := *p
	// Empty, not nil: an empty list means every branch may be pushed, and clients expect an array.
	out.ProtectedBranches = []string{}
	for _, branch := range p.ProtectedBranches {
		branch = strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
		if branch != "" && !slices.Contains(out.ProtectedBranches, branch) {
			out.ProtectedBranches = append(out.ProtectedBranches, branch)
		}
	}
	return &out
}

func (s *Server) requireConnections(w http.ResponseWriter, r *http.Request) (*User, bool) {
	user, ok := s.currentUser(w, r)
	if !ok {
		return nil, false
	}
	if s.connections == nil {
		writeError(w, http.StatusNotFound, "connections are not enabled")
		return nil, false
	}
	return user, true
}

func (s *Server) listConnections(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireConnections(w, r)
	if !ok {
		return
	}
	connections, err := s.connections.store.ListConnections(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list connections")
		return
	}
	if connections == nil {
		connections = []*Connection{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"connections":    connections,
		"storageReady":   s.connectionsReady(),
		"storageError":   s.connections.boxError,
		"modelProviders": sandbox.SecretServices,
	})
}

func (s *Server) createConnection(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireConnections(w, r)
	if !ok {
		return
	}
	if !s.connectionsReady() {
		writeError(w, http.StatusServiceUnavailable, "storing keys is not available: "+s.connections.boxError)
		return
	}
	var req connectionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	id, err := newID("con_")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create connection id")
		return
	}
	now := time.Now().UTC()
	connection := &Connection{ID: id, OwnerID: user.ID, AuthType: "token", CreatedAt: now, UpdatedAt: now}
	if status, err := s.applyConnectionRequest(r.Context(), connection, req, true); err != nil {
		writeError(w, status, err.Error())
		return
	}
	if err := s.connections.store.SaveConnection(r.Context(), connection); err != nil {
		writeError(w, http.StatusInternalServerError, "save connection")
		return
	}
	s.audit(r.Context(), AuditEvent{UserID: user.ID, ConnectionID: connection.ID, Action: "connection.created", Detail: connection.Name})
	writeJSON(w, http.StatusCreated, connection)
}

// applyConnectionRequest validates a create or update and seals the token.
func (s *Server) applyConnectionRequest(ctx context.Context, connection *Connection, req connectionRequest, creating bool) (int, error) {
	token := strings.TrimSpace(req.Token)
	if creating {
		connection.Kind = strings.TrimSpace(req.Kind)
		connection.Provider = strings.ToLower(strings.TrimSpace(req.Provider))
		if token == "" && connection.Kind != ConnectionMCP {
			return http.StatusBadRequest, errors.New("a key or token is required")
		}
	}
	if len(token) > 8192 || strings.ContainsAny(token, "\r\n") {
		return http.StatusBadRequest, errors.New("the token must be a single line")
	}
	if name := strings.Join(strings.Fields(req.Name), " "); name != "" {
		if len([]rune(name)) > 80 {
			return http.StatusBadRequest, errors.New("name must be at most 80 characters")
		}
		connection.Name = name
	}
	connection.Scope = nil
	for _, id := range req.Scope {
		if id = strings.TrimSpace(id); id != "" {
			connection.Scope = append(connection.Scope, id)
		}
	}
	switch connection.Kind {
	case ConnectionModel:
		if !slices.Contains(sandbox.SecretServices, connection.Provider) {
			return http.StatusBadRequest, errors.New("unsupported model provider")
		}
		if connection.Name == "" {
			connection.Name = connection.Provider
		}
	case ConnectionGit:
		if creating {
			base, err := normalizeBaseURL(req.BaseURL)
			if err != nil {
				return http.StatusBadRequest, err
			}
			connection.BaseURL = base
			if connection.Provider == "" {
				discovered := s.discoverGitHost(ctx, base)
				connection.Provider = discovered.Provider
			}
			if !slices.Contains(gitProviders, connection.Provider) {
				return http.StatusBadRequest, errors.New("could not tell which git host this is; choose Forgejo, Gitea, GitHub or GitLab")
			}
		}
		if req.Permissions != nil || creating {
			connection.Permissions = normalizePermissions(req.Permissions)
		}
		if token != "" {
			username, detail, err := s.testGitToken(ctx, connection.Provider, connection.BaseURL, token)
			if err != nil {
				return http.StatusBadRequest, fmt.Errorf("the token did not work: %w", err)
			}
			connection.Username, connection.Detail = username, detail
		}
		if connection.Name == "" {
			if parsed, err := url.Parse(connection.BaseURL); err == nil {
				connection.Name = parsed.Host
			}
		}
	case ConnectionMCP:
		if creating {
			base, err := normalizeBaseURL(req.BaseURL)
			if err != nil {
				return http.StatusBadRequest, err
			}
			connection.BaseURL = base
		}
		if connection.Name == "" {
			return http.StatusBadRequest, errors.New("give the MCP server a short name, such as linear")
		}
		if !regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`).MatchString(connection.Name) {
			return http.StatusBadRequest, errors.New("MCP server names use lowercase letters, digits and dashes, such as linear")
		}
	case ConnectionEnv:
		envName := strings.TrimSpace(req.EnvName)
		if envName == "" {
			envName = connection.EnvName
		}
		if !envNamePattern.MatchString(envName) {
			return http.StatusBadRequest, errors.New("variable names use capital letters, digits and underscores, such as SENTRY_AUTH_TOKEN")
		}
		connection.EnvName = envName
		if connection.Name == "" {
			connection.Name = envName
		}
	default:
		return http.StatusBadRequest, errors.New("kind must be model, git, mcp or env")
	}
	if token != "" {
		sealed, err := s.connections.box.Seal(token, connection.ID)
		if err != nil {
			return http.StatusInternalServerError, errors.New("encrypt token")
		}
		connection.SecretSealed, connection.Last4, connection.AuthType = sealed, lastFour(token), "token"
		connection.RefreshSealed, connection.TokenExpiresAt = "", time.Time{}
	}
	return 0, nil
}

func (s *Server) updateConnection(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireConnections(w, r)
	if !ok {
		return
	}
	connection, err := s.connections.store.GetConnection(r.Context(), user.ID, r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "connection not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "find connection")
		return
	}
	var req connectionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if strings.TrimSpace(req.Token) != "" && !s.connectionsReady() {
		writeError(w, http.StatusServiceUnavailable, "storing keys is not available: "+s.connections.boxError)
		return
	}
	if status, err := s.applyConnectionRequest(r.Context(), connection, req, false); err != nil {
		writeError(w, status, err.Error())
		return
	}
	connection.UpdatedAt = time.Now().UTC()
	if err := s.connections.store.SaveConnection(r.Context(), connection); err != nil {
		writeError(w, http.StatusInternalServerError, "save connection")
		return
	}
	s.audit(r.Context(), AuditEvent{UserID: user.ID, ConnectionID: connection.ID, Action: "connection.updated", Detail: connection.Name})
	writeJSON(w, http.StatusOK, connection)
}

func (s *Server) deleteConnection(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireConnections(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.connections.store.DeleteConnection(r.Context(), user.ID, id); errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "connection not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "delete connection")
		return
	}
	s.audit(r.Context(), AuditEvent{UserID: user.ID, ConnectionID: id, Action: "connection.deleted"})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testConnection(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireConnections(w, r)
	if !ok {
		return
	}
	connection, err := s.connections.store.GetConnection(r.Context(), user.ID, r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "connection not found")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "find connection")
		return
	}
	secret, err := s.connectionSecret(r.Context(), connection)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	switch connection.Kind {
	case ConnectionGit:
		username, detail, err := s.testGitToken(r.Context(), connection.Provider, connection.BaseURL, secret)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": fmt.Sprintf("Signed in as %s · %s", username, detail)})
	case ConnectionMCP:
		status, err := s.probeMCP(r.Context(), connection.BaseURL, secret)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": status < 400, "message": fmt.Sprintf("The server answered with HTTP %d", status)})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Stored. It is added to new sandboxes."})
	}
}

func (s *Server) listAuditEvents(w http.ResponseWriter, r *http.Request) {
	user, ok := s.requireConnections(w, r)
	if !ok {
		return
	}
	events, err := s.connections.store.ListAuditEvents(r.Context(), user.ID, r.URL.Query().Get("connection"), 50)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list activity")
		return
	}
	if events == nil {
		events = []AuditEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// connectionSecret decrypts a connection's token, refreshing OAuth tokens
// that have expired.
func (s *Server) connectionSecret(ctx context.Context, connection *Connection) (string, error) {
	if !s.connectionsReady() {
		return "", errors.New("stored keys are unavailable: " + s.connections.boxError)
	}
	if connection.AuthType == "oauth" && !connection.TokenExpiresAt.IsZero() && time.Until(connection.TokenExpiresAt) < time.Minute && connection.RefreshSealed != "" {
		if err := s.refreshOAuthConnection(ctx, connection); err != nil {
			return "", fmt.Errorf("refresh sign-in token: %w", err)
		}
	}
	secret, err := s.connections.box.Open(connection.SecretSealed, connection.ID)
	if err != nil {
		return "", err
	}
	return secret, nil
}

// --- git hosts ---------------------------------------------------------------

type discoveredHost struct {
	Provider  string `json:"provider,omitempty"`
	Version   string `json:"version,omitempty"`
	TokenURL  string `json:"tokenUrl,omitempty"`
	Scopes    string `json:"scopes,omitempty"`
	Reachable bool   `json:"reachable"`
	Message   string `json:"message,omitempty"`
}

func (s *Server) discoverConnection(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireConnections(w, r); !ok {
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	base, err := normalizeBaseURL(req.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.discoverGitHost(r.Context(), base))
}

func (s *Server) getJSON(ctx context.Context, endpoint string, header string, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	resp, err := s.connections.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(body, out); err != nil {
			return resp.StatusCode, fmt.Errorf("unexpected answer from %s", endpoint)
		}
	}
	return resp.StatusCode, nil
}

// discoverGitHost recognises Forgejo, Gitea, GitHub and GitLab from their APIs.
func (s *Server) discoverGitHost(ctx context.Context, base string) discoveredHost {
	parsed, _ := url.Parse(base)
	if parsed != nil && (parsed.Host == "github.com" || parsed.Host == "www.github.com") {
		return discoveredHost{Provider: "github", Reachable: true, TokenURL: "https://github.com/settings/tokens?type=beta", Scopes: "Contents: read and write, Pull requests: read and write, Issues: read and write"}
	}
	var version struct {
		Version string `json:"version"`
	}
	if status, err := s.getJSON(ctx, base+"/api/v1/version", "", &version); err == nil && status == http.StatusOK && version.Version != "" {
		provider := "gitea"
		if strings.Contains(strings.ToLower(version.Version), "forgejo") || strings.Contains(version.Version, "+gitea-") {
			provider = "forgejo"
		}
		label := "Forgejo"
		if provider == "gitea" {
			label = "Gitea"
		}
		return discoveredHost{Provider: provider, Version: label + " " + strings.Split(version.Version, "+")[0], Reachable: true, TokenURL: base + "/user/settings/applications", Scopes: "read:user, write:repository, write:issue"}
	}
	if status, err := s.getJSON(ctx, base+"/api/v4/version", "", nil); err == nil && (status == http.StatusOK || status == http.StatusUnauthorized) {
		return discoveredHost{Provider: "gitlab", Version: "GitLab", Reachable: true, TokenURL: base + "/-/user_settings/personal_access_tokens", Scopes: "api, write_repository"}
	}
	if status, err := s.getJSON(ctx, base+"/api/v3/meta", "", nil); err == nil && status == http.StatusOK {
		return discoveredHost{Provider: "github", Version: "GitHub Enterprise", Reachable: true, Scopes: "repo, admin:repo_hook"}
	}
	if _, err := s.getJSON(ctx, base, "", nil); err != nil {
		return discoveredHost{Message: "Anvil could not reach " + base + ": " + err.Error()}
	}
	return discoveredHost{Reachable: true, Message: "Reachable, but not recognised as Forgejo, Gitea, GitHub or GitLab"}
}

func gitAPIBase(provider, base string) string {
	switch provider {
	case "github":
		if strings.Contains(base, "://github.com") {
			return "https://api.github.com"
		}
		return base + "/api/v3"
	case "gitlab":
		return base + "/api/v4"
	}
	return base + "/api/v1"
}

func gitAPIHeader(provider, token string) string {
	switch provider {
	case "github", "gitlab":
		return "Bearer " + token
	}
	return "token " + token
}

// gitBasicAuth authenticates git over HTTP with a token.
func gitBasicAuth(provider, username, token string) string {
	user := username
	switch provider {
	case "github":
		user = "x-access-token"
	case "gitlab":
		user = "oauth2"
	}
	if user == "" {
		user = "anvil"
	}
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+token))
}

func (s *Server) testGitToken(ctx context.Context, provider, base, token string) (string, string, error) {
	var user struct {
		Login    string `json:"login"`
		Username string `json:"username"`
	}
	endpoint := gitAPIBase(provider, base) + "/user"
	status, err := s.getJSON(ctx, endpoint, gitAPIHeader(provider, token), &user)
	if err != nil {
		return "", "", err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return "", "", errors.New("the host refused the token")
	}
	if status != http.StatusOK {
		return "", "", fmt.Errorf("the host answered HTTP %d", status)
	}
	name := user.Login
	if name == "" {
		name = user.Username
	}
	if name == "" {
		return "", "", errors.New("the host did not say who the token belongs to")
	}
	detail := map[string]string{"forgejo": "Forgejo", "gitea": "Gitea", "github": "GitHub", "gitlab": "GitLab"}[provider]
	return name, detail, nil
}

func (s *Server) probeMCP(ctx context.Context, endpoint, token string) (int, error) {
	body := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"anvil","version":"1"}}}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.connections.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

// repoLocation splits a clone URL into host (without port) and repository path.
func repoLocation(raw string) (host string, repoPath string) {
	raw = strings.TrimSpace(raw)
	if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
		return strings.ToLower(parsed.Hostname()), strings.Trim(parsed.Path, "/")
	}
	// scp-like: git@host:owner/repo.git
	if at := strings.Index(raw, "@"); at >= 0 {
		rest := raw[at+1:]
		if colon := strings.Index(rest, ":"); colon > 0 {
			return strings.ToLower(rest[:colon]), strings.Trim(rest[colon+1:], "/")
		}
	}
	return "", ""
}

func hostOf(base string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func (c *Connection) inScope(sessionID string) bool {
	return len(c.Scope) == 0 || (sessionID != "" && slices.Contains(c.Scope, sessionID))
}

// gitConnectionFor finds the owner's git connection for a repository host.
func (s *Server) gitConnectionFor(ctx context.Context, ownerID, sessionID, repoURL string) (*Connection, error) {
	if s.connections == nil || ownerID == "" {
		return nil, nil
	}
	host, _ := repoLocation(repoURL)
	if host == "" {
		return nil, nil
	}
	connections, err := s.connections.store.ListConnections(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	for _, connection := range connections {
		if connection.Kind == ConnectionGit && hostOf(connection.BaseURL) == host && connection.inScope(sessionID) {
			return connection, nil
		}
	}
	// No connection has this host name. Forgejo, Gitea and GitLab often serve
	// SSH under another name (git.example.com next to forgejo.example.com),
	// so ask each connected host whether this repository's SSH address is its own.
	for _, connection := range connections {
		if connection.Kind == ConnectionGit && connection.inScope(sessionID) && s.servesSSHHost(ctx, connection, repoURL) {
			return connection, nil
		}
	}
	return nil, nil
}

// servesSSHHost reports whether connection's host gives repoURL's host name as
// the SSH address of that repository. Answers are cached per connection and host.
func (s *Server) servesSSHHost(ctx context.Context, connection *Connection, repoURL string) bool {
	host, repoPath := repoLocation(repoURL)
	repoPath = strings.TrimSuffix(repoPath, ".git")
	if host == "" || repoPath == "" || !strings.Contains(repoPath, "/") {
		return false
	}
	var endpoint string
	switch connection.Provider {
	case "forgejo", "gitea":
		owner, name, _ := strings.Cut(repoPath, "/")
		if strings.Contains(name, "/") {
			return false
		}
		endpoint = gitAPIBase(connection.Provider, connection.BaseURL) + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
	case "gitlab":
		endpoint = gitAPIBase(connection.Provider, connection.BaseURL) + "/projects/" + url.PathEscape(repoPath)
	default:
		return false
	}
	state := s.connections
	key := connection.ID + "\x00" + host
	state.sshHostsMu.Lock()
	check, known := state.sshHosts[key]
	state.sshHostsMu.Unlock()
	if known && (check.serves || time.Since(check.checkedAt) < sshHostRecheck) {
		return check.serves
	}
	token, err := s.connectionSecret(ctx, connection)
	if err != nil {
		return false
	}
	var repo struct {
		SSHURL       string `json:"ssh_url"`
		SSHURLToRepo string `json:"ssh_url_to_repo"`
	}
	status, err := s.getJSON(ctx, endpoint, gitAPIHeader(connection.Provider, token), &repo)
	if err != nil {
		return false // unreachable: ask again next time
	}
	sshURL := repo.SSHURL
	if sshURL == "" {
		sshURL = repo.SSHURLToRepo
	}
	sshHost, _ := repoLocation(sshURL)
	serves := status == http.StatusOK && sshHost == host
	state.sshHostsMu.Lock()
	if state.sshHosts == nil {
		state.sshHosts = map[string]sshHostCheck{}
	}
	state.sshHosts[key] = sshHostCheck{serves: serves, checkedAt: time.Now()}
	state.sshHostsMu.Unlock()
	if serves {
		s.logger.Info("git connection also serves another host name", "connection_id", connection.ID, "host", host)
	}
	return serves
}

// rewritePrefixes are the clone URL forms that should go to base instead.
// servesRepo says the connection serves repoURL under another host name (see
// servesSSHHost), so repoURL's own prefix is rewritten too.
func rewritePrefixes(base, repoURL string, servesRepo bool) []string {
	host := hostOf(base)
	prefixes := []string{"ssh://git@" + host + "/", "git@" + host + ":", "https://" + host + "/", "http://" + host + "/"}
	add := func(prefix string) {
		if !slices.Contains(prefixes, prefix) {
			prefixes = append(prefixes, prefix)
		}
	}
	repoHost, _ := repoLocation(repoURL)
	if repoHost == "" || (repoHost != host && !servesRepo) {
		return prefixes
	}
	if parsed, err := url.Parse(strings.TrimSpace(repoURL)); err == nil && parsed.Host != "" {
		exact := parsed.Scheme + "://"
		if parsed.User != nil {
			exact += parsed.User.Username() + "@"
		}
		add(exact + parsed.Host + "/")
	} else if at := strings.Index(repoURL, "@"); at >= 0 {
		// scp-like: git@host:owner/repo.git
		add(strings.TrimSpace(repoURL[:at]) + "@" + repoHost + ":")
	}
	return prefixes
}

// gitContext returns ctx carrying the owner's git host credentials for the
// repository, when they have connected that host.
func (s *Server) gitContext(ctx context.Context, ownerID, sessionID, repoURL string) context.Context {
	connection, err := s.gitConnectionFor(ctx, ownerID, sessionID, repoURL)
	if err != nil || connection == nil {
		if s.mustUseOwnGit(ctx, ownerID) {
			return gitpkg.WithCredentials(ctx, &gitpkg.Credentials{DenyServerAccess: true})
		}
		return ctx
	}
	token, err := s.connectionSecret(ctx, connection)
	if err != nil {
		s.logger.Warn("git connection token unavailable", "connection_id", connection.ID, "error", err)
		if s.mustUseOwnGit(ctx, ownerID) {
			return gitpkg.WithCredentials(ctx, &gitpkg.Credentials{DenyServerAccess: true})
		}
		return ctx
	}
	return gitpkg.WithCredentials(ctx, &gitpkg.Credentials{BaseURL: connection.BaseURL + "/", Rewrites: rewritePrefixes(connection.BaseURL, repoURL, true), Header: "Authorization: " + gitBasicAuth(connection.Provider, connection.Username, token)})
}

var errNoOwnForgejo = errors.New("opening a pull request needs your own git host connection for this repository; connect it under Settings → Keys & connections")

// gitHostAccess is a git host API address, token and provider.
type gitHostAccess struct {
	Provider, BaseURL, Token string
}

// ownGitHost returns the API access of ownerID's own connection for the
// repository (Forgejo, Gitea, GitLab or GitHub), when they have one.
func (s *Server) ownGitHost(ctx context.Context, ownerID, sessionID, repoURL string) (gitHostAccess, bool) {
	connection, err := s.gitConnectionFor(ctx, ownerID, sessionID, repoURL)
	if err != nil || connection == nil || !slices.Contains(forge.Providers, connection.Provider) {
		return gitHostAccess{}, false
	}
	token, err := s.connectionSecret(ctx, connection)
	if err != nil {
		return gitHostAccess{}, false
	}
	return gitHostAccess{Provider: connection.Provider, BaseURL: connection.BaseURL, Token: token}, true
}

// ownForgejo is ownGitHost for callers that only need the address and token.
func (s *Server) ownForgejo(ctx context.Context, ownerID, sessionID, repoURL string) (string, string, bool) {
	access, ok := s.ownGitHost(ctx, ownerID, sessionID, repoURL)
	return access.BaseURL, access.Token, ok
}

// gitHost returns the API client and repository for repoURL, acting as
// ownerID: their own connection, or for administrators (and without
// accounts) the server's Forgejo token.
func (s *Server) gitHost(ctx context.Context, ownerID, sessionID, repoURL string) (forge.Host, forge.Repository, error) {
	var client *http.Client
	if s.connections != nil {
		client = s.connections.httpClient
	}
	if access, ok := s.ownGitHost(ctx, ownerID, sessionID, repoURL); ok {
		host, err := forge.NewHost(access.Provider, access.BaseURL, access.Token, client)
		if err != nil {
			return nil, forge.Repository{}, err
		}
		repo, err := forge.RepositoryAt(access.BaseURL, repoURL)
		return host, repo, err
	}
	if s.mustUseOwnGit(ctx, ownerID) {
		return nil, forge.Repository{}, errors.New("no git host connection covers this repository; connect it under Settings → Keys & connections")
	}
	baseURL, token := os.Getenv("ANVIL_FORGEJO_URL"), os.Getenv("ANVIL_FORGEJO_TOKEN")
	if baseURL == "" || token == "" {
		return nil, forge.Repository{}, errors.New("no git host connection covers this repository; connect it under Settings → Keys & connections")
	}
	host, err := forge.NewHost("forgejo", baseURL, token, client)
	if err != nil {
		return nil, forge.Repository{}, err
	}
	repo, err := forge.RepositoryAt(baseURL, repoURL)
	return host, repo, err
}

// sessionForgejo makes a session publish open its pull request with the
// owner's own git host connection. Members never use the server's token: it
// returns errNoOwnForgejo when they have no connection.
func (s *Server) sessionForgejo(ctx context.Context, session *Session, req *PublishSessionRequest) error {
	if strings.TrimSpace(req.ForgejoToken) != "" {
		return nil
	}
	// The workspace owner's own connection opens the pull request, on
	// whichever host it is, as for tasks.
	if access, ok := s.ownGitHost(ctx, session.OwnerID, session.ID, session.RepositoryURL); ok {
		req.ForgeProvider, req.ForgejoURL, req.ForgejoToken = access.Provider, access.BaseURL, access.Token
		return nil
	}
	if !s.mustUseOwnGit(ctx, session.OwnerID) {
		return nil
	}
	// A member without a connection never gets the server's token, at any
	// address they name.
	req.ForgeProvider, req.ForgejoURL = "", ""
	if req.CreatePR {
		return errNoOwnForgejo
	}
	return nil
}

// mustUseOwnGit reports whether ownerID may not use the server's git access.
func (s *Server) mustUseOwnGit(ctx context.Context, ownerID string) bool {
	if !s.authEnabled() || s.connections == nil || ownerID == "" {
		return false
	}
	user, err := s.auth.store.UserByID(ctx, ownerID)
	return err != nil || !user.IsAdmin()
}

// requireGitAccess stops members from using the server's own git access:
// they need their own connection for the repository's host.
func (s *Server) requireGitAccess(w http.ResponseWriter, r *http.Request, repoURL string) bool {
	if !s.authEnabled() || s.connections == nil || strings.TrimSpace(repoURL) == "" {
		return true
	}
	user := UserFrom(r.Context())
	if user.IsAdmin() {
		return true
	}
	connection, err := s.gitConnectionFor(r.Context(), user.ID, "", repoURL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "check git access")
		return false
	}
	if connection == nil {
		host, _ := repoLocation(repoURL)
		writeError(w, http.StatusForbidden, "connect your account on "+host+" first: Settings → Keys & connections → Connect git host")
		return false
	}
	return true
}

// forgeHost returns the API client for a git connection.
func (s *Server) forgeHost(ctx context.Context, connection *Connection) (forge.Host, error) {
	token, err := s.connectionSecret(ctx, connection)
	if err != nil {
		return nil, err
	}
	return forge.NewHost(connection.Provider, connection.BaseURL, token, s.connections.httpClient)
}

// RepositoryWarning tells the user why a connection's repositories are missing.
type RepositoryWarning struct {
	Source  string `json:"source"`
	Message string `json:"message"`
}

// repositoryPages caps how many pages of 100 are read from GitHub and GitLab.
const repositoryPages = 10

// userRepositories lists repositories from the user's own git connections.
// Clone URLs are the HTTPS ones: the connection's token works over HTTPS on
// every platform, whether or not the host's SSH is reachable from Anvil.
// A connection whose listing fails is reported as a warning, not dropped silently.
func (s *Server) userRepositories(ctx context.Context, ownerID string) ([]PublicRepository, []RepositoryWarning, error) {
	connections, err := s.connections.store.ListConnections(ctx, ownerID)
	if err != nil {
		return nil, nil, err
	}
	var repos []PublicRepository
	var warnings []RepositoryWarning
	for _, connection := range connections {
		if connection.Kind != ConnectionGit {
			continue
		}
		source := connectionSource(connection)
		add := func(fullName, cloneURL, htmlURL string) {
			repos = append(repos, PublicRepository{FullName: fullName, CloneURL: cloneURL, HTMLURL: htmlURL, Source: source, Provider: connection.Provider})
		}
		warn := func(err error) {
			s.logger.Warn("list repositories", "connection_id", connection.ID, "provider", connection.Provider, "error", err)
			warnings = append(warnings, RepositoryWarning{Source: source, Message: err.Error()})
		}
		token, err := s.connectionSecret(ctx, connection)
		if err != nil {
			warn(err)
			continue
		}
		switch connection.Provider {
		case "forgejo", "gitea":
			client, err := forge.NewForgejo(connection.BaseURL, token, s.connections.httpClient)
			if err != nil {
				warn(err)
				continue
			}
			list, err := client.ListRepositories(ctx)
			if err != nil {
				warn(err)
				continue
			}
			for _, repo := range list {
				add(repo.FullName, firstNonEmptyString(repo.HTTPSURL, repo.CloneURL), repo.HTMLURL)
			}
		case "github":
			err := s.listRepositoryPages(ctx, connection.Provider, gitAPIBase("github", connection.BaseURL)+"/user/repos?per_page=100&sort=pushed", token, func(page []byte) (int, error) {
				var list []struct {
					FullName string `json:"full_name"`
					CloneURL string `json:"clone_url"`
					SSHURL   string `json:"ssh_url"`
					HTMLURL  string `json:"html_url"`
				}
				if err := json.Unmarshal(page, &list); err != nil {
					return 0, err
				}
				for _, repo := range list {
					add(repo.FullName, firstNonEmptyString(repo.CloneURL, repo.SSHURL), repo.HTMLURL)
				}
				return len(list), nil
			})
			if err != nil {
				warn(err)
			}
		case "gitlab":
			err := s.listRepositoryPages(ctx, connection.Provider, gitAPIBase("gitlab", connection.BaseURL)+"/projects?membership=true&simple=true&per_page=100&order_by=last_activity_at", token, func(page []byte) (int, error) {
				var list []struct {
					PathWithNamespace string `json:"path_with_namespace"`
					HTTPURL           string `json:"http_url_to_repo"`
					SSHURL            string `json:"ssh_url_to_repo"`
					WebURL            string `json:"web_url"`
				}
				if err := json.Unmarshal(page, &list); err != nil {
					return 0, err
				}
				for _, repo := range list {
					add(repo.PathWithNamespace, firstNonEmptyString(repo.HTTPURL, repo.SSHURL), repo.WebURL)
				}
				return len(list), nil
			})
			if err != nil {
				warn(err)
			}
		}
	}
	return repos, warnings, nil
}

// connectionSource names where a connection's repositories come from: its
// host, so two accounts on one host still group together.
func connectionSource(connection *Connection) string {
	if parsed, err := url.Parse(connection.BaseURL); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	return connection.Name
}

// listRepositoryPages reads a paginated GitHub or GitLab listing, 100 per
// page, until a short page or repositoryPages. decode returns the page's size.
func (s *Server) listRepositoryPages(ctx context.Context, provider, endpoint, token string, decode func([]byte) (int, error)) error {
	for page := 1; page <= repositoryPages; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"&page="+strconv.Itoa(page), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Authorization", gitAPIHeader(provider, token))
		resp, err := s.connections.httpClient.Do(req)
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return repositoryAccessError(provider, resp.StatusCode)
		}
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("the host answered HTTP %d", resp.StatusCode)
		}
		n, err := decode(body)
		if err != nil {
			return errors.New("the host's repository list could not be read")
		}
		if n < 100 {
			return nil
		}
	}
	return nil
}

// repositoryAccessError explains a refused listing. Git can still work then:
// pushing needs only repository scopes, listing needs API access.
func repositoryAccessError(provider string, status int) error {
	switch provider {
	case "gitlab":
		return fmt.Errorf("GitLab refused to list projects (HTTP %d); git still works, but the token needs the read_api or api scope", status)
	case "github":
		return fmt.Errorf("GitHub refused to list repositories (HTTP %d); give the token read access to repository metadata", status)
	}
	return fmt.Errorf("the host refused to list repositories (HTTP %d)", status)
}

// branchProtected reports whether pushing to ref is blocked by permissions.
func branchProtected(p *GitPermissions, ref string) bool {
	if strings.HasPrefix(ref, "refs/tags/") {
		return !p.Tags
	}
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok {
		return true
	}
	for _, pattern := range p.ProtectedBranches {
		if matched, _ := path.Match(pattern, branch); matched || pattern == branch {
			return true
		}
	}
	return false
}
