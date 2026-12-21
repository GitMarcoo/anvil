package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"anvil/internal/sandbox"
)

func TestSandboxPortsReadSandboxSideOfMapping(t *testing.T) {
	specs := []string{"3000", "127.0.0.1:8080:5173", "3000", "bad", "70000"}
	want := []int{3000, 5173}
	if got := sandboxPorts(specs); !reflect.DeepEqual(got, want) {
		t.Fatalf("ports = %#v, want %#v", got, want)
	}
}

func TestRewritePreviewRootPaths(t *testing.T) {
	body := []byte(`<script src="/src/main.tsx"></script><style>body{background:url('/bg.png');mask:url(/mask.png)}</style><script>fetch("/api/data");load("//cdn.example/app.js")</script>`)
	want := `<script src="/preview/session-1/5173/src/main.tsx"></script><style>body{background:url('/preview/session-1/5173/bg.png');mask:url(/preview/session-1/5173/mask.png)}</style><script>fetch("/preview/session-1/5173/api/data");load("//cdn.example/app.js")</script>`
	if got := string(rewritePreviewRootPaths(body, "/preview/session-1/5173")); got != want {
		t.Fatalf("rewritten = %q, want %q", got, want)
	}
}

func TestCodeServerPreviewSkipsRootPathRewriting(t *testing.T) {
	if shouldRewritePreviewResponse(sandbox.VSCodePort, "/preview/session-1/"+sandbox.VSCodePort, "text/html") {
		t.Fatal("code-server HTML should retain its relative base paths")
	}
	if shouldRewritePreviewResponse(sandbox.VSCodePort, "/preview/session-1/"+sandbox.VSCodePort, "application/javascript") {
		t.Fatal("code-server bundles should pass through without buffering or rewriting")
	}
	if !shouldRewritePreviewResponse("5173", "/preview/session-1/5173", "text/html") {
		t.Fatal("application previews should continue rewriting root paths")
	}
}

func TestPreviewSessionFromReferer(t *testing.T) {
	id, port, ok := previewSessionFromReferer("https://anvil.example.com/preview/session-1/5173/")
	if !ok || id != "session-1" || port != "5173" {
		t.Fatalf("parsed preview referrer = %q, %q, %v", id, port, ok)
	}
	if _, _, ok := previewSessionFromReferer("https://anvil.example.com/ui/"); ok {
		t.Fatal("regular UI referrer was recognized as an app preview")
	}
}

func TestPreviewRejectsUnpublishedPort(t *testing.T) {
	srv := New(nil, nil)
	srv.setSession(&Session{ID: "session-1", Status: "running", Sandbox: &Sandbox{Name: "anvil-session-1", PublishedPorts: []string{"5173"}}})
	req := httptest.NewRequest(http.MethodGet, "/preview/session-1/3000/", nil)
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "not published") {
		t.Fatalf("status = %d body = %q", response.Code, response.Body.String())
	}
}

func TestPreviewPortsReturnsEmptyWhenSandboxIsStopped(t *testing.T) {
	srv := New(nil, nil)
	srv.setSession(&Session{ID: "session-1", Status: "stopped", Sandbox: &Sandbox{Name: "anvil-session-1", PublishedPorts: []string{"5173"}}})
	req := httptest.NewRequest(http.MethodGet, "/sessions/session-1/preview", nil)
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK || response.Body.String() != "{\"ports\":[]}\n" {
		t.Fatalf("status = %d body = %q", response.Code, response.Body.String())
	}
}

func TestLocalPreviewDetectsAndProxiesApp(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<html><script src="/app.js"></script><body>Preview works</body></html>`)
		case "/app.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = fmt.Fprint(w, `const previewWorks = true;`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer app.Close()

	target, err := url.Parse(app.URL)
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	sbxPath := filepath.Join(binDir, "sbx")
	sbxScript := fmt.Sprintf("#!/bin/sh\nprintf '127.0.0.1:%s->5173/tcp\\n'\n", target.Port())
	if err := os.WriteFile(sbxPath, []byte(sbxScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	srv := New(nil, nil)
	srv.setSession(&Session{ID: "session-1", Status: "running", Sandbox: &Sandbox{Name: "anvil-session-1", PublishedPorts: []string{"5173"}}})
	handler := srv.Handler()

	portsResponse := httptest.NewRecorder()
	handler.ServeHTTP(portsResponse, httptest.NewRequest(http.MethodGet, "/sessions/session-1/preview", nil))
	if portsResponse.Code != http.StatusOK || !strings.Contains(portsResponse.Body.String(), `"ports":[5173]`) {
		t.Fatalf("preview port status = %d body = %s", portsResponse.Code, portsResponse.Body.String())
	}

	pageResponse := httptest.NewRecorder()
	handler.ServeHTTP(pageResponse, httptest.NewRequest(http.MethodGet, "/preview/session-1/5173/", nil))
	if pageResponse.Code != http.StatusOK || !strings.Contains(pageResponse.Body.String(), "/preview/session-1/5173/app.js") || !strings.Contains(pageResponse.Body.String(), "Preview works") {
		t.Fatalf("preview page status = %d body = %s", pageResponse.Code, pageResponse.Body.String())
	}

	assetResponse := httptest.NewRecorder()
	handler.ServeHTTP(assetResponse, httptest.NewRequest(http.MethodGet, "/preview/session-1/5173/app.js", nil))
	if assetResponse.Code != http.StatusOK || !strings.Contains(assetResponse.Body.String(), "previewWorks") {
		t.Fatalf("preview asset status = %d body = %s", assetResponse.Code, assetResponse.Body.String())
	}
}

func TestPreviewNeverForwardsTheAnvilSignIn(t *testing.T) {
	seen := make(chan *http.Request, 1)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		_, _ = fmt.Fprint(w, "ok")
	}))
	defer app.Close()
	target, err := url.Parse(app.URL)
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	sbxScript := fmt.Sprintf("#!/bin/sh\nprintf '127.0.0.1:%s->5173/tcp\\n'\n", target.Port())
	if err := os.WriteFile(filepath.Join(binDir, "sbx"), []byte(sbxScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	srv := New(nil, nil)
	srv.setSession(&Session{ID: "session-1", Status: "running", Sandbox: &Sandbox{Name: "anvil-session-1", PublishedPorts: []string{"5173"}}})
	req := httptest.NewRequest(http.MethodGet, "/preview/session-1/5173/", nil)
	req.Header.Set("Cookie", sessionCookieName+"=secret-session; app=kept")
	req.Header.Set("Authorization", "Bearer "+accessTokenPrefix+"secret-token")
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("preview status = %d body = %s", response.Code, response.Body.String())
	}
	got := <-seen
	if cookie := got.Header.Get("Cookie"); strings.Contains(cookie, "secret-session") || !strings.Contains(cookie, "app=kept") {
		t.Fatalf("sandbox got Cookie %q", cookie)
	}
	if auth := got.Header.Get("Authorization"); auth != "" {
		t.Fatalf("sandbox got Authorization %q", auth)
	}
}
