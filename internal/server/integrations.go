package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"anvil/internal/integrations"
	taskpkg "anvil/internal/task"
)

// Integrations (Linear, ...) live in their own packages and reach Anvil only
// through integrations.Host, implemented here. Their routes are mounted under
// /integrations/<name>/.

const integrationsPrefix = "/integrations/"

type integrationState struct {
	list    []integrations.Integration
	records integrations.RecordDB
	// public holds the paths served without a sign-in (webhooks, callbacks).
	public map[string]bool
}

// AddIntegration registers an integration. Call it before Handler.
func (s *Server) AddIntegration(integration integrations.Integration) {
	s.integrations.list = append(s.integrations.list, integration)
}

// SetIntegrationRecords sets where integrations keep their records.
func (s *Server) SetIntegrationRecords(db integrations.RecordDB) {
	s.integrations.records = db
}

// IntegrationHost is what integrations use to work with Anvil.
func (s *Server) IntegrationHost() integrations.Host {
	return integrationHost{s: s}
}

// StartIntegrations lets each integration pick up work from before a restart.
func (s *Server) StartIntegrations(ctx context.Context) {
	for _, integration := range s.integrations.list {
		if err := integration.Start(ctx); err != nil {
			s.logger.Warn("start integration", "integration", integration.Name(), "error", err)
		}
	}
}

func (s *Server) mountIntegrations(mux *http.ServeMux) {
	s.integrations.public = map[string]bool{}
	for _, integration := range s.integrations.list {
		integration.Routes(integrationRouter{s: s, mux: mux, prefix: integrationsPrefix + integration.Name() + "/"})
	}
}

func (s *Server) isPublicIntegrationPath(path string) bool {
	return strings.HasPrefix(path, integrationsPrefix) && s.integrations.public[path]
}

type integrationRouter struct {
	s      *Server
	mux    *http.ServeMux
	prefix string
}

func (r integrationRouter) Handle(method, path string, handler http.HandlerFunc) {
	r.mux.HandleFunc(method+" "+r.prefix+path, handler)
}

func (r integrationRouter) HandlePublic(method, path string, handler http.HandlerFunc) {
	r.s.integrations.public[r.prefix+path] = true
	r.mux.HandleFunc(method+" "+r.prefix+path, handler)
}

type integrationHost struct {
	s *Server
}

func hostUser(user *User) *integrations.User {
	if user == nil {
		return nil
	}
	return &integrations.User{ID: user.ID, Email: user.Email, Name: user.Name, Admin: user.IsAdmin(), Disabled: user.Disabled}
}

func (h integrationHost) CurrentUser(r *http.Request) *integrations.User {
	if !h.s.authEnabled() {
		// Without accounts everyone may do everything.
		return &integrations.User{Admin: true}
	}
	return hostUser(UserFrom(r.Context()))
}

func (h integrationHost) User(ctx context.Context, id string) (*integrations.User, error) {
	if !h.s.authEnabled() {
		return &integrations.User{ID: id, Admin: true}, nil
	}
	user, err := h.s.auth.store.UserByID(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil, integrations.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return hostUser(user), nil
}

func (h integrationHost) PublicURL(r *http.Request) string {
	if r == nil {
		return strings.TrimRight(strings.TrimSpace(os.Getenv("ANVIL_PUBLIC_URL")), "/")
	}
	return publicBaseURL(r)
}

func (h integrationHost) SessionPath(sessionID string) string {
	return "/ui/?session=" + url.QueryEscape(sessionID)
}

// StartSession starts an agent-chat workspace like POST /sessions does for ownerID.
func (h integrationHost) StartSession(ctx context.Context, ownerID string, req integrations.SessionRequest) (integrations.SessionInfo, error) {
	s := h.s
	if s.creator == nil {
		return integrations.SessionInfo{}, errors.New("sessions are not configured")
	}
	if strings.TrimSpace(req.RepositoryURL) == "" {
		return integrations.SessionInfo{}, errors.New("repository is required")
	}
	if err := h.checkGitAccess(ctx, ownerID, req.RepositoryURL); err != nil {
		return integrations.SessionInfo{}, err
	}
	id, err := taskpkg.NewID()
	if err != nil {
		return integrations.SessionInfo{}, fmt.Errorf("create session id: %w", err)
	}
	create := CreateSessionRequest{RepositoryURL: req.RepositoryURL, BaseBranch: req.BaseBranch, Mode: "opencode-web"}
	session := &Session{ID: id, OwnerID: ownerID, Status: "creating", Mode: sessionMode(create.Mode), Title: req.Title, RepositoryURL: req.RepositoryURL, CreatedAt: time.Now().UTC(), Sandbox: sandboxInfo(id, nil)}
	s.setSession(session)
	go s.runSessionCreate(id, create)
	return sessionInfo(session), nil
}

// checkGitAccess applies the rule of POST /sessions: members need their own
// connection to the repository's git host.
func (h integrationHost) checkGitAccess(ctx context.Context, ownerID, repoURL string) error {
	s := h.s
	if !s.authEnabled() || s.connections == nil {
		return nil
	}
	user, err := s.auth.store.UserByID(ctx, ownerID)
	if err != nil {
		return fmt.Errorf("find account: %w", err)
	}
	if user.Disabled {
		return errors.New("this Anvil account is disabled")
	}
	if user.IsAdmin() {
		return nil
	}
	connection, err := s.gitConnectionFor(ctx, ownerID, "", repoURL)
	if err != nil {
		return fmt.Errorf("check git access: %w", err)
	}
	if connection == nil {
		host, _ := repoLocation(repoURL)
		return fmt.Errorf("connect your account on %s first: Settings → Keys & connections → Connect git host", host)
	}
	return nil
}

func sessionInfo(session *Session) integrations.SessionInfo {
	return integrations.SessionInfo{ID: session.ID, OwnerID: session.OwnerID, Status: session.Status, Error: session.Error, RepositoryURL: session.RepositoryURL, Branch: session.PublishBranch}
}

func (h integrationHost) Session(_ context.Context, id string) (integrations.SessionInfo, error) {
	session := h.s.sessionSnapshot(id)
	if session == nil {
		return integrations.SessionInfo{}, integrations.ErrNotFound
	}
	return sessionInfo(session), nil
}

// WakeSession waits until the workspace runs, restarting it when it sleeps.
func (h integrationHost) WakeSession(ctx context.Context, id string) error {
	s := h.s
	restarted := false
	for {
		session := s.sessionSnapshot(id)
		switch {
		case session == nil || session.Status == "deleted":
			return integrations.ErrNotFound
		case session.Status == "running" && session.Sandbox != nil && session.Sandbox.WebURL != "":
			return nil
		case session.Status == "failed":
			return fmt.Errorf("the workspace failed: %s", session.Error)
		case session.Status == "creating" || session.Status == "restoring":
		case restarted && session.Error != "":
			return fmt.Errorf("the workspace did not start: %s", session.Error)
		case !restarted:
			restore, _, err := s.beginSessionRestart(id)
			if err != nil {
				return fmt.Errorf("start the workspace: %w", err)
			}
			restarted = true
			go func() {
				restoreCtx, cancel := context.WithTimeout(context.Background(), sessionRestoreTimeout)
				defer cancel()
				s.restarter(s.sessionContext(restoreCtx, id), restore, s.logger.With("session_id", id))
			}()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func (h integrationHost) UseBranch(ctx context.Context, sessionID, branch string) error {
	s := h.s
	if s.gitClient == nil {
		return errors.New("git branch management is not configured")
	}
	session := s.sessionSnapshot(sessionID)
	if session == nil || !canPublishSession(session) {
		return errors.New("the workspace is not available")
	}
	s.gitOps.Lock()
	defer s.gitOps.Unlock()
	gitCtx := s.gitContext(ctx, session.OwnerID, session.ID, session.RepositoryURL)
	// switch also picks up a branch that so far only exists on the remote.
	if err := s.gitClient.SwitchBranch(gitCtx, session.WorkspacePath, branch); err != nil {
		if err := s.gitClient.CreateBranch(gitCtx, session.WorkspacePath, branch); err != nil {
			return fmt.Errorf("use branch %s: %w", branch, err)
		}
	}
	s.updateSession(sessionID, func(current *Session) { current.PublishBranch = branch })
	return nil
}

func (h integrationHost) NewConversation(ctx context.Context, sessionID, title string) (integrations.ConversationRef, error) {
	id, err := h.s.newConversation(ctx, sessionID, title)
	if err != nil {
		return integrations.ConversationRef{}, err
	}
	return integrations.ConversationRef{SessionID: sessionID, ConversationID: id}, nil
}

func (h integrationHost) SendMessage(ctx context.Context, ref integrations.ConversationRef, text string) error {
	return h.s.sendAgentMessage(ctx, ref.SessionID, ref.ConversationID, text, "")
}

func (h integrationHost) StopAgent(ctx context.Context, ref integrations.ConversationRef) error {
	return h.s.abortAgent(ctx, ref.SessionID, ref.ConversationID)
}

func (h integrationHost) LastReply(ctx context.Context, ref integrations.ConversationRef) (string, error) {
	messages, err := h.s.agentMessages(ctx, ref.SessionID, ref.ConversationID)
	if err != nil {
		return "", err
	}
	text, _ := lastAssistantReply(messages)
	return text, nil
}

func (h integrationHost) Events(ctx context.Context, ref integrations.ConversationRef) (<-chan integrations.AgentEvent, error) {
	return h.s.agentEvents(ctx, ref.SessionID, ref.ConversationID)
}

func (h integrationHost) Records(provider string) integrations.RecordStore {
	if h.s.integrations.records == nil {
		return unavailableRecords{}
	}
	return integrations.Scoped(h.s.integrations.records, provider)
}

func (h integrationHost) Secrets() integrations.SecretBox {
	if !h.s.connectionsReady() {
		return nil
	}
	return h.s.connections.box
}

func (h integrationHost) Audit(ctx context.Context, event integrations.AuditEvent) {
	h.s.audit(ctx, AuditEvent{UserID: event.UserID, SessionID: event.SessionID, ConnectionID: "integration:" + event.Integration, Action: event.Action, Detail: event.Detail})
}

var errNoIntegrationStorage = errors.New("integration storage is not configured")

type unavailableRecords struct{}

func (unavailableRecords) Get(context.Context, string, string) (*integrations.Record, error) {
	return nil, errNoIntegrationStorage
}
func (unavailableRecords) Put(context.Context, integrations.Record) error {
	return errNoIntegrationStorage
}
func (unavailableRecords) Delete(context.Context, string, string) error {
	return errNoIntegrationStorage
}
func (unavailableRecords) List(context.Context, string) ([]integrations.Record, error) {
	return nil, errNoIntegrationStorage
}
