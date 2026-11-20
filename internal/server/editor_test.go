package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSessionEditorReturnsProxyURLAndStartupPage(t *testing.T) {
	starts := 0
	srv := New(nil, nil)
	srv.SetSessionEditorStarter(func(context.Context, *Session, string) (string, error) {
		starts++
		return "", nil
	})
	srv.setSession(&Session{ID: "session-1", Status: "running", WorkspacePath: "/workspace/repo", Sandbox: &Sandbox{Name: "anvil-session-1"}})

	for range 2 {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/sessions/session-1/editor", nil)
		srv.Handler().ServeHTTP(response, request)
		if response.Code != http.StatusOK || response.Body.String() != `{"url":"/preview/session-1/13337/"}`+"\n" {
			t.Fatalf("editor response = %d %s", response.Code, response.Body.String())
		}
	}
	if starts != 2 {
		t.Fatalf("editor starter checks = %d, want 2", starts)
	}

	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/session-1/editor/open", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "Starting your VS Code editor") || !strings.Contains(response.Body.String(), "fetch(endpoint") {
		t.Fatalf("editor launch page = %d %q", response.Code, response.Body.String())
	}
	if starts != 2 {
		t.Fatalf("editor starter checks after launch page = %d, want 2", starts)
	}
}

func TestSessionEditorLaunchPageDoesNotWaitForStartup(t *testing.T) {
	srv := New(nil, nil)
	srv.SetSessionEditorStarter(func(context.Context, *Session, string) (string, error) {
		t.Fatal("launch page should not start the editor itself")
		return "", nil
	})
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/session-1/editor/open", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "The first launch in a workspace prepares code-server") {
		t.Fatalf("editor launch page = %d %q", response.Code, response.Body.String())
	}
}

func TestSessionEditorRequiresRunningWorkspace(t *testing.T) {
	srv := New(nil, nil)
	srv.SetSessionEditorStarter(func(context.Context, *Session, string) (string, error) {
		t.Fatal("editor starter called for stopped session")
		return "", nil
	})
	srv.setSession(&Session{ID: "session-1", Status: "stopped", WorkspacePath: "/workspace/repo", Sandbox: &Sandbox{Name: "anvil-session-1"}})

	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/session-1/editor", nil))
	if response.Code != http.StatusConflict {
		t.Fatalf("editor response = %d %s", response.Code, response.Body.String())
	}
}
