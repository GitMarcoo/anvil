package forge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestForgejoCreatePullRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/user" {
			_, _ = w.Write([]byte(`{"login":"anvil-bot"}`))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/repos/owner/repo/pulls" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "token secret" {
			t.Fatalf("Authorization = %q", got)
		}
		var body forgejoCreatePullRequestRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Title != "title" || body.Head != "agent/test" || body.Base != "main" || body.Body != "body" || len(body.Assignees) != 1 || body.Assignees[0] != "anvil-bot" {
			t.Fatalf("body = %+v", body)
		}
		_, _ = w.Write([]byte(`{"number":1,"html_url":"https://forgejo.example.com/owner/repo/pulls/1"}`))
	}))
	defer server.Close()

	client, err := NewForgejo(server.URL, "secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	user, err := client.AuthenticatedUser(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	pr, err := client.CreatePullRequest(context.Background(), CreatePullRequestRequest{
		Repository: Repository{Owner: "owner", Name: "repo"},
		Title:      "title",
		Body:       "body",
		HeadBranch: "agent/test",
		BaseBranch: "main",
		Assignees:  []string{user.Username},
	})
	if err != nil {
		t.Fatal(err)
	}
	if pr.URL != "https://forgejo.example.com/owner/repo/pulls/1" {
		t.Fatalf("URL = %q", pr.URL)
	}
	if pr.Index != 1 {
		t.Fatalf("Index = %d", pr.Index)
	}
}

func TestForgejoRequestReviewers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/repos/owner/repo/pulls/1/requested_reviewers" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var body forgejoRequestReviewersRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Reviewers) != 2 || body.Reviewers[0] != "marco" || body.Reviewers[1] != "reviewer2" {
			t.Fatalf("reviewers = %#v", body.Reviewers)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	client, err := NewForgejo(server.URL, "secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := client.RequestReviewers(context.Background(), RequestReviewersRequest{Repository: Repository{Owner: "owner", Name: "repo"}, PRIndex: 1, Reviewers: []string{"marco", "reviewer2"}}); err != nil {
		t.Fatal(err)
	}
}

func TestForgejoPullRequestStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/repos/owner/repo/pulls/7" {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"number":7,"merged":true}`))
	}))
	defer server.Close()

	client, err := NewForgejo(server.URL, "secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	status, err := client.PullRequestStatus(context.Background(), Repository{Owner: "owner", Name: "repo"}, server.URL+"/owner/repo/pulls/7")
	if err != nil {
		t.Fatal(err)
	}
	if !status.Merged {
		t.Fatal("pull request should be marked merged")
	}
}
