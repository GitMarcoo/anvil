package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewErrorRecorder(t *testing.T) {
	page := withPreviewErrorRecorder([]byte(`<!doctype html><html><HEAD lang="en"><title>x</title></head><body></body></html>`))
	if !strings.Contains(string(page), `<HEAD lang="en"><script data-anvil-notes>`) || !strings.Contains(string(page), `src="/ui/preview-notes.js"`) {
		t.Fatalf("page = %s", page)
	}
	if again := withPreviewErrorRecorder(page); string(again) != string(page) {
		t.Fatal("the recorder was added twice")
	}
	for _, fragment := range []string{`<div>partial</div>`, `<header>top</header>`} {
		if got := withPreviewErrorRecorder([]byte(fragment)); string(got) != fragment {
			t.Fatalf("a fragment changed: %s", got)
		}
	}
	// Anvil rewrites "/... paths in preview pages; the recorder has none.
	if strings.Contains(previewErrorRecorder, `"/`) || strings.Contains(previewErrorRecorder, `'/`) {
		t.Fatal("the recorder would be rewritten")
	}
}

// A request with a preview's address as Referer belongs to the app in the
// sandbox, whatever its path. The note button's own requests are for Anvil, so
// web/src/previewNotes.ts sends them without a Referer.
func TestPreviewNoteRequestsReachAnvilWithoutReferer(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "app got %s %s", r.Method, r.URL.Path)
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

	s, _, _ := notesServer(t)
	s.setSession(&Session{ID: "session-1", Status: "running", Sandbox: &Sandbox{Name: "anvil-session-1", PublishedPorts: []string{"5173"}}})
	handler := s.Handler()

	for _, request := range []struct {
		method, path, body string
		status             int // Anvil's own answer
	}{
		{http.MethodGet, "/sessions/session-1", "", http.StatusOK},
		{http.MethodPost, "/notes", `{"source":"preview","sessionId":"session-1","port":5173,"comment":"Too small"}`, http.StatusCreated},
		{http.MethodGet, "/notes", "", http.StatusOK},
		{http.MethodPatch, "/notes/missing", `{"comment":"Too big"}`, http.StatusNotFound},
		{http.MethodPost, "/notes/send", `{"ids":[],"session":"session-1"}`, http.StatusBadRequest},
	} {
		appAnswer := "app got " + request.method + " " + request.path
		for _, referer := range []string{"http://example.com/preview/session-1/5173/", ""} {
			req := httptest.NewRequest(request.method, request.path, strings.NewReader(request.body))
			if referer != "" {
				req.Header.Set("Referer", referer)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			got := response.Body.String()
			if referer != "" && got != appAnswer {
				t.Errorf("%s %s from a preview = %d %q, want the app's answer", request.method, request.path, response.Code, got)
			}
			if referer == "" && (response.Code != request.status || got == appAnswer) {
				t.Errorf("%s %s without a Referer = %d %q, want Anvil's %d", request.method, request.path, response.Code, got, request.status)
			}
		}
	}
}
