// Package integrations connects Anvil to outside tools such as issue trackers,
// without the server knowing any of them. A provider (for example
// integrations/linear) implements Integration and reaches Anvil only through
// Host. The server implements Host and imports this package, never a
// provider; cmd/anvil wires the two together.
package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

var ErrNotFound = errors.New("not found")

// Integration is one outside tool. Its routes live under /integrations/<name>/.
type Integration interface {
	Name() string
	Routes(router Router)
	// Start runs once the server is up, to pick up work from before a restart.
	Start(ctx context.Context) error
}

// Router registers an integration's HTTP handlers. Paths are relative to
// /integrations/<name>/, for example Handle("GET", "status", ...).
type Router interface {
	// Handle serves signed-in people; the handler reads them with Host.CurrentUser.
	Handle(method, path string, handler http.HandlerFunc)
	// HandlePublic serves requests without a sign-in, such as webhooks and
	// OAuth callbacks. The handler must check the request itself.
	HandlePublic(method, path string, handler http.HandlerFunc)
}

// Host is what an integration may do in Anvil.
type Host interface {
	// CurrentUser is the signed-in person on a request from Handle, or nil.
	CurrentUser(r *http.Request) *User
	User(ctx context.Context, id string) (*User, error)
	// PublicURL is where browsers and outside services reach Anvil.
	PublicURL(r *http.Request) string

	// StartSession creates a workspace owned by ownerID and returns at once;
	// the workspace starts in the background. WakeSession waits for it.
	StartSession(ctx context.Context, ownerID string, req SessionRequest) (SessionInfo, error)
	Session(ctx context.Context, id string) (SessionInfo, error)
	// WakeSession waits until the workspace is running, starting it again
	// when it sleeps.
	WakeSession(ctx context.Context, id string) error
	// UseBranch switches the workspace to branch, creating it when needed,
	// and makes it the branch Publish pushes.
	UseBranch(ctx context.Context, sessionID, branch string) error
	// SessionPath is the workspace's page in the UI, relative to PublicURL.
	SessionPath(sessionID string) string

	NewConversation(ctx context.Context, sessionID, title string) (ConversationRef, error)
	SendMessage(ctx context.Context, ref ConversationRef, text string) error
	StopAgent(ctx context.Context, ref ConversationRef) error
	// LastReply is the text of the agent's latest message.
	LastReply(ctx context.Context, ref ConversationRef) (string, error)
	// Events streams the conversation's agent events until ctx ends. The
	// channel closes when the workspace stops or ctx ends.
	Events(ctx context.Context, ref ConversationRef) (<-chan AgentEvent, error)

	Records(provider string) RecordStore
	// Secrets is nil when Anvil can't store secrets (no master key).
	Secrets() SecretBox
	Audit(ctx context.Context, event AuditEvent)
}

type User struct {
	ID       string
	Email    string
	Name     string
	Admin    bool
	Disabled bool
}

type SessionRequest struct {
	RepositoryURL string
	BaseBranch    string
	Title         string
}

type SessionInfo struct {
	ID            string
	OwnerID       string
	Status        string // creating, running, restoring, stopped, failed, deleted
	Error         string
	RepositoryURL string
	Branch        string
}

// Usable reports whether the workspace can still be woken and worked in.
func (i SessionInfo) Usable() bool {
	return i.Status != "failed" && i.Status != "deleted"
}

type ConversationRef struct {
	SessionID      string `json:"sessionId"`
	ConversationID string `json:"conversationId"`
}

const (
	EventBusy  = "busy"
	EventIdle  = "idle"
	EventError = "error"
)

type AgentEvent struct {
	Type string
	Text string
}

// AuditEvent goes to the person's activity log, listed under
// /me/activity?connection=integration:<Integration>.
type AuditEvent struct {
	Integration string
	UserID      string
	SessionID   string
	Action      string
	Detail      string
}

type SecretBox interface {
	Seal(plaintext, additional string) (string, error)
	Open(ciphertext, additional string) (string, error)
}

// Record is a provider's own data: its kind (install, link, ...) and key
// name it, OwnerID is the Anvil user it belongs to, if any.
type Record struct {
	Kind      string          `json:"kind"`
	Key       string          `json:"key"`
	OwnerID   string          `json:"ownerId,omitempty"`
	Data      json.RawMessage `json:"data"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// RecordStore is one provider's records.
type RecordStore interface {
	Get(ctx context.Context, kind, key string) (*Record, error)
	Put(ctx context.Context, record Record) error
	Delete(ctx context.Context, kind, key string) error
	List(ctx context.Context, kind string) ([]Record, error)
}

// RecordDB stores every provider's records; the server scopes it per provider.
type RecordDB interface {
	GetIntegrationRecord(ctx context.Context, provider, kind, key string) (*Record, error)
	PutIntegrationRecord(ctx context.Context, provider string, record Record) error
	DeleteIntegrationRecord(ctx context.Context, provider, kind, key string) error
	ListIntegrationRecords(ctx context.Context, provider, kind string) ([]Record, error)
}

// Scoped returns provider's view of db.
func Scoped(db RecordDB, provider string) RecordStore {
	return scoped{db: db, provider: provider}
}

type scoped struct {
	db       RecordDB
	provider string
}

func (s scoped) Get(ctx context.Context, kind, key string) (*Record, error) {
	return s.db.GetIntegrationRecord(ctx, s.provider, kind, key)
}

func (s scoped) Put(ctx context.Context, record Record) error {
	return s.db.PutIntegrationRecord(ctx, s.provider, record)
}

func (s scoped) Delete(ctx context.Context, kind, key string) error {
	return s.db.DeleteIntegrationRecord(ctx, s.provider, kind, key)
}

func (s scoped) List(ctx context.Context, kind string) ([]Record, error) {
	return s.db.ListIntegrationRecords(ctx, s.provider, kind)
}

// Load decodes a record's data into out.
func Load(record *Record, out any) error {
	return json.Unmarshal(record.Data, out)
}

// NewRecord encodes data into a record.
func NewRecord(kind, key, ownerID string, data any) (Record, error) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return Record{}, err
	}
	return Record{Kind: kind, Key: key, OwnerID: ownerID, Data: encoded}, nil
}
