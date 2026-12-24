package forge

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestRepositoryAt(t *testing.T) {
	for _, tc := range []struct{ base, url, owner, name string }{
		{"https://gitlab.example.com", "https://gitlab.example.com/group/sub/app.git", "group/sub", "app"},
		{"https://gitlab.example.com", "git@gitlab.example.com:group/app.git", "group", "app"},
		{"https://git.example.com/forgejo", "https://git.example.com/forgejo/owner/repo.git", "owner", "repo"},
		{"https://github.com", "ssh://git@github.com/owner/repo", "owner", "repo"},
	} {
		repo, err := RepositoryAt(tc.base, tc.url)
		if err != nil || repo.Owner != tc.owner || repo.Name != tc.name {
			t.Errorf("RepositoryAt(%q, %q) = %+v, %v", tc.base, tc.url, repo, err)
		}
	}
	if _, err := RepositoryAt("https://h", "https://h/onlyone"); err == nil {
		t.Error("a path without owner was accepted")
	}
}

func TestOnHost(t *testing.T) {
	host, _ := NewHost("forgejo", "http://forgejo:3000", "tok", nil)
	for address, want := range map[string]bool{
		"http://forgejo:3000/o/r/pulls/1":     true,  // the API address
		"https://git.example.com/o/r/pulls/1": true,  // the repository's host
		"https://github.com/o/r/pull/1":       false, // someone else's
		"not a url":                           false,
	} {
		if got := OnHost(host, address, "git@git.example.com:o/r.git"); got != want {
			t.Errorf("OnHost(%q) = %v, want %v", address, got, want)
		}
	}
}

func TestPullRequestNumber(t *testing.T) {
	for raw, want := range map[string]int64{
		"https://git.example.com/o/r/pulls/7":                   7,
		"https://github.com/o/r/pull/12":                        12,
		"https://gitlab.example.com/g/sub/r/-/merge_requests/3": 3,
	} {
		if got, err := PullRequestNumber(raw); err != nil || got != want {
			t.Errorf("PullRequestNumber(%q) = %d, %v", raw, got, err)
		}
	}
	if _, err := PullRequestNumber("https://github.com/o/r/issues/1"); err == nil {
		t.Error("an issue address was accepted")
	}
}

func TestParseWebhook(t *testing.T) {
	body := []byte(`{"object_attributes":{"iid":4,"action":"update","oldrev":"aaa","last_commit":{"id":"bbb"}}}`)
	header := http.Header{"X-Gitlab-Token": {"s3cret"}, "X-Gitlab-Event": {"Merge Request Hook"}}
	event, err := ParseWebhook("gitlab", header, body, "s3cret")
	if err != nil || event.Action != "synchronized" || event.Number != 4 || event.HeadSHA != "bbb" {
		t.Fatalf("gitlab push = %+v, %v", event, err)
	}
	edited := []byte(`{"object_attributes":{"iid":4,"action":"update"}}`)
	if event, _ := ParseWebhook("gitlab", header, edited, "s3cret"); event.Action != "update" {
		t.Fatalf("a title edit should not count as a push: %+v", event)
	}
	if _, err := ParseWebhook("gitlab", http.Header{"X-Gitlab-Token": {"wrong"}}, body, "s3cret"); err == nil {
		t.Fatal("wrong GitLab token accepted")
	}

	gh := []byte(`{"action":"synchronize","number":9,"pull_request":{"head":{"sha":"ccc"}}}`)
	ghHeader := http.Header{"X-Github-Event": {"pull_request"}, "X-Hub-Signature-256": {"sha256=" + hmacHex("s3cret", gh)}}
	if event, err := ParseWebhook("github", ghHeader, gh, "s3cret"); err != nil || event.Action != "synchronized" || event.Number != 9 {
		t.Fatalf("github = %+v, %v", event, err)
	}
	if _, err := ParseWebhook("github", ghHeader, []byte(`{}`), "s3cret"); err == nil {
		t.Fatal("tampered GitHub body accepted")
	}
	fj := []byte(`{"action":"opened","number":2}`)
	fjHeader := http.Header{"X-Forgejo-Event": {"pull_request"}, "X-Forgejo-Signature": {hmacHex("s3cret", fj)}}
	if event, err := ParseWebhook("forgejo", fjHeader, fj, "s3cret"); err != nil || event.Action != "opened" || !event.PullRequest {
		t.Fatalf("forgejo = %+v, %v", event, err)
	}
	if event, _ := ParseWebhook("forgejo", http.Header{"X-Forgejo-Event": {"push"}, "X-Forgejo-Signature": {hmacHex("s3cret", fj)}}, fj, "s3cret"); event.PullRequest {
		t.Fatal("a push event was read as a pull request event")
	}
}

func hmacHex(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// fakeAPI answers requests by "METHOD path" (with the raw, still-escaped
// path) and records request bodies.
type fakeAPI struct {
	mu     sync.Mutex
	routes map[string]string
	bodies map[string]string
	auth   []string
}

func (f *fakeAPI) server(t *testing.T) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		key := r.Method + " " + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			key += "?" + r.URL.RawQuery
		}
		body, _ := io.ReadAll(r.Body)
		f.bodies[key] = string(body)
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		response, ok := f.routes[key]
		if !ok {
			http.Error(w, `{"message":"404 Not Found"}`, http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)
	return server
}

func newFake(routes map[string]string) *fakeAPI {
	return &fakeAPI{routes: routes, bodies: map[string]string{}}
}

func TestGitLabHost(t *testing.T) {
	const p = "/api/v4/projects/group%2Fsub%2Fapp"
	fake := newFake(map[string]string{
		"GET " + p + "/merge_requests/5":          `{"iid":5,"title":"Login","web_url":"https://gl/group/sub/app/-/merge_requests/5","state":"opened","source_branch":"feature","target_branch":"main","sha":"abc","source_project_id":1,"target_project_id":1,"detailed_merge_status":"mergeable","head_pipeline":{"status":"failed","web_url":"https://gl/p/1"}}`,
		"GET /api/v4/user":                        `{"id":10,"username":"marco"}`,
		"GET /api/v4/users?username=ana":          `[{"id":11,"username":"ana"}]`,
		"POST " + p + "/merge_requests":           `{"iid":6,"web_url":"https://gl/group/sub/app/-/merge_requests/6"}`,
		"POST " + p + "/merge_requests/5/notes":   `{"id":99,"body":"hi","author":{"username":"marco"}}`,
		"PUT " + p + "/merge_requests/5/notes/99": `{}`,
		"GET " + p + "/merge_requests/5/notes?sort=desc&order_by=created_at&per_page=100&page=1": `[{"id":2,"body":"nil check?","author":{"username":"ana"},"position":{"new_path":"login.go"}},{"id":1,"body":"added 1 commit","system":true}]`,
		"GET " + p + "/repository/files/.anvil%2Freview.yml/raw?ref=main":                        "max_rounds: 2\n",
		"POST " + p + "/hooks":                          `{"id":7}`,
		"GET " + p + "/issues?per_page=50&state=opened": `[{"iid":1,"title":"Bug","state":"opened","web_url":"u"}]`,
		"GET " + p + "/merge_requests?state=opened&order_by=created_at&sort=desc&per_page=50": `[{"iid":8,"state":"opened","draft":true,"source_branch":"wip","sha":"d8","source_project_id":2,"target_project_id":1}]`,
	})
	server := fake.server(t)
	host, err := NewHost("gitlab", server.URL, "tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo, _ := RepositoryAt(server.URL, server.URL+"/group/sub/app.git")
	pull, err := host.PullRequest(ctx, repo, 5)
	if err != nil || pull.State != "open" || pull.HeadBranch != "feature" || pull.HeadSHA != "abc" || !pull.Mergeable || pull.FromFork {
		t.Fatalf("merge request = %+v, %v", pull, err)
	}
	open, err := host.OpenPullRequests(ctx, repo)
	if err != nil || len(open) != 1 || open[0].Number != 8 || !open[0].Draft || open[0].HeadSHA != "d8" || !open[0].FromFork || open[0].State != "open" {
		t.Fatalf("open merge requests = %+v, %v", open, err)
	}
	checks, _ := host.Checks(ctx, repo, pull)
	if checks.State != "failure" || len(checks.Details) != 1 {
		t.Fatalf("checks = %+v", checks)
	}
	pr, err := host.OpenPullRequest(ctx, CreatePullRequestRequest{Repository: repo, Title: "T", Body: "B", HeadBranch: "agent/x", BaseBranch: "main"}, []string{"ana", "marco"})
	if err != nil || pr.Index != 6 {
		t.Fatalf("open = %+v, %v", pr, err)
	}
	var created map[string]any
	_ = json.Unmarshal([]byte(fake.bodies["POST "+p+"/merge_requests"]), &created)
	if created["source_branch"] != "agent/x" || created["assignee_id"] != float64(10) || len(created["reviewer_ids"].([]any)) != 1 {
		t.Fatalf("create body = %v", created)
	}
	comments, err := host.Comments(ctx, repo, 5, true)
	if err != nil || len(comments) != 1 || comments[0].Path != "login.go" || comments[0].Author != "ana" {
		t.Fatalf("comments = %+v, %v", comments, err)
	}
	comment, err := host.AddComment(ctx, repo, 5, true, "hi")
	if err != nil || comment.ID != 99 {
		t.Fatalf("add comment = %+v, %v", comment, err)
	}
	if err := host.EditComment(ctx, repo, 5, true, 99, "edited"); err != nil {
		t.Fatal(err)
	}
	data, err := host.ReadFile(ctx, repo, ".anvil/review.yml", "main")
	if err != nil || string(data) != "max_rounds: 2\n" {
		t.Fatalf("file = %q, %v", data, err)
	}
	if _, err := host.ReadFile(ctx, repo, "missing.yml", "main"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file err = %v, want ErrNotFound", err)
	}
	if id, err := host.CreateWebhook(ctx, repo, "https://anvil/webhooks/git/1", "s3cret"); err != nil || id != 7 {
		t.Fatalf("webhook = %d, %v", id, err)
	}
	if !strings.Contains(fake.bodies["POST "+p+"/hooks"], `"token":"s3cret"`) || !strings.Contains(fake.bodies["POST "+p+"/hooks"], `"merge_requests_events":true`) {
		t.Fatalf("hook body = %s", fake.bodies["POST "+p+"/hooks"])
	}
	issues, err := host.Issues(ctx, repo, "")
	if err != nil || len(issues) != 1 || issues[0].State != "open" {
		t.Fatalf("issues = %+v, %v", issues, err)
	}
	if err := host.Merge(ctx, repo, 5, "rebase"); err == nil {
		t.Fatal("rebase merge on GitLab should be refused")
	}
	if fake.auth[0] != "Bearer tok" {
		t.Fatalf("auth = %q", fake.auth[0])
	}
}

func TestGitHubHost(t *testing.T) {
	const r = "/api/v3/repos/o/r"
	fake := newFake(map[string]string{
		"GET " + r + "/pulls/3":                                                  `{"number":3,"title":"T","html_url":"https://gh/o/r/pull/3","state":"open","mergeable":true,"head":{"ref":"feature","sha":"abc","repo":{"full_name":"someone/r"}},"base":{"ref":"main","repo":{"full_name":"o/r"}}}`,
		"GET " + r + "/commits/abc/status":                                       `{"statuses":[{"context":"lint","state":"success"}]}`,
		"GET " + r + "/commits/abc/check-runs?per_page=100":                      `{"check_runs":[{"name":"test","status":"completed","conclusion":"failure"},{"name":"build","status":"in_progress"}]}`,
		"GET /api/v3/user":                                                       `{"login":"marco"}`,
		"POST " + r + "/pulls":                                                   `{"number":4,"html_url":"https://gh/o/r/pull/4"}`,
		"POST " + r + "/issues/4/assignees":                                      `{}`,
		"POST " + r + "/pulls/4/requested_reviewers":                             `{}`,
		"GET " + r + "/issues?per_page=50&state=open":                            `[{"number":1,"title":"Bug","state":"open"},{"number":3,"title":"PR","state":"open","pull_request":{}}]`,
		"GET " + r + "/contents/.anvil/review.yml?ref=main":                      `{"content":"` + base64.StdEncoding.EncodeToString([]byte("fix: [nit]\n")) + `"}`,
		"POST " + r + "/hooks":                                                   `{"id":5}`,
		"PUT " + r + "/pulls/3/merge":                                            `{}`,
		"GET " + r + "/pulls?state=open&sort=created&direction=desc&per_page=50": `[{"number":3,"state":"open","head":{"ref":"feature","sha":"abc","repo":{"full_name":"o/r"}},"base":{"ref":"main","repo":{"full_name":"o/r"}}}]`,
	})
	server := fake.server(t)
	host, err := NewHost("github", server.URL, "tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := Repository{Owner: "o", Name: "r"}
	pull, err := host.PullRequest(ctx, repo, 3)
	if err != nil || pull.State != "open" || !pull.FromFork || pull.HeadSHA != "abc" {
		t.Fatalf("pull = %+v, %v", pull, err)
	}
	if open, err := host.OpenPullRequests(ctx, repo); err != nil || len(open) != 1 || open[0].Number != 3 || open[0].HeadSHA != "abc" {
		t.Fatalf("open pulls = %+v, %v", open, err)
	}
	checks, err := host.Checks(ctx, repo, pull)
	if err != nil || checks.State != "failure" || len(checks.Details) != 3 {
		t.Fatalf("checks = %+v, %v", checks, err)
	}
	if _, err := host.OpenPullRequest(ctx, CreatePullRequestRequest{Repository: repo, Title: "T", HeadBranch: "agent/x", BaseBranch: "main"}, []string{"marco", "ana"}); err != nil {
		t.Fatal(err)
	}
	if fake.bodies["POST "+r+"/pulls/4/requested_reviewers"] != `{"reviewers":["ana"]}` {
		t.Fatalf("reviewers = %s", fake.bodies["POST "+r+"/pulls/4/requested_reviewers"])
	}
	issues, _ := host.Issues(ctx, repo, "open")
	if len(issues) != 1 || issues[0].Number != 1 {
		t.Fatalf("issues should leave out pull requests: %+v", issues)
	}
	if data, err := host.ReadFile(ctx, repo, ".anvil/review.yml", "main"); err != nil || string(data) != "fix: [nit]\n" {
		t.Fatalf("file = %q, %v", data, err)
	}
	if _, err := host.CreateWebhook(ctx, repo, "https://anvil/webhooks/git/1", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fake.bodies["POST "+r+"/hooks"], `"name":"web"`) || !strings.Contains(fake.bodies["POST "+r+"/hooks"], `"secret":"s3cret"`) {
		t.Fatalf("hook = %s", fake.bodies["POST "+r+"/hooks"])
	}
	if err := host.Merge(ctx, repo, 3, "squash"); err != nil || fake.bodies["PUT "+r+"/pulls/3/merge"] != `{"merge_method":"squash"}` {
		t.Fatalf("merge = %v, %s", err, fake.bodies["PUT "+r+"/pulls/3/merge"])
	}
	if APIBase("github", "https://github.com") != "https://api.github.com" {
		t.Fatal("github.com should use api.github.com")
	}
}

func TestForgejoHost(t *testing.T) {
	const r = "/api/v1/repos/o/r"
	fake := newFake(map[string]string{
		"GET " + r + "/pulls/2":                               `{"number":2,"state":"closed","merged":true,"head":{"ref":"x","sha":"s","repo":{"full_name":"o/r"}},"base":{"ref":"main","repo":{"full_name":"o/r"}}}`,
		"GET " + r + "/issues/2/comments":                     `[{"id":1,"body":"looks good","user":{"login":"ana"}}]`,
		"GET " + r + "/pulls/2/reviews?limit=50&page=2":       `[]`,
		"GET " + r + "/pulls/2/reviews?limit=50&page=1":       `[{"id":2,"body":"ok","state":"APPROVED","user":{"login":"bo"}}]`,
		"POST " + r + "/hooks":                                `{"id":3}`,
		"DELETE " + r + "/hooks/3":                            ``,
		"GET " + r + "/pulls?state=open&sort=newest&limit=50": `[{"number":4,"state":"open","head":{"ref":"y","sha":"s4","repo":{"full_name":"o/r"}},"base":{"ref":"main","repo":{"full_name":"o/r"}}}]`,
	})
	server := fake.server(t)
	host, err := NewHost("forgejo", server.URL, "tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo := Repository{Owner: "o", Name: "r"}
	pull, err := host.PullRequest(ctx, repo, 2)
	if err != nil || pull.State != "merged" || pull.FromFork {
		t.Fatalf("pull = %+v, %v", pull, err)
	}
	if open, err := host.OpenPullRequests(ctx, repo); err != nil || len(open) != 1 || open[0].Number != 4 || open[0].BaseBranch != "main" {
		t.Fatalf("open pulls = %+v, %v", open, err)
	}
	comments, err := host.Comments(ctx, repo, 2, true)
	if err != nil || len(comments) != 2 || comments[0].State != "APPROVED" {
		t.Fatalf("comments = %+v, %v", comments, err)
	}
	if id, err := host.CreateWebhook(ctx, repo, "https://anvil/webhooks/git/1", "s3cret"); err != nil || id != 3 {
		t.Fatalf("webhook = %d, %v", id, err)
	}
	if err := host.DeleteWebhook(ctx, repo, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := host.PullRequest(ctx, repo, 404); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, err := NewHost("bitbucket", server.URL, "tok", nil); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

// Every page is read, oldest first in the result; what can't be read is told.
func TestCommentsReadsAllPages(t *testing.T) {
	const total = 230
	for provider, list := range map[string]string{"gitlab": "/notes", "github": "/issues/5/comments", "forgejo": "/pulls/5/reviews"} {
		for name, test := range map[string]struct {
			total, failPage, want int
		}{"all": {total, 0, total}, "a page fails": {total, 2, 0}, "too many": {5000, 0, 0}} {
			t.Run(provider+" "+name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					query := r.URL.Query()
					if !strings.HasSuffix(r.URL.Path, list) {
						_, _ = io.WriteString(w, "[]")
						return
					}
					page, _ := strconv.Atoi(query.Get("page"))
					size, _ := strconv.Atoi(query.Get("per_page"))
					if provider == "forgejo" {
						size = 30 // the server's own maximum, below the limit asked for
					}
					if page == test.failPage {
						http.Error(w, "slow down", http.StatusTooManyRequests)
						return
					}
					items := []map[string]any{}
					for i := (page-1)*size + 1; i <= min(page*size, test.total); i++ {
						id := i
						if query.Get("sort") == "desc" {
							id = test.total + 1 - i
						}
						items = append(items, map[string]any{"id": id, "body": "b"})
					}
					_ = json.NewEncoder(w).Encode(items)
				}))
				defer server.Close()
				host, err := NewHost(provider, server.URL, "tok", nil)
				if err != nil {
					t.Fatal(err)
				}
				comments, err := host.Comments(t.Context(), Repository{Owner: "o", Name: "r"}, 5, true)
				if (err != nil) != (name != "all") || len(comments) == 0 || (test.want > 0 && len(comments) != test.want) {
					t.Fatalf("%d comments, %v", len(comments), err)
				}
				if !slices.IsSortedFunc(comments, func(a, b Comment) int { return int(a.ID - b.ID) }) {
					t.Fatal("not oldest first")
				}
				if provider == "gitlab" && comments[len(comments)-1].ID != int64(test.total) {
					t.Fatalf("the newest is missing: %d", comments[len(comments)-1].ID)
				}
			})
		}
	}
}

func TestPullRequestRef(t *testing.T) {
	for provider, want := range map[string]string{"forgejo": "refs/pull/7/head", "gitea": "refs/pull/7/head", "github": "refs/pull/7/head", "gitlab": "refs/merge-requests/7/head"} {
		if got := PullRequestRef(provider, 7); got != want {
			t.Errorf("%s = %q, want %q", provider, got, want)
		}
	}
}
