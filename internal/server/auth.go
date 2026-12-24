package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// Accounts: every workspace, task, schedule and template belongs to one user,
// and a user only ever sees their own. Authentication is enabled once an
// AuthStore is set (the serve command always sets one); without it the server
// runs open, which tests and embedded use rely on.

const (
	RoleAdmin  = "admin"
	RoleMember = "member"

	sessionCookieName  = "anvil_session"
	authSessionTTL     = 30 * 24 * time.Hour
	inviteTTL          = 7 * 24 * time.Hour
	accessTokenPrefix  = "anv_"
	minPasswordLength  = 10
	maxPasswordLength  = 256
	tokenTouchInterval = time.Minute
)

var ErrNotFound = errors.New("not found")

type User struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	Disabled  bool      `json:"disabled,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

func (u *User) IsAdmin() bool { return u != nil && u.Role == RoleAdmin }

type AccessToken struct {
	ID         string    `json:"id"`
	UserID     string    `json:"-"`
	Name       string    `json:"name"`
	Last4      string    `json:"last4"`
	CreatedAt  time.Time `json:"createdAt"`
	ExpiresAt  time.Time `json:"expiresAt,omitempty"`
	LastUsedAt time.Time `json:"lastUsedAt,omitempty"`
	// Scopes limit what the token may do; none is full access.
	Scopes []string `json:"scopes,omitempty"`
}

type Invite struct {
	ID        string    `json:"id"`
	Email     string    `json:"email,omitempty"`
	Role      string    `json:"role"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	UsedAt    time.Time `json:"usedAt,omitempty"`
}

// AuthStore persists accounts. Secrets (sign-in sessions, tokens, invites) are
// stored only as SHA-256 hashes; passwords as Argon2id hashes.
type AuthStore interface {
	CountUsers(ctx context.Context) (int, error)
	CreateUser(ctx context.Context, user *User, passwordHash string) error
	UserByID(ctx context.Context, id string) (*User, error)
	UserByEmail(ctx context.Context, email string) (*User, string, error)
	ListUsers(ctx context.Context) ([]*User, error)
	UpdateUser(ctx context.Context, user *User) error
	SetPasswordHash(ctx context.Context, userID string, hash string) error

	CreateAuthSession(ctx context.Context, tokenHash string, userID string, expiresAt time.Time) error
	AuthSessionUser(ctx context.Context, tokenHash string) (*User, time.Time, error)
	DeleteAuthSession(ctx context.Context, tokenHash string) error
	DeleteUserAuthSessions(ctx context.Context, userID string) error

	CreateAccessToken(ctx context.Context, token *AccessToken, tokenHash string) error
	AccessTokenUser(ctx context.Context, tokenHash string) (*User, *AccessToken, error)
	ListAccessTokens(ctx context.Context, userID string) ([]*AccessToken, error)
	DeleteAccessToken(ctx context.Context, userID string, id string) error
	TouchAccessToken(ctx context.Context, id string, at time.Time) error

	CreateInvite(ctx context.Context, invite *Invite, tokenHash string) error
	InviteByHash(ctx context.Context, tokenHash string) (*Invite, error)
	MarkInviteUsed(ctx context.Context, id string, at time.Time) error
	ListInvites(ctx context.Context) ([]*Invite, error)
	DeleteInvite(ctx context.Context, id string) error
}

type authState struct {
	store     AuthStore
	setupCode string

	setupMu      sync.Mutex
	mu           sync.Mutex
	failures     map[string][]time.Time
	tokenTouched map[string]time.Time
}

// SetAuthStore turns on accounts. setupCode guards the first-admin page until
// an account exists; it is printed in the server log.
func (s *Server) SetAuthStore(store AuthStore, setupCode string) {
	s.auth = &authState{store: store, setupCode: strings.TrimSpace(setupCode), failures: map[string][]time.Time{}, tokenTouched: map[string]time.Time{}}
}

func (s *Server) authEnabled() bool { return s.auth != nil }

type userContextKey struct{}

func withUser(ctx context.Context, user *User) context.Context {
	return context.WithValue(ctx, userContextKey{}, user)
}

// UserFrom returns the signed-in user, or nil when accounts are off.
func UserFrom(ctx context.Context) *User {
	user, _ := ctx.Value(userContextKey{}).(*User)
	return user
}

// ownerOf is the owner to record on things the request creates.
func ownerOf(r *http.Request) string {
	if user := UserFrom(r.Context()); user != nil {
		return user.ID
	}
	return ""
}

// canSee reports whether the request's user may see something owned by owner.
// With accounts off everything is visible. Unowned items (from before
// accounts) are only visible to admins until they are assigned.
func (s *Server) canSee(r *http.Request, owner string) bool {
	if !s.authEnabled() {
		return true
	}
	user := UserFrom(r.Context())
	if user == nil {
		return false
	}
	if owner == "" {
		return user.IsAdmin()
	}
	return owner == user.ID
}

// --- secrets and hashing -----------------------------------------------------

func randomToken(bytes int) (string, error) {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func newID(prefix string) (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Argon2id parameters follow the OWASP minimum (19 MiB, 2 passes).
const (
	argonTime    = 2
	argonMemory  = 19 * 1024
	argonThreads = 1
	argonKeyLen  = 32
)

func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(encoded string, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var memory, passes uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &passes, &threads); err != nil {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, passes, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash keeps login timing the same whether or not an email exists.
var dummyHash, _ = HashPassword("anvil-timing-equaliser")

func ValidatePassword(password string) error {
	if len(password) < minPasswordLength {
		return fmt.Errorf("password must be at least %d characters", minPasswordLength)
	}
	if len(password) > maxPasswordLength {
		return fmt.Errorf("password must be at most %d characters", maxPasswordLength)
	}
	return nil
}

func NormalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	at := strings.LastIndex(email, "@")
	if at < 1 || at == len(email)-1 || strings.ContainsAny(email, " \t\r\n") || len(email) > 254 {
		return "", fmt.Errorf("enter a valid email address")
	}
	return email, nil
}

// NewSetupCode returns a code like ABCD-EFGH-JKLM for the first-admin page.
func NewSetupCode() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	var out strings.Builder
	for i, v := range b {
		if i > 0 && i%4 == 0 {
			out.WriteByte('-')
		}
		out.WriteByte(alphabet[int(v)%len(alphabet)])
	}
	return out.String()
}

// --- rate limiting -------------------------------------------------------------

const (
	loginWindow      = 10 * time.Minute
	loginMaxFailures = 8
)

func (a *authState) limited(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cutoff := time.Now().Add(-loginWindow)
	recent := a.failures[key][:0]
	for _, at := range a.failures[key] {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	a.failures[key] = recent
	return len(recent) >= loginMaxFailures
}

func (a *authState) recordFailure(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failures[key] = append(a.failures[key], time.Now())
}

func (a *authState) clearFailures(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.failures, key)
}

func clientIP(r *http.Request) string {
	host := r.RemoteAddr
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	return strings.Trim(host, "[]")
}

// --- authentication middleware -----------------------------------------------

// isPublicPath lists what works without signing in: the sign-in API, the UI's
// static files (the app itself asks /auth/status) and the health check.
func isPublicPath(r *http.Request) bool {
	path := r.URL.Path
	switch {
	case path == "/healthz", path == "/openapi.json":
		return r.Method == http.MethodGet
	case path == "/" || path == "/ui" || strings.HasPrefix(path, "/ui/"):
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	case strings.HasPrefix(path, "/auth/"):
		return true
	case strings.HasPrefix(path, "/broker/"):
		// Sandboxes authenticate here with a session token, checked by the
		// broker handlers; browser sign-ins are never accepted.
		return true
	}
	return false
}

// authenticate resolves the caller from the session cookie or a bearer access
// token, rejects anonymous requests, and checks that any session, task,
// schedule or template named in the path belongs to the caller.
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authEnabled() {
			next.ServeHTTP(w, r)
			return
		}
		// Sandboxes and outside services (webhooks, OAuth callbacks) are
		// checked by their handlers; browser sign-ins are never accepted, which
		// also lets a provider's cross-site redirect back to Anvil through.
		if strings.HasPrefix(r.URL.Path, "/broker/") || strings.HasPrefix(r.URL.Path, "/webhooks/") || s.isPublicIntegrationPath(r.URL.Path) {
			next.ServeHTTP(w, r.WithContext(withUser(r.Context(), nil)))
			return
		}
		if UserFrom(r.Context()) == nil {
			user, token, viaCookie, err := s.identify(r)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "check sign-in")
				return
			}
			if user != nil && viaCookie && !sameOrigin(r) {
				// Coming back from a sign-in provider (Linear, a git host) is a
				// cross-site navigation. Pages anyone may load are served as
				// to someone signed out instead of refused; the page then
				// checks the sign-in itself with a same-site request.
				if isPublicPath(r) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
					next.ServeHTTP(w, r)
					return
				}
				writeError(w, http.StatusForbidden, "cross-site request refused")
				return
			}
			if user == nil {
				if isPublicPath(r) {
					next.ServeHTTP(w, r)
					return
				}
				if r.URL.Path == mcpPath {
					w.Header().Set("WWW-Authenticate", `Bearer realm="anvil"`)
				}
				writeError(w, http.StatusUnauthorized, "sign in required")
				return
			}
			if token != nil && len(token.Scopes) > 0 {
				if !scopesAllow(token.Scopes, r) {
					writeError(w, http.StatusForbidden, "this access token may not do that; its access is limited to: "+strings.Join(token.Scopes, ", "))
					return
				}
				r = limitToScopes(r, token.Scopes)
			}
			r = r.WithContext(withUser(r.Context(), user))
		}
		if !s.ownsPathResource(r) {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// identify returns who makes the request, and the access token or browser
// sign-in they use.
func (s *Server) identify(r *http.Request) (*User, *AccessToken, bool, error) {
	ctx := r.Context()
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		if strings.HasPrefix(token, accessTokenPrefix) {
			user, accessToken, err := s.auth.store.AccessTokenUser(ctx, hashToken(token))
			if errors.Is(err, ErrNotFound) {
				return nil, nil, false, nil
			}
			if err != nil {
				return nil, nil, false, err
			}
			if user.Disabled || (!accessToken.ExpiresAt.IsZero() && time.Now().After(accessToken.ExpiresAt)) {
				return nil, nil, false, nil
			}
			s.touchToken(accessToken.ID)
			return user, accessToken, false, nil
		}
		// The pre-accounts shared MCP token keeps working for MCP only, as the
		// first admin, so existing Claude connections survive the upgrade.
		if legacy := strings.TrimSpace(os.Getenv("ANVIL_MCP_TOKEN")); legacy != "" && r.URL.Path == mcpPath && subtle.ConstantTimeCompare([]byte(token), []byte(legacy)) == 1 {
			user, err := s.firstAdmin(ctx)
			return user, nil, false, err
		}
		return nil, nil, false, nil
	}
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return nil, nil, false, nil
	}
	user, expires, err := s.auth.store.AuthSessionUser(ctx, hashToken(cookie.Value))
	if errors.Is(err, ErrNotFound) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, err
	}
	if user.Disabled || time.Now().After(expires) {
		return nil, nil, false, nil
	}
	return user, nil, true, nil
}

// stillSignedIn checks the sign-in of a long request again.
func (s *Server) stillSignedIn(r *http.Request) bool {
	if !s.authEnabled() {
		return true
	}
	user, _, _, err := s.identify(r)
	return err != nil || user != nil
}

func (s *Server) firstAdmin(ctx context.Context) (*User, error) {
	users, err := s.auth.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	for _, user := range users {
		if user.IsAdmin() && !user.Disabled {
			return user, nil
		}
	}
	return nil, nil
}

func (s *Server) touchToken(id string) {
	s.auth.mu.Lock()
	last := s.auth.tokenTouched[id]
	now := time.Now()
	due := now.Sub(last) >= tokenTouchInterval
	if due {
		s.auth.tokenTouched[id] = now
	}
	s.auth.mu.Unlock()
	if due {
		if err := s.auth.store.TouchAccessToken(context.Background(), id, now.UTC()); err != nil {
			s.logger.Warn("record access token use", "error", err)
		}
	}
}

// sameOrigin refuses cookie-authenticated requests started by another site,
// which covers both CSRF and cross-site WebSocket hijacking. Browsers send
// Origin on WebSockets and on every non-GET fetch.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		return r.Header.Get("Sec-Fetch-Site") != "cross-site"
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := r.Host
	if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" {
		host = strings.TrimSpace(strings.Split(forwarded, ",")[0])
	}
	return strings.EqualFold(parsed.Host, host)
}

// ownsPathResource checks the resource id in paths such as /sessions/{id},
// /terminal/{id}, /preview/{id}/..., /opencode/{id}/..., /tasks/{id},
// /schedules/{id} and /workspace-templates/{id}. Unknown ids pass through so
// handlers can answer 404 themselves.
func (s *Server) ownsPathResource(r *http.Request) bool {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
	if len(parts) < 2 || parts[1] == "" {
		return true
	}
	id := parts[1]
	s.mu.RLock()
	defer s.mu.RUnlock()
	switch parts[0] {
	case "sessions", "terminal", "preview", "opencode":
		if session := s.sessions[id]; session != nil {
			return s.canSee(r, session.OwnerID)
		}
	case "tasks":
		if task := s.tasks[id]; task != nil {
			return s.canSee(r, task.OwnerID)
		}
	case "schedules":
		if schedule := s.schedules[id]; schedule != nil {
			return s.canSee(r, schedule.OwnerID)
		}
	case "workspace-templates":
		if template := s.workspaceTemplates[id]; template != nil {
			return s.canSee(r, template.OwnerID)
		}
	}
	return true
}

// canAccessSession guards the proxies that find their session from a Referer
// or cookie rather than the path.
func (s *Server) canAccessSession(r *http.Request, id string) bool {
	if !s.authEnabled() {
		return true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	session := s.sessions[id]
	return session != nil && s.canSee(r, session.OwnerID)
}

// requireAdmin answers 403 and returns false for non-admins.
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if !s.authEnabled() || UserFrom(r.Context()).IsAdmin() {
		return true
	}
	writeError(w, http.StatusForbidden, "only administrators can do this")
	return false
}

// claimUnowned gives everything created before accounts existed to the first
// admin, so an upgraded server keeps its workspaces.
func (s *Server) claimUnowned(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, session := range s.sessions {
		if session.OwnerID == "" {
			session.OwnerID = userID
			s.saveSessionLocked(session)
		}
	}
	for _, task := range s.tasks {
		if task.OwnerID == "" {
			task.OwnerID = userID
			s.saveTaskLocked(task)
		}
	}
	for _, schedule := range s.schedules {
		if schedule.OwnerID == "" {
			schedule.OwnerID = userID
			s.saveScheduleLocked(schedule)
		}
	}
	for _, template := range s.workspaceTemplates {
		if template.OwnerID == "" {
			template.OwnerID = userID
			if err := s.saveWorkspaceTemplateLocked(template); err != nil {
				s.logger.Warn("assign workspace template owner", "template_id", template.ID, "error", err)
			}
		}
	}
}

// ClaimUnownedFor is used by the CLI-created first admin on the next start.
func (s *Server) ClaimUnownedFor(ctx context.Context) error {
	if !s.authEnabled() {
		return nil
	}
	admin, err := s.firstAdmin(ctx)
	if err != nil || admin == nil {
		return err
	}
	s.claimUnowned(admin.ID)
	return nil
}

// userNames maps account ids to display names for admins; others get nothing.
func (s *Server) userNames(r *http.Request) map[string]string {
	names := map[string]string{}
	if !s.authEnabled() || !UserFrom(r.Context()).IsAdmin() {
		return names
	}
	users, err := s.auth.store.ListUsers(r.Context())
	if err != nil {
		s.logger.Warn("list users for system view", "error", err)
		return names
	}
	for _, user := range users {
		names[user.ID] = user.Name
	}
	return names
}

// NewUserID returns a random account id.
func NewUserID() (string, error) { return newID("usr_") }
