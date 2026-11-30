package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"anvil/internal/secretbox"
)

func TestUserRepositoriesGitLab(t *testing.T) {
	gitlab := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/projects" || r.URL.Query().Get("membership") != "true" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		// Page 1 is full, so page 2 must be asked for; page 2 is short and ends it.
		count := 100
		if r.URL.Query().Get("page") == "2" {
			count = 1
		} else if r.URL.Query().Get("page") != "1" {
			t.Errorf("unexpected page %q", r.URL.Query().Get("page"))
		}
		var items []string
		for i := range count {
			name := fmt.Sprintf("group/sub/p%s-%d", r.URL.Query().Get("page"), i)
			items = append(items, fmt.Sprintf(`{"path_with_namespace":%q,"http_url_to_repo":"https://gitlab.test/%s.git","web_url":"https://gitlab.test/%s"}`, name, name, name))
		}
		fmt.Fprint(w, "["+strings.Join(items, ",")+"]")
	}))
	defer gitlab.Close()

	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	connection := func(id, token string) *Connection {
		sealed, err := box.Seal(token, id)
		if err != nil {
			t.Fatal(err)
		}
		return &Connection{ID: id, OwnerID: "u1", Kind: ConnectionGit, Provider: "gitlab", BaseURL: gitlab.URL, SecretSealed: sealed}
	}
	srv := New(nil, nil)
	srv.SetConnectionStore(listOnlyConnectionStore{connections: []*Connection{connection("c1", "good"), connection("c2", "repo-only")}}, box, "")

	repos, warnings, err := srv.userRepositories(context.Background(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 101 {
		t.Fatalf("got %d repositories, want 101 across two pages", len(repos))
	}
	host := strings.TrimPrefix(gitlab.URL, "http://")
	if repos[0].Source != host || repos[0].Provider != "gitlab" {
		t.Fatalf("repository source = %q/%q, want %q/gitlab", repos[0].Source, repos[0].Provider, host)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0].Message, "read_api") {
		t.Fatalf("warnings = %+v, want one explaining the missing read_api scope", warnings)
	}
}
