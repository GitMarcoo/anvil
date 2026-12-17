package server

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
)

func TestPullRequestStatesAreReadOnceAndCached(t *testing.T) {
	var reads atomic.Int32
	forgejo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		switch r.URL.Path {
		case "/api/v1/repos/me/app/pulls/7":
			fmt.Fprint(w, `{"state":"closed","merged":true}`)
		case "/api/v1/repos/me/app/pulls/8":
			fmt.Fprint(w, `{"state":"open","merged":false}`)
		case "/api/v1/repos/me/app/pulls/9":
			fmt.Fprint(w, `{"state":"closed","merged":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer forgejo.Close()
	t.Setenv("ANVIL_FORGEJO_URL", forgejo.URL)
	t.Setenv("ANVIL_FORGEJO_TOKEN", "token")

	pull := func(n int) string { return fmt.Sprintf("https://git.example.com/me/app/pulls/%d", n) }
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.setSession(&Session{ID: "w1", Status: "running", RepositoryURL: "https://git.example.com/me/app.git", PullRequestURL: pull(7), Threads: []Thread{
		{ID: "a", PullRequestURL: pull(8)}, {ID: "b", PullRequestURL: pull(9)}, {ID: "c", PullRequestURL: pull(404)},
		{ID: "d", PullRequestURL: "https://github.com/me/app/pull/3"}, {ID: "e"},
	}})
	srv.setSession(&Session{ID: "gone", Status: "deleted", RepositoryURL: "https://git.example.com/me/app.git", PullRequestURL: pull(10)})
	handler := srv.Handler()
	want := map[string]string{pull(7): "merged", pull(8): "open", pull(9): "closed"}
	for range 2 {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/me/pull-requests", nil))
		var body struct {
			PullRequests map[string]string `json:"pullRequests"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !reflect.DeepEqual(body.PullRequests, want) {
			t.Fatalf("states = %v (%d %s)", body.PullRequests, rec.Code, rec.Body.String())
		}
	}
	// Failed reads are cached too, so a missing pull request isn't asked for on every poll.
	if got := reads.Load(); got != 4 {
		t.Fatalf("git host was asked %d times, want 4", got)
	}
}
