package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"anvil/internal/secretbox"
	"anvil/internal/server"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeForgejo plays a Forgejo server: its API, OAuth/OIDC provider and git
// smart-HTTP endpoints.
type fakeForgejo struct {
	*httptest.Server
	token string

	mu         sync.Mutex
	pushes     []string
	pulls      []map[string]string
	gitAuth    string
	codeIssued string
	verifier   string
}

func newFakeForgejo(t *testing.T) *fakeForgejo {
	f := &fakeForgejo{token: "forgejo-secret-token"}
	mux := http.NewServeMux()
	authorized := func(r *http.Request) bool {
		return r.Header.Get("Authorization") == "token "+f.token || r.Header.Get("Authorization") == "Bearer "+f.token || r.Header.Get("Authorization") == "Bearer oauth-access"
	}
	mux.HandleFunc("GET /api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"9.0.0+gitea-1.22.0"}`)
	})
	mux.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"login":"sam"}`)
	})
	mux.HandleFunc("GET /api/v1/user/repos", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"full_name":"sam/app","ssh_url":"ssh://git@%s/sam/app.git","html_url":"x"}]`, r.Host)
	})
	mux.HandleFunc("GET /api/v1/repos/sam/app", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"default_branch":"main"}`)
	})
	mux.HandleFunc("POST /api/v1/repos/sam/app/pulls", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.pulls = append(f.pulls, body)
		f.mu.Unlock()
		fmt.Fprint(w, `{"number":7,"html_url":"https://forgejo.example/sam/app/pulls/7"}`)
	})
	mux.HandleFunc("POST /sam/app.git/git-receive-pack", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.pushes = append(f.pushes, string(body))
		f.gitAuth = r.Header.Get("Authorization")
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		fmt.Fprint(w, "0000")
	})
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		fmt.Fprintf(w, `{"authorization_endpoint":"%s/login/oauth/authorize","token_endpoint":"%s/login/oauth/access_token","userinfo_endpoint":"%s/login/oauth/userinfo"}`, base, base, base)
	})
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		f.verifier = r.PostForm.Get("code_verifier")
		ok := r.PostForm.Get("code") == f.codeIssued
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"oauth-access","refresh_token":"oauth-refresh","token_type":"bearer","expires_in":3600}`)
	})
	mux.HandleFunc("GET /login/oauth/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer oauth-access" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"sub":"42","email":"robin@example.com","email_verified":true,"name":"Robin","preferred_username":"robin"}`)
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

type capturedAccess struct {
	mu     sync.Mutex
	access []server.SandboxAccess
}

func (c *capturedAccess) last() server.SandboxAccess {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.access[len(c.access)-1]
}

func newConnectionsHarness(t *testing.T) (*authHarness, *capturedAccess) {
	box, _, err := secretbox.Load("", filepath.Join(t.TempDir(), "master.key"), true)
	if err != nil {
		t.Fatal(err)
	}
	captured := &capturedAccess{}
	h := newAuthHarnessWith(t, nil, func(srv *server.Server, db *SQLite) {
		srv.SetConnectionStore(db, box, "")
		srv.SetOAuthStore(db)
		srv.SetSandboxConfigurator(func(ctx context.Context, access server.SandboxAccess) error {
			captured.mu.Lock()
			captured.access = append(captured.access, access)
			captured.mu.Unlock()
			return nil
		})
	})
	return h, captured
}

func receivePack(ref string) []byte {
	line := fmt.Sprintf("%s %s %s\x00report-status\n", strings.Repeat("0", 40), strings.Repeat("a", 40), ref)
	return []byte(fmt.Sprintf("%04x%s0000PACKDATA", len(line)+4, line))
}

func TestConnectionsBrokerAndAgentTools(t *testing.T) {
	forgejo := newFakeForgejo(t)
	h, captured := newConnectionsHarness(t)
	admin := setupAdmin(t, h)
	member := inviteMember(t, h, admin, "sam@example.com")
	repo := "ssh://git@" + hostOnly(forgejo.URL) + "/sam/app.git"

	// Without a connection, members can't use the server's git access.
	member.expect(http.StatusForbidden, http.MethodPost, "/sessions", map[string]string{"repo": repo, "mode": "terminal"})

	discovered := member.expect(http.StatusOK, http.MethodPost, "/me/connections/discover", map[string]string{"url": forgejo.URL})
	if discovered["provider"] != "forgejo" {
		t.Fatalf("discover: %v", discovered)
	}
	member.expect(http.StatusBadRequest, http.MethodPost, "/me/connections", map[string]any{"kind": "git", "baseUrl": forgejo.URL, "token": "wrong"})
	connection := member.expect(http.StatusCreated, http.MethodPost, "/me/connections", map[string]any{"kind": "git", "baseUrl": forgejo.URL, "token": forgejo.token})
	if connection["username"] != "sam" || connection["last4"] != "oken" {
		t.Fatalf("connection: %v", connection)
	}
	for key := range connection {
		if strings.Contains(strings.ToLower(key), "secret") || strings.Contains(fmt.Sprint(connection[key]), forgejo.token) {
			t.Fatalf("API leaked the token in %q: %v", key, connection)
		}
	}
	var sealed string
	if err := h.db.db.QueryRow(`SELECT secret_sealed FROM connections`).Scan(&sealed); err != nil || strings.Contains(sealed, forgejo.token) || !strings.HasPrefix(sealed, "v1:") {
		t.Fatalf("token not encrypted at rest: %q %v", sealed, err)
	}
	connID := connection["id"].(string)
	// Other people can't see or use it.
	admin.expect(http.StatusNotFound, http.MethodDelete, "/me/connections/"+connID, nil)
	if list := admin.expect(http.StatusOK, http.MethodGet, "/me/connections", nil)["connections"].([]any); len(list) != 0 {
		t.Fatalf("admin sees member connections: %v", list)
	}
	repos := member.expect(http.StatusOK, http.MethodGet, "/repositories", nil)["repositories"].([]any)
	if len(repos) != 1 {
		t.Fatalf("member repositories from own connection: %v", repos)
	}

	sessionID := member.expect(http.StatusAccepted, http.MethodPost, "/sessions", map[string]string{"repo": repo, "mode": "terminal"})["id"].(string)
	waitForSession(t, member, sessionID)
	if err := h.srv.PrepareSandbox(context.Background(), sessionID); err != nil {
		t.Fatal(err)
	}
	access := captured.last()
	if !strings.HasPrefix(access.Token, "ast_") || len(access.GitRewrites) != 1 || !strings.HasSuffix(access.GitRewrites[0].To, "/broker/git/"+connID+"/") {
		t.Fatalf("sandbox access: %+v", access)
	}
	if strings.Contains(fmt.Sprintf("%+v", access), forgejo.token) {
		t.Fatal("the git host token must never be sent to the sandbox")
	}

	push := func(token, ref string) int {
		req, _ := http.NewRequest(http.MethodPost, h.ts.URL+"/broker/git/"+connID+"/sam/app.git/git-receive-pack", bytes.NewReader(receivePack(ref)))
		req.Header.Set("Content-Type", "application/x-git-receive-pack-request")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := push("", "refs/heads/anvil/fix"); status != http.StatusUnauthorized {
		t.Fatalf("push without session token = %d", status)
	}
	if status := push(access.Token, "refs/heads/main"); status != http.StatusForbidden {
		t.Fatalf("push to main = %d, want 403", status)
	}
	if status := push(access.Token, "refs/tags/v1"); status != http.StatusForbidden {
		t.Fatalf("push of a tag = %d, want 403", status)
	}
	if status := push(access.Token, "refs/heads/anvil/fix"); status != http.StatusOK {
		t.Fatalf("push to session branch = %d", status)
	}
	forgejo.mu.Lock()
	gotAuth, pushes := forgejo.gitAuth, len(forgejo.pushes)
	forgejo.mu.Unlock()
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("sam:"+forgejo.token))
	if pushes != 1 || gotAuth != wantAuth {
		t.Fatalf("upstream push count %d auth %q", pushes, gotAuth)
	}
	if !strings.HasSuffix(forgejo.pushes[0], "PACKDATA") {
		t.Fatalf("push body not forwarded intact: %q", forgejo.pushes[0])
	}

	// The agent opens a merge request through Anvil's MCP tools.
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	httpClient := &http.Client{Transport: bearerTransport{token: access.Token}}
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: h.ts.URL + "/broker/mcp", HTTPClient: httpClient, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "create_merge_request", Arguments: map[string]any{"title": "Fix preview", "branch": "anvil/fix", "body": "Tested"}})
	if err != nil || result.IsError {
		t.Fatalf("create_merge_request: %v %+v", err, result)
	}
	session.Close()
	forgejo.mu.Lock()
	if len(forgejo.pulls) != 1 || forgejo.pulls[0]["head"] != "anvil/fix" || forgejo.pulls[0]["base"] != "main" {
		t.Fatalf("pull request: %v", forgejo.pulls)
	}
	forgejo.mu.Unlock()
	if detail := member.expect(http.StatusOK, http.MethodGet, "/sessions/"+sessionID, nil); detail["pullRequestUrl"] != "https://forgejo.example/sam/app/pulls/7" {
		t.Fatalf("session pull request url: %v", detail["pullRequestUrl"])
	}

	activity := member.expect(http.StatusOK, http.MethodGet, "/me/activity?connection="+connID, nil)["events"].([]any)
	actions := []string{}
	for _, event := range activity {
		actions = append(actions, event.(map[string]any)["action"].(string))
	}
	joined := strings.Join(actions, ",")
	for _, want := range []string{"mr.create", "git.push", "git.push.blocked", "connection.created"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("activity %v is missing %s", actions, want)
		}
	}

	// Deleting the session revokes its token.
	member.expect(http.StatusOK, http.MethodDelete, "/sessions/"+sessionID, nil)
	if status := push(access.Token, "refs/heads/anvil/fix"); status != http.StatusUnauthorized {
		t.Fatalf("push after delete = %d, want 401", status)
	}
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func hostOnly(raw string) string {
	parsed, _ := url.Parse(raw)
	return parsed.Hostname()
}

func inviteMember(t *testing.T, h *authHarness, admin *client, email string) *client {
	t.Helper()
	token := admin.expect(http.StatusCreated, http.MethodPost, "/admin/invites", map[string]string{"role": "member"})["token"].(string)
	member := h.browser()
	member.expect(http.StatusCreated, http.MethodPost, "/auth/signup", map[string]string{"invite": token, "email": email, "password": "another good password"})
	return member
}

func TestSignInWithForgejoInviteAndReturn(t *testing.T) {
	forgejo := newFakeForgejo(t)
	h, _ := newConnectionsHarness(t)
	admin := setupAdmin(t, h)
	provider := admin.expect(http.StatusOK, http.MethodPost, "/admin/sign-in-providers", map[string]any{"type": "forgejo", "name": "Forgejo", "baseUrl": forgejo.URL, "clientId": "anvil", "clientSecret": "client-secret", "connectGit": true})
	providerID := provider["provider"].(map[string]any)["id"].(string)
	if status := h.browser().expect(http.StatusOK, http.MethodGet, "/auth/status", nil); len(status["providers"].([]any)) != 1 {
		t.Fatalf("providers not listed: %v", status)
	}
	invite := admin.expect(http.StatusCreated, http.MethodPost, "/admin/invites", map[string]string{"role": "member"})["token"].(string)

	signIn := func(c *client, query string) *http.Response {
		t.Helper()
		noRedirect := *c.http
		noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := noRedirect.Get(h.ts.URL + "/auth/oauth/" + providerID + "/start" + query)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		location, _ := url.Parse(resp.Header.Get("Location"))
		if !strings.HasPrefix(location.String(), forgejo.URL+"/login/oauth/authorize") || location.Query().Get("code_challenge") == "" {
			t.Fatalf("start redirect: %s", location)
		}
		forgejo.mu.Lock()
		forgejo.codeIssued = "code-" + location.Query().Get("state")[:6]
		code := forgejo.codeIssued
		forgejo.mu.Unlock()
		resp, err = noRedirect.Get(h.ts.URL + "/auth/oauth/" + providerID + "/callback?code=" + code + "&state=" + location.Query().Get("state"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}

	// An unknown provider account without an invite is refused.
	stranger := h.browser()
	if resp := signIn(stranger, ""); !strings.Contains(resp.Header.Get("Location"), "authError") {
		t.Fatalf("stranger was let in: %s", resp.Header.Get("Location"))
	}
	// With an invite, signing in creates the account and connects Forgejo.
	robin := h.browser()
	if resp := signIn(robin, "?invite="+invite); resp.Header.Get("Location") != "/ui/" {
		t.Fatalf("invite sign-in: %s", resp.Header.Get("Location"))
	}
	forgejo.mu.Lock()
	if forgejo.verifier == "" {
		t.Fatal("PKCE verifier was not sent")
	}
	forgejo.mu.Unlock()
	me := robin.expect(http.StatusOK, http.MethodGet, "/me", nil)
	if me["email"] != "robin@example.com" || me["name"] != "Robin" {
		t.Fatalf("account: %v", me)
	}
	connections := robin.expect(http.StatusOK, http.MethodGet, "/me/connections", nil)["connections"].([]any)
	if len(connections) != 1 || connections[0].(map[string]any)["authType"] != "oauth" {
		t.Fatalf("git connection from sign-in: %v", connections)
	}
	// Password-only actions need a password first.
	robin.expect(http.StatusForbidden, http.MethodPost, "/me/tokens", map[string]any{"name": "x", "password": ""})
	robin.expect(http.StatusNoContent, http.MethodPut, "/me/password", map[string]string{"newPassword": "robin's new password"})

	// Later sign-ins with the same Forgejo account land in the same account.
	again := h.browser()
	if resp := signIn(again, ""); resp.Header.Get("Location") != "/ui/" {
		t.Fatalf("returning sign-in: %s", resp.Header.Get("Location"))
	}
	if again.expect(http.StatusOK, http.MethodGet, "/me", nil)["id"] != me["id"] {
		t.Fatal("returning sign-in opened another account")
	}
	_ = time.Second
}
