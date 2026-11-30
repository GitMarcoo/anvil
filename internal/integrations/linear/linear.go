// Package linear makes Anvil a Linear agent. Delegate an issue to Anvil, or
// mention it, and Anvil works on the issue in a workspace and reports in the
// issue's agent session; replies in Linear go to the same conversation. See
// docs/linear-agent.md.
package linear

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"anvil/internal/integrations"
)

const (
	name = "linear"

	defaultAPIURL   = "https://api.linear.app/graphql"
	defaultAuthURL  = "https://linear.app/oauth/authorize"
	defaultTokenURL = "https://api.linear.app/oauth/token"

	// Record kinds.
	kindConfig       = "config"
	kindInstall      = "install"
	kindLink         = "link"
	kindTeam         = "team"
	kindAgentSession = "agent-session"
	kindIssue        = "issue"

	configKey = "app"
)

type Linear struct {
	host     integrations.Host
	records  integrations.RecordStore
	logger   *slog.Logger
	http     *http.Client
	apiURL   string
	authURL  string
	tokenURL string
	now      func() time.Time

	mu         sync.Mutex
	pending    map[string]pendingAuth
	deliveries map[string]time.Time
	locks      map[string]*sync.Mutex
	watchers   map[string]*watcher
	refreshMu  sync.Mutex
	work       sync.WaitGroup
}

func New(host integrations.Host, logger *slog.Logger) *Linear {
	return &Linear{
		host:       host,
		records:    host.Records(name),
		logger:     logger.With("integration", name),
		http:       &http.Client{Timeout: 30 * time.Second},
		apiURL:     defaultAPIURL,
		authURL:    defaultAuthURL,
		tokenURL:   defaultTokenURL,
		now:        time.Now,
		pending:    map[string]pendingAuth{},
		deliveries: map[string]time.Time{},
		locks:      map[string]*sync.Mutex{},
		watchers:   map[string]*watcher{},
	}
}

func (l *Linear) Name() string { return name }

func (l *Linear) Routes(router integrations.Router) {
	router.Handle(http.MethodGet, "status", l.status)
	router.Handle(http.MethodPut, "config", l.saveConfig)
	router.Handle(http.MethodGet, "install", l.startInstall)
	router.Handle(http.MethodDelete, "installs/{org}", l.removeInstall)
	router.Handle(http.MethodGet, "link", l.startLink)
	router.Handle(http.MethodDelete, "link", l.unlink)
	router.Handle(http.MethodPut, "teams/{team}", l.saveTeam)
	router.HandlePublic(http.MethodGet, "callback", l.callback)
	router.HandlePublic(http.MethodPost, "webhook", l.webhook)
}

// Start tells Linear about work that an Anvil restart interrupted.
func (l *Linear) Start(ctx context.Context) error {
	records, err := l.records.List(ctx, kindAgentSession)
	if errors.Is(err, integrations.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, record := range records {
		var session agentSession
		if integrations.Load(&record, &session) != nil || (session.State != stateWorking && session.State != stateStarting) {
			continue
		}
		session.OwnerID = record.OwnerID
		l.background(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			c, _, err := l.clientFor(ctx, session.OrganizationID)
			if err != nil {
				return
			}
			l.post(ctx, c, session.ID, activity{Type: activityError, Body: "Anvil restarted while I was working on this. Reply here to continue."})
			session.State = stateIdle
			l.saveSession(ctx, &session)
		})
	}
	return nil
}

// background runs fn after the HTTP response, tracked so tests can wait.
func (l *Linear) background(fn func()) {
	l.work.Add(1)
	go func() {
		defer l.work.Done()
		fn()
	}()
}

// sessionLock serializes the handling of one Linear agent session.
func (l *Linear) sessionLock(id string) *sync.Mutex {
	l.mu.Lock()
	defer l.mu.Unlock()
	lock := l.locks[id]
	if lock == nil {
		lock = &sync.Mutex{}
		l.locks[id] = lock
	}
	return lock
}

// appConfig is the Linear OAuth application an administrator registered.
type appConfig struct {
	ClientID            string    `json:"clientId"`
	ClientSecretSealed  string    `json:"clientSecretSealed"`
	WebhookSecretSealed string    `json:"webhookSecretSealed"`
	PublicURL           string    `json:"publicUrl"`
	UpdatedAt           time.Time `json:"updatedAt"`
}

// install is Anvil's app installation in one Linear workspace.
type install struct {
	OrganizationID string    `json:"organizationId"`
	Name           string    `json:"name"`
	URLKey         string    `json:"urlKey"`
	AppUserID      string    `json:"appUserId"`
	TokenSealed    string    `json:"tokenSealed"`
	RefreshSealed  string    `json:"refreshSealed,omitempty"`
	ExpiresAt      time.Time `json:"expiresAt,omitempty"`
	InstalledBy    string    `json:"installedBy"`
	InstalledAt    time.Time `json:"installedAt"`
	Revoked        bool      `json:"revoked,omitempty"`
}

// link ties a Linear user to the Anvil account their delegated work runs as.
type link struct {
	LinearUserID   string    `json:"linearUserId"`
	Name           string    `json:"name"`
	Email          string    `json:"email"`
	OrganizationID string    `json:"organizationId"`
	LinkedAt       time.Time `json:"linkedAt"`
}

// teamDefaults is where work for a Linear team goes when the issue doesn't say.
type teamDefaults struct {
	TeamID         string `json:"teamId"`
	Key            string `json:"key"`
	Name           string `json:"name"`
	OrganizationID string `json:"organizationId"`
	Repository     string `json:"repository"`
	BaseBranch     string `json:"baseBranch,omitempty"`
}

const (
	stateWaitingLink = "waiting-link"
	stateStarting    = "starting"
	stateWorking     = "working"
	stateIdle        = "idle"
	stateStopped     = "stopped"
	stateFailed      = "failed"
)

// agentSession is one Linear agent session and the conversation it drives.
type agentSession struct {
	ID             string                       `json:"id"`
	OrganizationID string                       `json:"organizationId"`
	IssueID        string                       `json:"issueId"`
	Identifier     string                       `json:"identifier,omitempty"`
	CreatorID      string                       `json:"creatorId,omitempty"`
	OwnerID        string                       `json:"-"`
	PromptContext  string                       `json:"promptContext,omitempty"`
	Conversation   integrations.ConversationRef `json:"conversation"`
	State          string                       `json:"state"`
}

// issueWorkspace remembers the workspace an issue is worked on in.
type issueWorkspace struct {
	SessionID string `json:"sessionId"`
}

func (l *Linear) loadConfig(ctx context.Context) (*appConfig, error) {
	record, err := l.records.Get(ctx, kindConfig, configKey)
	if err != nil {
		return nil, err
	}
	var config appConfig
	if err := integrations.Load(record, &config); err != nil {
		return nil, err
	}
	return &config, nil
}

func (l *Linear) openSecret(sealed, additional string) (string, error) {
	box := l.host.Secrets()
	if box == nil {
		return "", errors.New("Anvil can't store secrets: the master key is not available")
	}
	return box.Open(sealed, additional)
}

func (l *Linear) sealSecret(plaintext, additional string) (string, error) {
	box := l.host.Secrets()
	if box == nil {
		return "", errors.New("Anvil can't store secrets: the master key is not available")
	}
	return box.Seal(plaintext, additional)
}

func (l *Linear) loadSession(ctx context.Context, id string) (*agentSession, error) {
	record, err := l.records.Get(ctx, kindAgentSession, id)
	if err != nil {
		return nil, err
	}
	var session agentSession
	if err := integrations.Load(record, &session); err != nil {
		return nil, err
	}
	session.OwnerID = record.OwnerID
	return &session, nil
}

func (l *Linear) saveSession(ctx context.Context, session *agentSession) {
	record, err := integrations.NewRecord(kindAgentSession, session.ID, session.OwnerID, session)
	if err == nil {
		err = l.records.Put(ctx, record)
	}
	if err != nil {
		l.logger.Warn("save agent session", "agent_session", session.ID, "error", err)
	}
}

// ownerFor returns the Anvil account linked to a Linear user, or "".
func (l *Linear) ownerFor(ctx context.Context, linearUserID string) (string, error) {
	if linearUserID == "" {
		return "", nil
	}
	record, err := l.records.Get(ctx, kindLink, linearUserID)
	if errors.Is(err, integrations.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return record.OwnerID, nil
}

func trimURL(value string) string {
	return strings.TrimRight(strings.TrimSpace(value), "/")
}
