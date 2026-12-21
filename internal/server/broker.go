package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"anvil/internal/safefs"
	"anvil/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The credential broker lets agents use their owner's connections without the
// secrets entering the sandbox. Each session gets a session token; the
// sandbox's git and MCP clients send it to Anvil, which checks the rules,
// adds the real credentials and forwards the request.

const sessionTokenPrefix = "ast_"

type brokerCaller struct {
	session *Session
	user    *User
}

// SandboxAccess is what Anvil configures inside a session's sandbox.
type SandboxAccess struct {
	SessionID    string
	SandboxName  string
	Agent        string
	BrokerURL    string
	Token        string
	GitRewrites  []GitRewrite
	MCPServers   []SandboxMCPServer
	Env          map[string]string
	ModelSecrets map[string]string
}

type GitRewrite struct {
	To   string
	From []string
}

type SandboxMCPServer struct {
	Name string
	URL  string
}

// SandboxConfigurator applies SandboxAccess inside a sandbox (sbx exec).
type SandboxConfigurator func(ctx context.Context, access SandboxAccess) error

func (s *Server) SetSandboxConfigurator(configurator SandboxConfigurator) {
	s.sandboxConfigurator = configurator
}

// brokerURL is how sandboxes reach Anvil.
func brokerURL() string {
	if configured := strings.TrimRight(strings.TrimSpace(os.Getenv("ANVIL_SANDBOX_URL")), "/"); configured != "" {
		return configured
	}
	port := "8080"
	if address := strings.TrimSpace(os.Getenv("ANVIL_SERVE_ADDRESS")); address != "" {
		if i := strings.LastIndex(address, ":"); i >= 0 && i < len(address)-1 {
			port = address[i+1:]
		}
	}
	return "http://host.docker.internal:" + port
}

// --- sandbox preparation -------------------------------------------------------

type sandboxReadyKey struct{}

// withSandboxReady attaches a hook that session creators call once the
// sandbox exists and before agents start, via SandboxReady.
func withSandboxReady(ctx context.Context, hook func(context.Context, string)) context.Context {
	return context.WithValue(ctx, sandboxReadyKey{}, hook)
}

// SandboxReady tells Anvil a session's sandbox exists, so it can configure the
// owner's connections in it before the agent starts.
func SandboxReady(ctx context.Context, workspacePath string) {
	if hook, ok := ctx.Value(sandboxReadyKey{}).(func(context.Context, string)); ok && hook != nil {
		hook(ctx, workspacePath)
	}
}

// sessionContext prepares a context for creating or restoring a session: the
// owner's git credentials and the sandbox-ready hook.
func (s *Server) sessionContext(ctx context.Context, sessionID string) context.Context {
	session := s.sessionSnapshot(sessionID)
	if session == nil {
		return ctx
	}
	return withSandboxReady(s.gitContext(ctx, session.OwnerID, session.ID, session.RepositoryURL), s.sandboxReadyHook(sessionID))
}

func (s *Server) sandboxReadyHook(sessionID string) func(context.Context, string) {
	return func(ctx context.Context, workspacePath string) {
		if workspacePath != "" {
			s.updateSession(sessionID, func(current *Session) {
				if current.WorkspacePath == "" {
					current.WorkspacePath = workspacePath
				}
			})
		}
		if session := s.sessionSnapshot(sessionID); session != nil && session.WorkspacePath != "" {
			name, guide := s.environmentGuideFor(session)
			if err := writeInstructionBlock(session.WorkspacePath, "environment", environmentBlock(name, guide)); err != nil {
				s.logger.Warn("write environment guide", "session_id", sessionID, "error", err)
			}
		}
		if err := s.PrepareSandbox(ctx, sessionID); err != nil {
			s.logger.Warn("configure sandbox connections", "session_id", sessionID, "error", err)
		}
	}
}

// PrepareSandbox issues a fresh session token and configures git, MCP, tool
// tokens and model keys inside the session's sandbox.
func (s *Server) PrepareSandbox(ctx context.Context, sessionID string) error {
	session := s.sessionSnapshot(sessionID)
	if session == nil || session.OwnerID == "" || s.connections == nil || s.sandboxConfigurator == nil {
		return nil
	}
	connections, err := s.connections.store.ListConnections(ctx, session.OwnerID)
	if err != nil {
		return err
	}
	token, err := s.issueSessionToken(ctx, session)
	if err != nil {
		return err
	}
	base := brokerURL()
	access := SandboxAccess{SessionID: session.ID, SandboxName: sandboxNameFor(session), Agent: session.Agent, BrokerURL: base, Token: token, Env: map[string]string{}, ModelSecrets: map[string]string{}}
	access.MCPServers = append(access.MCPServers, SandboxMCPServer{Name: "anvil", URL: base + "/broker/mcp"})
	// The connection that serves this repository, possibly under another host name.
	repoConnection, _ := s.gitConnectionFor(ctx, session.OwnerID, session.ID, session.RepositoryURL)
	var summary []string
	for _, connection := range connections {
		if !connection.inScope(session.ID) {
			continue
		}
		switch connection.Kind {
		case ConnectionGit:
			access.GitRewrites = append(access.GitRewrites, GitRewrite{To: base + "/broker/git/" + connection.ID + "/", From: rewritePrefixes(connection.BaseURL, session.RepositoryURL, repoConnection != nil && repoConnection.ID == connection.ID)})
			summary = append(summary, gitInstructions(connection))
		case ConnectionMCP:
			access.MCPServers = append(access.MCPServers, SandboxMCPServer{Name: connection.Name, URL: base + "/broker/mcp-proxy/" + connection.ID})
			summary = append(summary, fmt.Sprintf("- MCP server `%s` is connected; its tools are available to you.", connection.Name))
		case ConnectionEnv, ConnectionModel:
			secret, err := s.connectionSecret(ctx, connection)
			if err != nil {
				s.logger.Warn("connection secret unavailable", "connection_id", connection.ID, "error", err)
				continue
			}
			if connection.Kind == ConnectionEnv {
				access.Env[connection.EnvName] = secret
				summary = append(summary, fmt.Sprintf("- `%s` is set in your shell for the %s tool.", connection.EnvName, connection.Name))
			} else {
				access.ModelSecrets[connection.Provider] = secret
			}
		}
	}
	if err := s.sandboxConfigurator(ctx, access); err != nil {
		return err
	}
	if session.WorkspacePath != "" {
		if err := writeConnectionInstructions(session.WorkspacePath, summary); err != nil {
			s.logger.Warn("write connection instructions", "session_id", session.ID, "error", err)
		}
	}
	return nil
}

func sandboxNameFor(session *Session) string {
	if session.Sandbox != nil && session.Sandbox.Name != "" {
		return session.Sandbox.Name
	}
	return "anvil-" + session.ID
}

func gitInstructions(connection *Connection) string {
	p := connection.Permissions
	if p == nil {
		p = defaultGitPermissions()
	}
	host := hostOf(connection.BaseURL)
	lines := []string{fmt.Sprintf("- Git host `%s` (%s) is connected. Use plain `git fetch`, `git commit` and `git push`; Anvil adds the credentials.", host, connection.Provider)}
	if p.Push {
		protected := strings.Join(p.ProtectedBranches, "`, `")
		if protected != "" {
			lines = append(lines, fmt.Sprintf("  Push your work to a new branch (for example `anvil/<short-topic>`). Pushing to `%s` is blocked.", protected))
		}
	} else {
		lines = append(lines, "  Pushing is turned off for this connection.")
	}
	if p.MergeRequests && (connection.Provider == "forgejo" || connection.Provider == "gitea") {
		lines = append(lines, "  After pushing, open a merge request with the `create_merge_request` tool of the `anvil` MCP server. Use `merge_request_status` and `list_merge_request_comments` to follow up on review and CI.")
	}
	return strings.Join(lines, "\n")
}

// writeConnectionInstructions adds a "Connections" section to the agent
// instructions in .git, so agents know what they can use.
func writeConnectionInstructions(workspacePath string, lines []string) error {
	body := ""
	if len(lines) > 0 {
		body = "## Connections\n\n" + strings.Join(lines, "\n")
	}
	return writeInstructionBlock(workspacePath, "connections", body)
}

func environmentBlock(name, guide string) string {
	if strings.TrimSpace(guide) == "" {
		return ""
	}
	return "## Environment: " + name + "\n\n" + strings.TrimSpace(guide)
}

// writeInstructionBlock replaces one marked section of the agent instructions
// in .git (layers: Anvil's rules, environment guide, connections).
func writeInstructionBlock(workspacePath, name, body string) error {
	path := filepath.Join(workspacePath, ".git", workspace.AgentInstructionsFilename)
	current, err := safefs.ReadGitFile(path, 1<<20)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	pattern := regexp.MustCompile(`(?s)\n?<!-- anvil:` + name + ` -->.*<!-- /anvil:` + name + ` -->\n?`)
	text := pattern.ReplaceAllString(string(current), "\n")
	if strings.TrimSpace(body) != "" {
		text = strings.TrimRight(text, "\n") + "\n\n<!-- anvil:" + name + " -->\n" + body + "\n<!-- /anvil:" + name + " -->\n"
	}
	return safefs.WriteGitFile(path, []byte(text), 0o644)
}

func (s *Server) issueSessionToken(ctx context.Context, session *Session) (string, error) {
	secret, err := randomToken(32)
	if err != nil {
		return "", err
	}
	token := sessionTokenPrefix + secret
	if err := s.connections.store.DeleteSessionTokens(ctx, session.ID); err != nil {
		return "", err
	}
	if err := s.connections.store.SaveSessionToken(ctx, hashToken(token), session.ID, session.OwnerID, time.Now().UTC()); err != nil {
		return "", err
	}
	return token, nil
}

// revokeSessionTokens ends a session's access when it stops or is deleted.
func (s *Server) revokeSessionTokens(sessionID string) {
	if s.connections == nil {
		return
	}
	if err := s.connections.store.DeleteSessionTokens(context.Background(), sessionID); err != nil {
		s.logger.Warn("revoke session tokens", "session_id", sessionID, "error", err)
	}
	s.brokerServers.Delete(sessionID)
}

// --- broker authentication -------------------------------------------------------

func (s *Server) brokerCallerFor(r *http.Request) (*brokerCaller, error) {
	if s.connections == nil || !s.authEnabled() {
		return nil, errors.New("the credential broker is not enabled")
	}
	header := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		// git sends credentials as Basic auth when configured through a helper.
		if _, password, basic := r.BasicAuth(); basic {
			token, ok = password, true
		}
	}
	token = strings.TrimSpace(token)
	if !ok || !strings.HasPrefix(token, sessionTokenPrefix) {
		return nil, errors.New("missing session token")
	}
	sessionID, userID, err := s.connections.store.SessionTokenByHash(r.Context(), hashToken(token))
	if err != nil {
		return nil, errors.New("session token is not valid")
	}
	session := s.sessionSnapshot(sessionID)
	if session == nil || session.OwnerID != userID || session.Status == "deleted" {
		return nil, errors.New("session token is not valid")
	}
	user, err := s.auth.store.UserByID(r.Context(), userID)
	if err != nil || user.Disabled {
		return nil, errors.New("the session's owner can't use connections")
	}
	s.touchSession(session.ID)
	return &brokerCaller{session: session, user: user}, nil
}

func (s *Server) brokerConnection(r *http.Request, caller *brokerCaller, kind string) (*Connection, error) {
	connection, err := s.connections.store.GetConnection(r.Context(), caller.user.ID, r.PathValue("conn"))
	if err != nil || connection.Kind != kind || !connection.inScope(caller.session.ID) {
		return nil, errors.New("connection not found")
	}
	return connection, nil
}

// --- git smart-HTTP proxy ----------------------------------------------------

// brokerGit forwards git fetch and push to the connected host with the
// owner's token, after checking the pushed refs against the permissions.
func (s *Server) brokerGit(w http.ResponseWriter, r *http.Request) {
	caller, err := s.brokerCallerFor(r)
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="anvil"`)
		http.Error(w, "Anvil: "+err.Error(), http.StatusUnauthorized)
		return
	}
	connection, err := s.brokerConnection(r, caller, ConnectionGit)
	if err != nil {
		http.Error(w, "Anvil: "+err.Error(), http.StatusNotFound)
		return
	}
	rest := r.PathValue("path")
	service := r.URL.Query().Get("service")
	isAdvert := r.Method == http.MethodGet && strings.HasSuffix(rest, "/info/refs")
	isUpload := r.Method == http.MethodPost && strings.HasSuffix(rest, "/git-upload-pack")
	isReceive := r.Method == http.MethodPost && strings.HasSuffix(rest, "/git-receive-pack")
	if !isAdvert && !isUpload && !isReceive || strings.Contains(rest, "..") {
		http.Error(w, "Anvil: only git fetch and push go through this address", http.StatusNotFound)
		return
	}
	permissions := connection.Permissions
	if permissions == nil {
		permissions = defaultGitPermissions()
	}
	pushing := isReceive || (isAdvert && service == "git-receive-pack")
	if pushing && !permissions.Push {
		s.audit(r.Context(), AuditEvent{UserID: caller.user.ID, SessionID: caller.session.ID, ConnectionID: connection.ID, Action: "git.push.blocked", Detail: "pushing is turned off"})
		http.Error(w, "Anvil: pushing is turned off for this connection (Settings → Keys & connections).", http.StatusForbidden)
		return
	}
	body := io.Reader(r.Body)
	var refs []string
	if isReceive {
		reader := io.Reader(r.Body)
		if strings.EqualFold(r.Header.Get("Content-Encoding"), "gzip") {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, "Anvil: unreadable push", http.StatusBadRequest)
				return
			}
			defer gz.Close()
			reader = gz
		}
		buffered := bufio.NewReader(reader)
		commands, prefix, err := readReceivePackCommands(buffered)
		if err != nil {
			http.Error(w, "Anvil: unreadable push: "+err.Error(), http.StatusBadRequest)
			return
		}
		for _, command := range commands {
			refs = append(refs, command.ref)
			if branchProtected(permissions, command.ref) {
				s.audit(r.Context(), AuditEvent{UserID: caller.user.ID, SessionID: caller.session.ID, ConnectionID: connection.ID, Action: "git.push.blocked", Detail: command.ref})
				http.Error(w, fmt.Sprintf("Anvil: pushing to %s is not allowed. Push to a new branch such as anvil/<topic> and open a merge request.", command.ref), http.StatusForbidden)
				return
			}
		}
		body = io.MultiReader(bytes.NewReader(prefix), buffered)
	}
	token, err := s.connectionSecret(r.Context(), connection)
	if err != nil {
		http.Error(w, "Anvil: "+err.Error(), http.StatusBadGateway)
		return
	}
	target := connection.BaseURL + "/" + rest
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	upstream, err := http.NewRequestWithContext(r.Context(), r.Method, target, body)
	if err != nil {
		http.Error(w, "Anvil: bad request", http.StatusBadRequest)
		return
	}
	for _, header := range []string{"Content-Type", "Accept", "Git-Protocol", "User-Agent"} {
		if value := r.Header.Get(header); value != "" {
			upstream.Header.Set(header, value)
		}
	}
	upstream.Header.Set("Authorization", gitBasicAuth(connection.Provider, connection.Username, token))
	resp, err := http.DefaultTransport.RoundTrip(upstream)
	if err != nil {
		http.Error(w, "Anvil: could not reach "+hostOf(connection.BaseURL), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, header := range []string{"Content-Type", "Cache-Control", "Expires", "Pragma"} {
		if value := resp.Header.Get(header); value != "" {
			w.Header().Set(header, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	flushCopy(w, resp.Body)
	if isReceive {
		s.audit(context.Background(), AuditEvent{UserID: caller.user.ID, SessionID: caller.session.ID, ConnectionID: connection.ID, Action: "git.push", Detail: strings.Join(refs, ", ") + " → HTTP " + strconv.Itoa(resp.StatusCode)})
	}
	s.touchConnection(connection.ID)
}

func flushCopy(w http.ResponseWriter, body io.Reader) {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *Server) touchConnection(id string) {
	if err := s.connections.store.TouchConnection(context.Background(), id, time.Now().UTC()); err != nil {
		s.logger.Warn("record connection use", "error", err)
	}
}

type refCommand struct {
	oldID, newID, ref string
}

// readReceivePackCommands reads the ref-update commands at the start of a
// git-receive-pack request (pkt-lines up to the flush packet) and returns them
// with the raw bytes read, so the request can be forwarded unchanged.
func readReceivePackCommands(reader *bufio.Reader) ([]refCommand, []byte, error) {
	var raw bytes.Buffer
	var commands []refCommand
	for {
		header := make([]byte, 4)
		if _, err := io.ReadFull(reader, header); err != nil {
			return nil, nil, fmt.Errorf("read pkt-line: %w", err)
		}
		raw.Write(header)
		length, err := strconv.ParseUint(string(header), 16, 16)
		if err != nil {
			return nil, nil, errors.New("invalid pkt-line length")
		}
		if length == 0 {
			return commands, raw.Bytes(), nil
		}
		if length < 4 {
			return nil, nil, errors.New("invalid pkt-line length")
		}
		payload := make([]byte, length-4)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return nil, nil, fmt.Errorf("read pkt-line: %w", err)
		}
		raw.Write(payload)
		line := string(payload)
		if i := strings.IndexByte(line, 0); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 3 {
			commands = append(commands, refCommand{oldID: fields[0], newID: fields[1], ref: fields[2]})
		} else if len(fields) > 0 && fields[0] != "shallow" && fields[0] != "push-cert" {
			return nil, nil, errors.New("unexpected push command")
		}
		if len(commands) > 1000 {
			return nil, nil, errors.New("too many ref updates")
		}
	}
}

// --- MCP: Anvil's git host tools, and the user's MCP servers --------------------

func (s *Server) brokerMCP(w http.ResponseWriter, r *http.Request) {
	caller, err := s.brokerCallerFor(r)
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="anvil"`)
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	handler, _ := s.brokerServers.LoadOrStore(caller.session.ID, mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return s.newBrokerMCPServer(caller.session.ID, caller.user.ID)
	}, nil))
	handler.(http.Handler).ServeHTTP(w, r)
}

// brokerMCPProxy passes MCP traffic to one of the user's MCP servers, adding
// its token on the way.
func (s *Server) brokerMCPProxy(w http.ResponseWriter, r *http.Request) {
	caller, err := s.brokerCallerFor(r)
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	connection, err := s.brokerConnection(r, caller, ConnectionMCP)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	target, err := url.Parse(connection.BaseURL)
	if err != nil {
		writeError(w, http.StatusBadGateway, "bad MCP server address")
		return
	}
	token := ""
	if connection.SecretSealed != "" {
		if token, err = s.connectionSecret(r.Context(), connection); err != nil {
			writeError(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(out *httputil.ProxyRequest) {
			out.Out.URL = target
			out.Out.Host = target.Host
			out.Out.Header.Del("Authorization")
			out.Out.Header.Del("Cookie")
			if token != "" {
				out.Out.Header.Set("Authorization", "Bearer "+token)
			}
		},
		FlushInterval: -1,
	}
	s.touchConnection(connection.ID)
	proxy.ServeHTTP(w, r)
}

type mergeRequestInput struct {
	Title  string `json:"title" jsonschema:"merge request title"`
	Body   string `json:"body,omitempty" jsonschema:"description in Markdown: what changed and how it was tested"`
	Branch string `json:"branch" jsonschema:"the branch you pushed"`
	Base   string `json:"base,omitempty" jsonschema:"target branch; defaults to the repository default branch"`
}

type numberInput struct {
	Number int64 `json:"number" jsonschema:"merge request or issue number"`
}

type commentInput struct {
	Number int64  `json:"number" jsonschema:"merge request or issue number"`
	Body   string `json:"body" jsonschema:"comment text in Markdown"`
}

type issuesInput struct {
	State string `json:"state,omitempty" jsonschema:"open (default), closed or all"`
}

type mergeInput struct {
	Number int64  `json:"number" jsonschema:"merge request number"`
	Method string `json:"method,omitempty" jsonschema:"merge, rebase or squash (default merge)"`
}

func (s *Server) newBrokerMCPServer(sessionID, userID string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "anvil", Title: "Anvil", Version: "1"}, &mcp.ServerOptions{
		Instructions: "Tools for this workspace's repository on its git host: open and follow up on merge requests, read issues. Push your branch with plain git first.",
	})
	// Each call re-checks the session, its owner and the connection's
	// permissions, so revoking access takes effect immediately.
	repoClient := func(ctx context.Context, need func(*GitPermissions) bool, what string) (*brokerRepo, error) {
		session := s.sessionSnapshot(sessionID)
		if session == nil || session.OwnerID != userID {
			return nil, errors.New("this session no longer exists")
		}
		connection, err := s.gitConnectionFor(ctx, userID, sessionID, session.RepositoryURL)
		if err != nil || connection == nil {
			return nil, errors.New("no git host connection covers this repository; connect it under Settings → Keys & connections")
		}
		permissions := connection.Permissions
		if permissions == nil {
			permissions = defaultGitPermissions()
		}
		if need != nil && !need(permissions) {
			return nil, fmt.Errorf("%s is turned off for this connection", what)
		}
		client, err := s.forgeClient(ctx, connection)
		if err != nil {
			return nil, err
		}
		_, repoPath := repoLocation(session.RepositoryURL)
		owner, name, ok := strings.Cut(strings.TrimSuffix(repoPath, ".git"), "/")
		if !ok || owner == "" || name == "" {
			return nil, errors.New("could not tell the repository's owner and name")
		}
		return &brokerRepo{client: client, owner: owner, name: name, session: session, connection: connection}, nil
	}
	fail := func(err error) (*mcp.CallToolResult, any, error) { return errorResult(err.Error()), nil, nil }
	ok := func(value any) (*mcp.CallToolResult, any, error) { return jsonResult(value), nil, nil }

	mcp.AddTool(server, &mcp.Tool{Name: "create_merge_request", Description: "Open a merge request (pull request) from a branch you pushed.", Annotations: mutating("Create merge request", false)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in mergeRequestInput) (*mcp.CallToolResult, any, error) {
			repo, err := repoClient(ctx, func(p *GitPermissions) bool { return p.MergeRequests }, "opening merge requests")
			if err != nil {
				return fail(err)
			}
			if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Branch) == "" {
				return fail(errors.New("title and branch are required"))
			}
			base := strings.TrimSpace(in.Base)
			if base == "" {
				var info struct {
					DefaultBranch string `json:"default_branch"`
				}
				if err := repo.client.API(ctx, http.MethodGet, repo.path(""), nil, &info); err != nil {
					return fail(err)
				}
				base = info.DefaultBranch
			}
			var created struct {
				Number  int64  `json:"number"`
				HTMLURL string `json:"html_url"`
			}
			if err := repo.client.API(ctx, http.MethodPost, repo.path("/pulls"), map[string]string{"title": in.Title, "body": in.Body, "head": in.Branch, "base": base}, &created); err != nil {
				return fail(err)
			}
			s.updateSession(sessionID, func(current *Session) { current.PullRequestURL = created.HTMLURL })
			s.audit(ctx, AuditEvent{UserID: userID, SessionID: sessionID, ConnectionID: repo.connection.ID, Action: "mr.create", Detail: created.HTMLURL})
			return ok(map[string]any{"number": created.Number, "url": created.HTMLURL, "base": base, "head": in.Branch})
		})
	mcp.AddTool(server, &mcp.Tool{Name: "merge_request_status", Description: "State of a merge request: open or merged, mergeable, and CI check results.", Annotations: readOnly("Merge request status")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in numberInput) (*mcp.CallToolResult, any, error) {
			repo, err := repoClient(ctx, nil, "")
			if err != nil {
				return fail(err)
			}
			var pull struct {
				Number    int64  `json:"number"`
				Title     string `json:"title"`
				State     string `json:"state"`
				Merged    bool   `json:"merged"`
				Mergeable bool   `json:"mergeable"`
				HTMLURL   string `json:"html_url"`
				Head      struct {
					Ref string `json:"ref"`
					Sha string `json:"sha"`
				} `json:"head"`
			}
			if err := repo.client.API(ctx, http.MethodGet, repo.path(fmt.Sprintf("/pulls/%d", in.Number)), nil, &pull); err != nil {
				return fail(err)
			}
			var status struct {
				State    string `json:"state"`
				Statuses []struct {
					Context     string `json:"context"`
					Status      string `json:"status"`
					Description string `json:"description"`
					TargetURL   string `json:"target_url"`
				} `json:"statuses"`
			}
			_ = repo.client.API(ctx, http.MethodGet, repo.path("/commits/"+url.PathEscape(pull.Head.Sha)+"/status"), nil, &status)
			return ok(map[string]any{"number": pull.Number, "title": pull.Title, "state": pull.State, "merged": pull.Merged, "mergeable": pull.Mergeable, "url": pull.HTMLURL, "branch": pull.Head.Ref, "checks": status.State, "checkDetails": status.Statuses})
		})
	mcp.AddTool(server, &mcp.Tool{Name: "list_merge_request_comments", Description: "Review comments and discussion on a merge request, oldest first.", Annotations: readOnly("List merge request comments")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in numberInput) (*mcp.CallToolResult, any, error) {
			repo, err := repoClient(ctx, nil, "")
			if err != nil {
				return fail(err)
			}
			var comments []map[string]any
			if err := repo.client.API(ctx, http.MethodGet, repo.path(fmt.Sprintf("/issues/%d/comments", in.Number)), nil, &comments); err != nil {
				return fail(err)
			}
			var reviews []map[string]any
			_ = repo.client.API(ctx, http.MethodGet, repo.path(fmt.Sprintf("/pulls/%d/reviews", in.Number)), nil, &reviews)
			return ok(map[string]any{"comments": trimComments(comments), "reviews": trimComments(reviews)})
		})
	commentTool := func(name, description string) {
		mcp.AddTool(server, &mcp.Tool{Name: name, Description: description, Annotations: mutating(description, false)},
			func(ctx context.Context, _ *mcp.CallToolRequest, in commentInput) (*mcp.CallToolResult, any, error) {
				repo, err := repoClient(ctx, func(p *GitPermissions) bool { return p.Comments }, "commenting")
				if err != nil {
					return fail(err)
				}
				var created map[string]any
				if err := repo.client.API(ctx, http.MethodPost, repo.path(fmt.Sprintf("/issues/%d/comments", in.Number)), map[string]string{"body": in.Body}, &created); err != nil {
					return fail(err)
				}
				s.audit(ctx, AuditEvent{UserID: userID, SessionID: sessionID, ConnectionID: repo.connection.ID, Action: "comment", Detail: fmt.Sprintf("#%d", in.Number)})
				return ok(map[string]any{"url": created["html_url"]})
			})
	}
	commentTool("comment_on_merge_request", "Add a comment to a merge request")
	commentTool("comment_on_issue", "Add a comment to an issue")
	mcp.AddTool(server, &mcp.Tool{Name: "list_issues", Description: "Issues in this repository.", Annotations: readOnly("List issues")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in issuesInput) (*mcp.CallToolResult, any, error) {
			repo, err := repoClient(ctx, nil, "")
			if err != nil {
				return fail(err)
			}
			state := in.State
			if state != "closed" && state != "all" {
				state = "open"
			}
			var issues []map[string]any
			if err := repo.client.API(ctx, http.MethodGet, repo.path("/issues?type=issues&limit=50&state="+state), nil, &issues); err != nil {
				return fail(err)
			}
			var out []map[string]any
			for _, issue := range issues {
				out = append(out, map[string]any{"number": issue["number"], "title": issue["title"], "state": issue["state"], "url": issue["html_url"]})
			}
			return ok(out)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_issue", Description: "One issue with its description and comments.", Annotations: readOnly("Get issue")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in numberInput) (*mcp.CallToolResult, any, error) {
			repo, err := repoClient(ctx, nil, "")
			if err != nil {
				return fail(err)
			}
			var issue map[string]any
			if err := repo.client.API(ctx, http.MethodGet, repo.path(fmt.Sprintf("/issues/%d", in.Number)), nil, &issue); err != nil {
				return fail(err)
			}
			var comments []map[string]any
			_ = repo.client.API(ctx, http.MethodGet, repo.path(fmt.Sprintf("/issues/%d/comments", in.Number)), nil, &comments)
			return ok(map[string]any{"number": issue["number"], "title": issue["title"], "state": issue["state"], "body": issue["body"], "url": issue["html_url"], "comments": trimComments(comments)})
		})
	mcp.AddTool(server, &mcp.Tool{Name: "merge_merge_request", Description: "Merge a merge request. Only works when merging is allowed for this connection.", Annotations: mutating("Merge merge request", true)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in mergeInput) (*mcp.CallToolResult, any, error) {
			repo, err := repoClient(ctx, func(p *GitPermissions) bool { return p.Merge }, "merging")
			if err != nil {
				return fail(err)
			}
			method := in.Method
			if method != "rebase" && method != "squash" {
				method = "merge"
			}
			if err := repo.client.API(ctx, http.MethodPost, repo.path(fmt.Sprintf("/pulls/%d/merge", in.Number)), map[string]string{"Do": method}, nil); err != nil {
				return fail(err)
			}
			s.audit(ctx, AuditEvent{UserID: userID, SessionID: sessionID, ConnectionID: repo.connection.ID, Action: "mr.merge", Detail: fmt.Sprintf("#%d", in.Number)})
			return ok(map[string]any{"merged": true})
		})
	return server
}

type brokerRepo struct {
	client interface {
		API(ctx context.Context, method, endpointPath string, body any, out any) error
	}
	owner, name string
	session     *Session
	connection  *Connection
}

func (b *brokerRepo) path(suffix string) string {
	return "/repos/" + url.PathEscape(b.owner) + "/" + url.PathEscape(b.name) + suffix
}

func trimComments(items []map[string]any) []map[string]any {
	out := []map[string]any{}
	for _, item := range items {
		author := ""
		if user, ok := item["user"].(map[string]any); ok {
			author, _ = user["login"].(string)
		}
		entry := map[string]any{"author": author, "body": item["body"], "createdAt": item["created_at"]}
		if state, ok := item["state"]; ok {
			entry["state"] = state
		}
		if path, ok := item["path"]; ok {
			entry["path"] = path
		}
		out = append(out, entry)
	}
	return out
}
