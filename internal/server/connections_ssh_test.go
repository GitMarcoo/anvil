package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"anvil/internal/secretbox"
)

type listOnlyConnectionStore struct {
	ConnectionStore
	connections []*Connection
}

func (s listOnlyConnectionStore) ListConnections(context.Context, string) ([]*Connection, error) {
	return s.connections, nil
}

func TestGitConnectionForSSHHostName(t *testing.T) {
	var calls atomic.Int32
	forgejo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "token secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/repos/marco/app":
			fmt.Fprint(w, `{"ssh_url":"ssh://git@git.example.test:30222/marco/app.git"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer forgejo.Close()

	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("secret", "c1")
	if err != nil {
		t.Fatal(err)
	}
	connection := &Connection{ID: "c1", OwnerID: "u1", Kind: ConnectionGit, Provider: "forgejo", BaseURL: forgejo.URL, SecretSealed: sealed}
	srv := New(nil, nil)
	srv.SetConnectionStore(listOnlyConnectionStore{connections: []*Connection{connection}}, box, "")
	ctx := context.Background()

	repoURL := "ssh://git@git.example.test:30222/marco/app.git"
	for range 2 {
		got, err := srv.gitConnectionFor(ctx, "u1", "", repoURL)
		if err != nil || got == nil || got.ID != "c1" {
			t.Fatalf("gitConnectionFor(%s) = %v, %v; want c1", repoURL, got, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("host asked %d times, want 1 (answer cached)", calls.Load())
	}

	// Once learned, the SSH name stands for the whole host, not one repository.
	if got, _ := srv.gitConnectionFor(ctx, "u1", "", "ssh://git@git.example.test:30222/marco/other.git"); got == nil || got.ID != "c1" {
		t.Fatalf("another repository on the learned SSH host = %v, want c1", got)
	}
	if got, _ := srv.gitConnectionFor(ctx, "u1", "", "ssh://git@elsewhere.test/marco/missing.git"); got != nil {
		t.Fatalf("unrelated host matched %s, want none", got.ID)
	}

	prefixes := rewritePrefixes(forgejo.URL, repoURL, true)
	if !slices.Contains(prefixes, "ssh://git@git.example.test:30222/") {
		t.Fatalf("rewritePrefixes = %v, want the SSH host's prefix", prefixes)
	}
	if prefixes := rewritePrefixes(forgejo.URL, repoURL, false); slices.Contains(prefixes, "ssh://git@git.example.test:30222/") {
		t.Fatalf("rewritePrefixes without servesRepo = %v, must not rewrite another host", prefixes)
	}
	if prefixes := rewritePrefixes(forgejo.URL, "git@git.example.test:marco/app.git", true); !slices.Contains(prefixes, "git@git.example.test:") {
		t.Fatalf("rewritePrefixes scp-like = %v, want git@git.example.test:", prefixes)
	}
}
