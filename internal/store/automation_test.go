package store

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"anvil/internal/server"
)

func TestScopedTokenIsLimited(t *testing.T) {
	h := newAuthHarness(t, nil)
	admin := h.browser()
	admin.expect(http.StatusCreated, "POST", "/auth/setup", map[string]string{"setupCode": "ABCD-EFGH-JKLM", "name": "A", "email": "a@example.test", "password": "correct horse battery"})
	create := func(scopes ...string) *client {
		body := map[string]any{"name": "smith", "password": "correct horse battery", "scopes": scopes}
		created := admin.expect(http.StatusCreated, "POST", "/me/tokens", body)
		return &client{h: h, http: &http.Client{}, token: created["token"].(string)}
	}
	if scoped := admin.expect(http.StatusCreated, "POST", "/me/tokens", map[string]any{"name": "limited", "password": "correct horse battery", "scopes": []string{"read"}}); scoped["warning"] != nil {
		t.Fatalf("a token with scopes has no warning: %v", scoped)
	}
	admin.expect(http.StatusBadRequest, "POST", "/me/tokens", map[string]any{"name": "x", "password": "correct horse battery", "scopes": []string{"everything"}})

	tasks := create("tasks")
	tasks.expect(http.StatusOK, "GET", "/tasks", nil)
	tasks.expect(http.StatusForbidden, "GET", "/sessions", nil)
	tasks.expect(http.StatusForbidden, "GET", "/me/tokens", nil)
	tasks.expect(http.StatusForbidden, "POST", "/me/tokens", map[string]any{"name": "more", "password": "correct horse battery"})
	tasks.expect(http.StatusForbidden, "GET", "/settings", nil)
	// Exchanging it for a browser sign-in would lift its limits.
	tasks.expect(http.StatusForbidden, "POST", "/auth/app-session", nil)
	tasks.expect(http.StatusForbidden, "POST", "/anvil/mcp", map[string]any{})
	create().expect(http.StatusOK, "GET", "/me/tokens", nil)

	listed := admin.expect(http.StatusOK, "GET", "/me/tokens", nil)["tokens"].([]any)
	limited := 0
	for _, token := range listed {
		if scopes, ok := token.(map[string]any)["scopes"].([]any); ok && len(scopes) == 1 && scopes[0] == "tasks" {
			limited++
		}
	}
	if len(listed) != 3 || limited != 1 { // smith (tasks), smith (full) and limited (read)
		t.Fatalf("tokens = %v", listed)
	}
}

func TestTokensAndSessionsFromBeforeScopesAndLabels(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anvil.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.CreateUser(ctx, &server.User{ID: "u1", Email: "a@example.test", Role: server.RoleAdmin, CreatedAt: time.Now()}, "x"); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateAccessToken(ctx, &server.AccessToken{ID: "old", UserID: "u1", Name: "old", CreatedAt: time.Now()}, "hash"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSession(ctx, &server.Session{ID: "old", Status: "running", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`ALTER TABLE access_tokens DROP COLUMN scopes`, `ALTER TABLE sessions DROP COLUMN labels_json`} {
		if _, err := db.db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	if db, err = OpenSQLite(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, token, err := db.AccessTokenUser(ctx, "hash"); err != nil || len(token.Scopes) != 0 {
		t.Fatalf("old token = %+v, %v; want full access", token, err)
	}
	if err := db.SaveSession(ctx, &server.Session{ID: "new", Status: "running", Labels: map[string]string{"smith": "1"}, CreatedAt: time.Now().Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	sessions, err := db.LoadSessions(ctx)
	if err != nil || len(sessions) != 2 || sessions[0].Labels != nil || sessions[1].Labels["smith"] != "1" {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
}
