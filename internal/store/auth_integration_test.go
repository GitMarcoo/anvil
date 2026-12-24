package store

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anvil/internal/server"
)

// These tests run the real HTTP handler with accounts on, backed by SQLite.

type authHarness struct {
	t   *testing.T
	ts  *httptest.Server
	db  *SQLite
	srv *server.Server
}

func newAuthHarness(t *testing.T, seed func(*SQLite)) *authHarness {
	return newAuthHarnessWith(t, seed, nil)
}

func newAuthHarnessWith(t *testing.T, seed func(*SQLite), configure func(*server.Server, *SQLite)) *authHarness {
	t.Helper()
	db, err := OpenSQLite(filepath.Join(t.TempDir(), "anvil.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if seed != nil {
		seed(db)
	}
	creator := func(ctx context.Context, req server.CreateSessionRequest, id string, logger *slog.Logger) (*server.Session, error) {
		return &server.Session{ID: id, Status: "running", Mode: "terminal", RepositoryURL: req.RepositoryURL, CreatedAt: time.Now().UTC()}, nil
	}
	srv := server.NewWithSessions(nil, creator, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx := context.Background()
	if err := srv.LoadSessions(ctx, db); err != nil {
		t.Fatal(err)
	}
	srv.SetSessionStore(db)
	srv.SetTaskStore(db)
	srv.SetScheduleStore(db)
	srv.SetWorkspaceTemplateStore(db)
	srv.SetAuthStore(db, "ABCD-EFGH-JKLM")
	if configure != nil {
		configure(srv, db)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &authHarness{t: t, ts: ts, db: db, srv: srv}
}

// client is a browser-like client with its own cookie jar.
type client struct {
	h     *authHarness
	http  *http.Client
	token string
}

func (h *authHarness) browser() *client {
	jar, _ := cookiejar.New(nil)
	return &client{h: h, http: &http.Client{Jar: jar}}
}

func (c *client) do(method, path string, body any, headers ...string) (int, map[string]any) {
	c.h.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, c.h.ts.URL+path, reader)
	if err != nil {
		c.h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.h.ts.URL)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.h.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var decoded map[string]any
	_ = json.Unmarshal(data, &decoded)
	return resp.StatusCode, decoded
}

func (c *client) expect(want int, method, path string, body any) map[string]any {
	c.h.t.Helper()
	status, decoded := c.do(method, path, body)
	if status != want {
		c.h.t.Fatalf("%s %s: status %d, want %d (%v)", method, path, status, want, decoded)
	}
	return decoded
}

func sessionIDs(decoded map[string]any) []string {
	var ids []string
	list, _ := decoded["sessions"].([]any)
	for _, item := range list {
		ids = append(ids, item.(map[string]any)["id"].(string))
	}
	return ids
}

func waitForSession(t *testing.T, c *client, id string) {
	t.Helper()
	for i := 0; i < 50; i++ {
		if status, decoded := c.do(http.MethodGet, "/sessions/"+id, nil); status == http.StatusOK && decoded["status"] == "running" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("session %s never started", id)
}

func setupAdmin(t *testing.T, h *authHarness) *client {
	admin := h.browser()
	admin.expect(http.StatusCreated, http.MethodPost, "/auth/setup", map[string]string{"setupCode": "abcd-efgh-jklm", "name": "Admin", "email": "Admin@Example.com", "password": "correct horse battery"})
	return admin
}

func TestAccountsSetupClaimsExistingWorkAndRequiresSignIn(t *testing.T) {
	h := newAuthHarness(t, func(db *SQLite) {
		if err := db.SaveSession(context.Background(), &server.Session{ID: "legacy", Status: "stopped", Mode: "terminal", CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	})
	anonymous := h.browser()
	status := anonymous.expect(http.StatusOK, http.MethodGet, "/auth/status", nil)
	if status["setupRequired"] != true {
		t.Fatalf("setup should be required: %v", status)
	}
	anonymous.expect(http.StatusUnauthorized, http.MethodGet, "/sessions", nil)
	anonymous.expect(http.StatusUnauthorized, http.MethodGet, "/sessions/legacy", nil)
	anonymous.expect(http.StatusOK, http.MethodGet, "/healthz", nil)

	anonymous.expect(http.StatusForbidden, http.MethodPost, "/auth/setup", map[string]string{"setupCode": "WRONG", "email": "a@example.com", "password": "correct horse battery"})
	admin := setupAdmin(t, h)
	// Setup works only once.
	h.browser().expect(http.StatusConflict, http.MethodPost, "/auth/setup", map[string]string{"setupCode": "ABCD-EFGH-JKLM", "email": "b@example.com", "password": "correct horse battery"})

	me := admin.expect(http.StatusOK, http.MethodGet, "/me", nil)
	if me["email"] != "admin@example.com" || me["role"] != "admin" {
		t.Fatalf("unexpected admin: %v", me)
	}
	if ids := sessionIDs(admin.expect(http.StatusOK, http.MethodGet, "/sessions", nil)); len(ids) != 1 || ids[0] != "legacy" {
		t.Fatalf("admin should own the pre-accounts session, got %v", ids)
	}
	// Ownership is persisted.
	sessions, err := h.db.LoadSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sessions[0].OwnerID != me["id"] {
		t.Fatalf("legacy session owner = %q, want %q", sessions[0].OwnerID, me["id"])
	}

	admin.expect(http.StatusNoContent, http.MethodPost, "/auth/logout", nil)
	admin.expect(http.StatusUnauthorized, http.MethodGet, "/sessions", nil)
	admin.expect(http.StatusUnauthorized, http.MethodPost, "/auth/login", map[string]string{"email": "admin@example.com", "password": "wrong password!"})
	admin.expect(http.StatusOK, http.MethodPost, "/auth/login", map[string]string{"email": "ADMIN@example.com", "password": "correct horse battery"})
	admin.expect(http.StatusOK, http.MethodGet, "/sessions", nil)
}

func TestAccountsUsersOnlySeeTheirOwnWork(t *testing.T) {
	h := newAuthHarness(t, nil)
	admin := setupAdmin(t, h)
	adminSession := admin.expect(http.StatusAccepted, http.MethodPost, "/sessions", map[string]string{"repo": "https://git.example.com/me/anvil.git", "mode": "terminal"})["id"].(string)
	waitForSession(t, admin, adminSession)

	invite := admin.expect(http.StatusCreated, http.MethodPost, "/admin/invites", map[string]string{"role": "member"})
	token := invite["token"].(string)
	member := h.browser()
	member.expect(http.StatusOK, http.MethodGet, "/auth/invites/"+token, nil)
	member.expect(http.StatusCreated, http.MethodPost, "/auth/signup", map[string]string{"invite": token, "name": "Sam", "email": "sam@example.com", "password": "another good password"})
	// An invite works once.
	h.browser().expect(http.StatusForbidden, http.MethodPost, "/auth/signup", map[string]string{"invite": token, "email": "eve@example.com", "password": "another good password"})

	if ids := sessionIDs(member.expect(http.StatusOK, http.MethodGet, "/sessions", nil)); len(ids) != 0 {
		t.Fatalf("member sees someone else's sessions: %v", ids)
	}
	for _, path := range []string{"/sessions/" + adminSession, "/sessions/" + adminSession + "/diff", "/terminal/" + adminSession, "/preview/" + adminSession + "/5173/", "/opencode/" + adminSession + "/x"} {
		if status, _ := member.do(http.MethodGet, path, nil); status != http.StatusNotFound {
			t.Fatalf("member GET %s = %d, want 404", path, status)
		}
	}
	member.expect(http.StatusNotFound, http.MethodDelete, "/sessions/"+adminSession, nil)
	member.expect(http.StatusNotFound, http.MethodPost, "/sessions/"+adminSession+"/stop", nil)

	memberSession := member.expect(http.StatusAccepted, http.MethodPost, "/sessions", map[string]string{"repo": "https://git.example.com/sam/app.git", "mode": "terminal"})["id"].(string)
	waitForSession(t, member, memberSession)
	if ids := sessionIDs(admin.expect(http.StatusOK, http.MethodGet, "/sessions", nil)); len(ids) != 1 || ids[0] != adminSession {
		t.Fatalf("admin should only see their own session, got %v", ids)
	}
	admin.expect(http.StatusNotFound, http.MethodGet, "/sessions/"+memberSession, nil)

	// Admins manage people, not their work.
	users := admin.expect(http.StatusOK, http.MethodGet, "/admin/users", nil)["users"].([]any)
	if len(users) != 2 {
		t.Fatalf("want 2 users, got %v", users)
	}
	member.expect(http.StatusForbidden, http.MethodGet, "/admin/users", nil)
	member.expect(http.StatusForbidden, http.MethodPost, "/admin/invites", map[string]string{})
	member.expect(http.StatusForbidden, http.MethodPut, "/settings/sandbox", map[string]bool{"claudeRemoteControl": true})

	// Disabling a member signs them out.
	samID := ""
	for _, raw := range users {
		user := raw.(map[string]any)
		if user["email"] == "sam@example.com" {
			samID = user["id"].(string)
		}
	}
	admin.expect(http.StatusOK, http.MethodPatch, "/admin/users/"+samID, map[string]bool{"disabled": true})
	member.expect(http.StatusUnauthorized, http.MethodGet, "/sessions", nil)
}

func TestAccountsAccessTokensAndCrossSiteRequests(t *testing.T) {
	h := newAuthHarness(t, nil)
	admin := setupAdmin(t, h)

	// Creating a token needs the current password.
	admin.expect(http.StatusForbidden, http.MethodPost, "/me/tokens", map[string]any{"name": "script", "password": "nope nope nope"})
	created := admin.expect(http.StatusCreated, http.MethodPost, "/me/tokens", map[string]any{"name": "script", "expiresInDays": 30, "password": "correct horse battery"})
	token := created["token"].(string)
	if warning, _ := created["warning"].(string); !strings.Contains(warning, "full access") {
		t.Fatalf("a token without scopes should say it has full access: %v", created)
	}
	if !strings.HasPrefix(token, "anv_") {
		t.Fatalf("unexpected token %q", token)
	}
	listed := admin.expect(http.StatusOK, http.MethodGet, "/me/tokens", nil)["tokens"].([]any)
	if len(listed) != 1 || listed[0].(map[string]any)["last4"] != token[len(token)-4:] {
		t.Fatalf("token list: %v", listed)
	}

	script := &client{h: h, http: http.DefaultClient, token: token}
	script.expect(http.StatusOK, http.MethodGet, "/sessions", nil)
	tokenID := listed[0].(map[string]any)["id"].(string)
	admin.expect(http.StatusNoContent, http.MethodDelete, "/me/tokens/"+tokenID, nil)
	script.expect(http.StatusUnauthorized, http.MethodGet, "/sessions", nil)

	// A page on another site can't use the browser's sign-in.
	if status, _ := admin.do(http.MethodPost, "/sessions", map[string]string{"repo": "x"}, "Origin", "https://evil.example"); status != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d, want 403", status)
	}
	if status, _ := admin.do(http.MethodGet, "/terminal/x", nil, "Origin", "https://evil.example"); status != http.StatusForbidden {
		t.Fatalf("cross-site WebSocket handshake = %d, want 403", status)
	}

	// Changing the password signs out other browsers.
	other := h.browser()
	other.expect(http.StatusOK, http.MethodPost, "/auth/login", map[string]string{"email": "admin@example.com", "password": "correct horse battery"})
	admin.expect(http.StatusNoContent, http.MethodPut, "/me/password", map[string]string{"currentPassword": "correct horse battery", "newPassword": "an even better password"})
	other.expect(http.StatusUnauthorized, http.MethodGet, "/sessions", nil)
	admin.expect(http.StatusOK, http.MethodGet, "/sessions", nil)
}

func TestAccountsLoginIsRateLimited(t *testing.T) {
	h := newAuthHarness(t, nil)
	setupAdmin(t, h)
	attacker := h.browser()
	for i := 0; i < 8; i++ {
		attacker.expect(http.StatusUnauthorized, http.MethodPost, "/auth/login", map[string]string{"email": "admin@example.com", "password": "guess guess guess"})
	}
	attacker.expect(http.StatusTooManyRequests, http.MethodPost, "/auth/login", map[string]string{"email": "admin@example.com", "password": "correct horse battery"})
}

func TestAppSessionTurnsAnAccessTokenIntoADashboardSignIn(t *testing.T) {
	h := newAuthHarness(t, nil)
	admin := setupAdmin(t, h)
	token := admin.expect(http.StatusCreated, http.MethodPost, "/me/tokens", map[string]any{"name": "iPhone", "password": "correct horse battery"})["token"].(string)

	// A browser sign-in alone can't start one (no token).
	admin.expect(http.StatusUnauthorized, http.MethodPost, "/auth/app-session", nil)
	// A bad token is refused.
	bad := h.browser()
	bad.token = "anv_not-a-real-token"
	bad.expect(http.StatusUnauthorized, http.MethodPost, "/auth/app-session", nil)

	// The app's web view: the token gives it a cookie, then it works without the token.
	app := h.browser()
	app.token = token
	if me := app.expect(http.StatusOK, http.MethodPost, "/auth/app-session", nil); me["email"] != "admin@example.com" {
		t.Fatalf("app-session user = %v", me)
	}
	app.token = ""
	app.expect(http.StatusOK, http.MethodGet, "/sessions", nil)
}
