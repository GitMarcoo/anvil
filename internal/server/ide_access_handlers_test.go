package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

type recordingIDEAccessManager struct {
	grantedSession *Session
	grantedUser    string
	revokedSession *Session
	revokedUser    string
	err            error
}

func (m *recordingIDEAccessManager) Grant(_ context.Context, session *Session, username string) error {
	m.grantedSession = cloneSession(session)
	m.grantedUser = username
	return m.err
}

func (m *recordingIDEAccessManager) Revoke(_ context.Context, session *Session, username string) error {
	m.revokedSession = cloneSession(session)
	m.revokedUser = username
	return m.err
}

func TestGrantSessionIDEAccessRequiresAPIAuthentication(t *testing.T) {
	t.Setenv("ANVIL_IDE_USER", "marco")
	srv := New(nil, nil, "")
	srv.setSession(&Session{ID: "session-1", Status: "running", WorkspacePath: "/var/lib/anvil/workspaces/anvil-session-1/repo"})

	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/sessions/session-1/ide-access", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusServiceUnavailable, response.Body.String())
	}
}

func TestGrantAndRevokeSessionIDEAccess(t *testing.T) {
	t.Setenv("ANVIL_IDE_USER", "marco")
	manager := &recordingIDEAccessManager{}
	srv := New(nil, nil, "api-secret")
	srv.SetIDEAccessManager(manager)
	srv.setSession(&Session{ID: "session-1", Status: "running", Mode: "opencode-web", WorkspacePath: "/var/lib/anvil/workspaces/anvil-session-1/repo"})

	grantRequest := httptest.NewRequest(http.MethodPost, "/sessions/session-1/ide-access", nil)
	grantRequest.Header.Set("Authorization", "Bearer api-secret")
	grantResponse := httptest.NewRecorder()
	srv.Handler().ServeHTTP(grantResponse, grantRequest)
	if grantResponse.Code != http.StatusOK {
		t.Fatalf("grant status = %d, want %d; body = %s", grantResponse.Code, http.StatusOK, grantResponse.Body.String())
	}
	var granted Session
	if err := json.NewDecoder(grantResponse.Body).Decode(&granted); err != nil {
		t.Fatal(err)
	}
	if manager.grantedSession == nil || manager.grantedSession.ID != "session-1" || manager.grantedUser != "marco" || granted.IDEAccessUser != "marco" {
		t.Fatalf("granted session = %+v; manager = %+v", granted, manager)
	}
	if got := srv.sessionSnapshot("session-1").IDEAccessUser; got != "marco" {
		t.Fatalf("stored IDE access user = %q, want marco", got)
	}

	revokeRequest := httptest.NewRequest(http.MethodDelete, "/sessions/session-1/ide-access", nil)
	revokeRequest.Header.Set("Authorization", "Bearer api-secret")
	revokeResponse := httptest.NewRecorder()
	srv.Handler().ServeHTTP(revokeResponse, revokeRequest)
	if revokeResponse.Code != http.StatusOK {
		t.Fatalf("revoke status = %d, want %d; body = %s", revokeResponse.Code, http.StatusOK, revokeResponse.Body.String())
	}
	var revoked Session
	if err := json.NewDecoder(revokeResponse.Body).Decode(&revoked); err != nil {
		t.Fatal(err)
	}
	if manager.revokedSession == nil || manager.revokedSession.IDEAccessUser != "marco" || manager.revokedUser != "marco" || revoked.IDEAccessUser != "" {
		t.Fatalf("revoked session = %+v; manager = %+v", revoked, manager)
	}
}

func TestGrantSessionIDEAccessRequiresConfiguredUser(t *testing.T) {
	t.Setenv("ANVIL_IDE_USER", "")
	manager := &recordingIDEAccessManager{}
	srv := New(nil, nil, "api-secret")
	srv.SetIDEAccessManager(manager)
	srv.setSession(&Session{ID: "session-1", Status: "running", WorkspacePath: "/var/lib/anvil/workspaces/anvil-session-1/repo"})
	request := httptest.NewRequest(http.MethodPost, "/sessions/session-1/ide-access", nil)
	request.Header.Set("Authorization", "Bearer api-secret")
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusServiceUnavailable, response.Body.String())
	}
	if manager.grantedSession != nil {
		t.Fatal("IDE access manager was called without a configured IDE user")
	}
}

func TestPublicConfigOnlyExposesIDEAccessWhenTokenAndUserAreConfigured(t *testing.T) {
	t.Setenv("ANVIL_IDE_USER", "marco")
	srv := New(nil, nil, "api-secret")
	request := httptest.NewRequest(http.MethodGet, "/config", nil)
	request.Header.Set("Authorization", "Bearer api-secret")
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusOK, response.Body.String())
	}
	var config PublicConfig
	if err := json.NewDecoder(response.Body).Decode(&config); err != nil {
		t.Fatal(err)
	}
	if !config.IDEAccessEnabled || config.IDEAccessUser != "marco" {
		t.Fatalf("IDE config = %+v, want IDE access enabled for marco", config)
	}

	srv = New(nil, nil, "")
	response = httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/config", nil))
	config = PublicConfig{}
	if err := json.NewDecoder(response.Body).Decode(&config); err != nil {
		t.Fatal(err)
	}
	if config.IDEAccessEnabled || config.IDEAccessUser != "" {
		t.Fatalf("IDE access config without API token = %+v, want disabled and hidden", config)
	}
}

func TestResolveIDEWorkspaceRequiresSessionOwnedRepositoryPath(t *testing.T) {
	root := t.TempDir()
	sessionRoot := filepath.Join(root, "anvil-session-1")
	repoPath := filepath.Join(sessionRoot, "repo")
	if err := os.MkdirAll(repoPath, 0o700); err != nil {
		t.Fatal(err)
	}

	gotRoot, gotRepo, err := resolveIDEWorkspace(&Session{ID: "session-1", WorkspacePath: repoPath})
	if err != nil {
		t.Fatal(err)
	}
	if gotRoot != sessionRoot || gotRepo != repoPath {
		t.Fatalf("resolved paths = (%q, %q), want (%q, %q)", gotRoot, gotRepo, sessionRoot, repoPath)
	}

	if _, _, err := resolveIDEWorkspace(&Session{ID: "other-session", WorkspacePath: repoPath}); err == nil {
		t.Fatal("expected mismatched session path to be rejected")
	}
	if _, _, err := resolveIDEWorkspace(&Session{ID: "session-1", WorkspacePath: filepath.Join(root, "other-repo")}); err == nil {
		t.Fatal("expected non-repository workspace path to be rejected")
	}
}
