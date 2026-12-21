package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
	"anvil/internal/secretbox"
)

type usersOnlyAuthStore struct {
	AuthStore
	users map[string]*User
}

func (s usersOnlyAuthStore) UserByID(_ context.Context, id string) (*User, error) {
	if user, ok := s.users[id]; ok {
		return user, nil
	}
	return nil, errors.New("not found")
}

func (s usersOnlyAuthStore) ListUsers(context.Context) ([]*User, error) {
	var users []*User
	for _, user := range s.users {
		users = append(users, user)
	}
	return users, nil
}

// memberServer is a server with accounts where m1 is a member with the given
// git connections; each SecretSealed holds the plain token until sealed here.
func memberServer(t *testing.T, executor Executor, publisher SessionPublisher, connections ...*Connection) *Server {
	t.Helper()
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, connection := range connections {
		token := connection.SecretSealed
		if connection.SecretSealed, err = box.Seal(token, connection.ID); err != nil {
			t.Fatal(err)
		}
	}
	srv := NewWithSessionPublisher(executor, nil, nil, publisher, slog.Default())
	srv.SetAuthStore(usersOnlyAuthStore{users: map[string]*User{"m1": {ID: "m1", Email: "m@example.test", Role: RoleMember}}}, "")
	srv.SetConnectionStore(listOnlyConnectionStore{connections: connections}, box, "")
	return srv
}

func TestMemberTasksNeverUseTheServersForgejoToken(t *testing.T) {
	t.Setenv("ANVIL_FORGEJO_URL", "https://forgejo.server.test")
	t.Setenv("ANVIL_FORGEJO_TOKEN", "server-token")
	ran := make(chan config.RunConfig, 1)
	executor := func(_ context.Context, cfg config.RunConfig, _ *slog.Logger) error {
		ran <- cfg
		return nil
	}

	// A connection to a host Anvil can't open pull requests on lets the
	// member clone, but gives no API token: the server's must not stand in
	// for it, at any URL they name.
	other := &Connection{ID: "c1", OwnerID: "m1", Kind: ConnectionGit, Provider: "bitbucket", BaseURL: "https://bitbucket.test", SecretSealed: "member-other"}
	srv := memberServer(t, executor, nil, other)
	req := CreateTaskRequest{RepositoryURL: "https://bitbucket.test/o/r.git", Task: "x", CreatePR: true, ForgejoURL: "https://attacker.test"}
	if _, status, err := srv.submitTaskFor(req, "", "m1"); status != http.StatusForbidden || err == nil {
		t.Fatalf("member task with the server's token = %d, %v; want 403", status, err)
	}
	select {
	case cfg := <-ran:
		t.Fatalf("task ran with forgejo %q token %q", cfg.ForgejoURL, cfg.ForgejoToken)
	case <-time.After(100 * time.Millisecond):
	}

	// Their own Forgejo, GitLab or GitHub connection is used instead of the
	// URL they named.
	for _, provider := range []string{"forgejo", "gitlab", "github"} {
		own := &Connection{ID: "c2", OwnerID: "m1", Kind: ConnectionGit, Provider: provider, BaseURL: "https://" + provider + ".member.test", SecretSealed: "member-" + provider}
		srv = memberServer(t, executor, nil, own)
		req.RepositoryURL = "https://" + provider + ".member.test/o/r.git"
		if _, status, err := srv.submitTaskFor(req, "", "m1"); err != nil {
			t.Fatalf("member task with own %s = %d, %v", provider, status, err)
		}
		select {
		case cfg := <-ran:
			if cfg.ForgejoURL != own.BaseURL || cfg.ForgejoToken != "member-"+provider || cfg.ForgeProvider != provider {
				t.Fatalf("task git host = %q %q %q, want the member's own %s", cfg.ForgeProvider, cfg.ForgejoURL, cfg.ForgejoToken, provider)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the run never started")
		}
	}
}

func TestMemberSessionPublishNeverUsesTheServersForgejoToken(t *testing.T) {
	t.Setenv("ANVIL_FORGEJO_URL", "https://forgejo.server.test")
	t.Setenv("ANVIL_FORGEJO_TOKEN", "server-token")
	published := make(chan PublishSessionRequest, 1)
	publisher := func(_ context.Context, _ *Session, req PublishSessionRequest, _ *slog.Logger) (PublishSessionResponse, error) {
		published <- req
		return PublishSessionResponse{}, nil
	}
	other := &Connection{ID: "c1", OwnerID: "m1", Kind: ConnectionGit, Provider: "bitbucket", BaseURL: "https://bitbucket.test", SecretSealed: "member-other"}
	srv := memberServer(t, nil, publisher, other)
	srv.setSession(&Session{ID: "s1", OwnerID: "m1", Status: "running", WorkspacePath: t.TempDir(), RepositoryURL: "https://bitbucket.test/o/r.git"})

	publish := func(body string) int {
		req := httptest.NewRequest(http.MethodPost, "/sessions/s1/publish", strings.NewReader(body))
		req.SetPathValue("id", "s1")
		rec := httptest.NewRecorder()
		srv.publishSession(rec, req)
		return rec.Code
	}
	if code := publish(`{"createPR":true,"forgejoURL":"https://attacker.test"}`); code != http.StatusForbidden {
		t.Fatalf("publish status = %d, want 403", code)
	}
	select {
	case req := <-published:
		t.Fatalf("published with forgejo %q token %q", req.ForgejoURL, req.ForgejoToken)
	default:
	}
	// Publishing without a pull request needs no Forgejo token.
	if code := publish(`{}`); code != http.StatusOK {
		t.Fatalf("publish without a pull request = %d, want 200", code)
	}
	<-published

	// With their own GitLab connection, the pull request uses it.
	gitlab := &Connection{ID: "c2", OwnerID: "m1", Kind: ConnectionGit, Provider: "gitlab", BaseURL: "https://gitlab.member.test", SecretSealed: "member-gitlab"}
	srv = memberServer(t, nil, publisher, gitlab)
	srv.setSession(&Session{ID: "s1", OwnerID: "m1", Status: "running", WorkspacePath: t.TempDir(), RepositoryURL: "https://gitlab.member.test/g/r.git"})
	if code := publish(`{"createPR":true,"forgejoURL":"https://attacker.test"}`); code != http.StatusOK {
		t.Fatalf("publish with own GitLab = %d, want 200", code)
	}
	if req := <-published; req.ForgeProvider != "gitlab" || req.ForgejoURL != "https://gitlab.member.test" || req.ForgejoToken != "member-gitlab" {
		t.Fatalf("published with %q %q %q, want the member's GitLab", req.ForgeProvider, req.ForgejoURL, req.ForgejoToken)
	}
}

func TestMemberGitNeverFallsBackToTheServersAccess(t *testing.T) {
	github := &Connection{ID: "c1", OwnerID: "m1", Kind: ConnectionGit, Provider: "github", BaseURL: "https://github.test", SecretSealed: "member-github"}
	srv := memberServer(t, nil, nil, github)
	// A token that can't be opened, as when the master key changed.
	github.SecretSealed = "not-sealed"
	ctx := srv.gitContext(context.Background(), "m1", "", "https://github.test/o/r.git")
	if !gitpkg.DeniesServerAccess(ctx) {
		t.Fatal("a member whose token is unavailable got the server's git access")
	}
}

func TestMCPToolsActAsTheAccountIsNow(t *testing.T) {
	srv := memberServer(t, nil, nil)
	// The MCP server was made while m1 was an admin; m1 is a member now.
	tools := &mcpTools{api: srv.Handler(), server: srv, user: &User{ID: "m1", Email: "m@example.test", Role: RoleAdmin}}
	status, body, err := tools.call(context.Background(), http.MethodGet, "/admin/users", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusForbidden {
		t.Fatalf("demoted admin listing users through MCP = %d %s, want 403", status, body)
	}
}
