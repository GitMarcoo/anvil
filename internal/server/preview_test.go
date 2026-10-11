package server

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestParseSandboxHostPorts(t *testing.T) {
	output := `127.0.0.1:32768->4096/tcp
HOST IP     HOST PORT   SANDBOX PORT   PROTOCOL
127.0.0.1   32769       5173           tcp
`
	want := map[string]string{"4096": "32768", "5173": "32769"}
	if got := parseSandboxHostPorts(output); !reflect.DeepEqual(got, want) {
		t.Fatalf("ports = %#v, want %#v", got, want)
	}
}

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
	srv := New(nil, nil, "")
	srv.setSession(&Session{ID: "session-1", Status: "running", Sandbox: &Sandbox{Name: "anvil-session-1", PublishedPorts: []string{"5173"}}})
	req := httptest.NewRequest(http.MethodGet, "/preview/session-1/3000/", nil)
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "not published") {
		t.Fatalf("status = %d body = %q", response.Code, response.Body.String())
	}
}

func TestPreviewPortsReturnsEmptyWhenSandboxIsStopped(t *testing.T) {
	srv := New(nil, nil, "")
	srv.setSession(&Session{ID: "session-1", Status: "stopped", Sandbox: &Sandbox{Name: "anvil-session-1", PublishedPorts: []string{"5173"}}})
	req := httptest.NewRequest(http.MethodGet, "/sessions/session-1/preview", nil)
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK || response.Body.String() != "{\"ports\":[]}\n" {
		t.Fatalf("status = %d body = %q", response.Code, response.Body.String())
	}
}
