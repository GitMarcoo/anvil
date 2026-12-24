package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"anvil/internal/config"
	"anvil/internal/forge"
	"anvil/internal/secretbox"
)

func TestScheduleFollowsUpOnOpenPullRequest(t *testing.T) {
	state := "open"
	forgejo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/me/app/pulls/7":
			fmt.Fprintf(w, `{"title":"Update dependencies","state":%q,"merged":false,"html_url":"https://git.example.com/me/app/pulls/7","head":{"sha":"abc"}}`, state)
		case "/api/v1/repos/me/app/commits/abc/status":
			fmt.Fprint(w, `{"state":"failure","statuses":[{"context":"ci/test","status":"failure","description":"2 tests failed"}]}`)
		case "/api/v1/repos/me/app/pulls/7/reviews":
			if r.URL.Query().Get("page") != "1" {
				fmt.Fprint(w, `[]`)
				return
			}
			fmt.Fprint(w, `[{"body":"Please pin vite to 5.4","state":"REQUEST_CHANGES","user":{"login":"reviewer"}}]`)
		case "/api/v1/repos/me/app/issues/7/comments":
			fmt.Fprint(w, `[]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer forgejo.Close()
	t.Setenv("ANVIL_FORGEJO_URL", forgejo.URL)
	t.Setenv("ANVIL_FORGEJO_TOKEN", "token")

	runs := make(chan config.RunConfig, 4)
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
		runs <- cfg
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.tasks["prev"] = &Task{ID: "prev", Status: "completed", TaskDetails: TaskDetails{Branch: "agent/prev", PullRequestURL: "https://git.example.com/me/app/pulls/7"}}
	srv.schedules["s1"] = &Schedule{ID: "s1", Enabled: true, Cron: "@daily", LastTaskID: "prev", Task: CreateTaskRequest{RepositoryURL: "https://git.example.com/me/app.git", Task: "Update dependencies", CreatePR: true, Timeout: "5m"}}

	task, err := srv.runSchedule("s1", time.Now(), true)
	if err != nil || task == nil {
		t.Fatalf("follow-up run: %v %v", task, err)
	}
	cfg := <-runs
	if cfg.ContinueBranch != "agent/prev" || cfg.ExistingPullRequestURL != "https://git.example.com/me/app/pulls/7" {
		t.Fatalf("follow-up config: branch %q pr %q", cfg.ContinueBranch, cfg.ExistingPullRequestURL)
	}
	for _, want := range []string{"Please pin vite to 5.4", "ci/test: failure 2 tests failed", "Update dependencies"} {
		if !strings.Contains(cfg.Task, want) {
			t.Fatalf("follow-up instruction is missing %q:\n%s", want, cfg.Task)
		}
	}
	if srv.taskSnapshot(task.ID).FollowUpOf != "prev" {
		t.Fatal("follow-up task should record which run it continues")
	}

	// Skip mode waits while the pull request is open.
	srv.tasks[task.ID].Status = "completed"
	srv.schedules["s1"].LastTaskID = "prev"
	srv.schedules["s1"].FollowUp = FollowUpSkip
	if task, err := srv.runSchedule("s1", time.Now(), true); err != nil || task != nil {
		t.Fatalf("skip mode started a run: %v %v", task, err)
	}
	if !strings.Contains(srv.schedules["s1"].LastSkipped, "still open") {
		t.Fatalf("skip not recorded: %q", srv.schedules["s1"].LastSkipped)
	}

	// Once the pull request is closed, the next run starts fresh.
	state = "closed"
	srv.schedules["s1"].FollowUp = FollowUpContinue
	if _, err := srv.runSchedule("s1", time.Now(), true); err != nil {
		t.Fatal(err)
	}
	if cfg := <-runs; cfg.ContinueBranch != "" || cfg.Task != "Update dependencies" {
		t.Fatalf("closed pull request should start fresh: %+v", cfg)
	}
}

// commentsHost is a Forgejo whose pull request and issue 7 have these comments,
// or none that can be read.
func commentsHost(t *testing.T, comments *string) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/issues/7/comments") && *comments == "":
			http.Error(w, "slow down", http.StatusTooManyRequests)
		case strings.HasSuffix(r.URL.Path, "/issues/7/comments"):
			fmt.Fprint(w, *comments)
		case strings.HasSuffix(r.URL.Path, "/reviews"):
			fmt.Fprint(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{}`)
		default:
			fmt.Fprint(w, `{"number":7,"title":"Login","state":"open","head":{"sha":"abc"}}`)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestFollowUpTellsWhenCommentsAreMissing(t *testing.T) {
	comments := ""
	server := commentsHost(t, &comments)
	host, err := forge.NewHost("forgejo", server.URL, "tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	prompt := func() string {
		state, err := pullRequestFeedback(t.Context(), host, forge.Repository{Owner: "me", Name: "app"}, server.URL+"/me/app.git", server.URL+"/me/app/pulls/7")
		if err != nil {
			t.Fatal(err)
		}
		if len(state.Feedback) > feedbackLimit+100 {
			t.Fatalf("feedback is %d long", len(state.Feedback))
		}
		return followUpPrompt("Work", state, "b")
	}
	if got := prompt(); !strings.Contains(got, "comments could not be read") || !strings.Contains(got, "429") || strings.Contains(got, "No review comments") {
		t.Fatalf("a failed read is hidden:\n%s", got)
	}
	comments = `[]`
	if got := prompt(); !strings.Contains(got, "No review comments") {
		t.Fatalf("no comments:\n%s", got)
	}
	// Too long: the newest stay.
	comments = fmt.Sprintf(`[{"body":"newest","created_at":"2026-12-02T10:00:00Z"},{"body":"oldest %s","created_at":"2026-12-01T10:00:00Z"}]`, strings.Repeat("é", feedbackLimit))
	if got := prompt(); !strings.Contains(got, "newest") || strings.Contains(got, "oldest") || !strings.Contains(got, "older feedback") {
		t.Fatal("the newest comment was cut off")
	}
}

func TestGetIssueTellsWhenCommentsAreMissing(t *testing.T) {
	comments := ""
	server := commentsHost(t, &comments)
	box, _ := secretbox.New(make([]byte, 32))
	sealed, _ := box.Seal("secret", "c1")
	srv := New(nil, slog.New(slog.DiscardHandler))
	srv.SetConnectionStore(listOnlyConnectionStore{connections: []*Connection{{ID: "c1", OwnerID: "u1", Kind: ConnectionGit, Provider: "forgejo", BaseURL: server.URL, SecretSealed: sealed}}}, box, "")
	srv.sessions["w1"] = &Session{ID: "w1", OwnerID: "u1", RepositoryURL: server.URL + "/me/app.git"}
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := srv.newBrokerMCPServer("w1", "u1").Connect(t.Context(), serverSide, nil); err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	getIssue := func() string {
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_issue", Arguments: map[string]any{"number": 7}})
		if err != nil || result.IsError {
			t.Fatalf("get_issue: %v %+v", err, result)
		}
		return result.Content[0].(*mcp.TextContent).Text
	}
	if got := getIssue(); !strings.Contains(got, `"warning": "The comments could not be read`) || !strings.Contains(got, "Login") {
		t.Fatalf("issue = %s", got)
	}
	comments = `[{"body":"hello"}]`
	if got := getIssue(); strings.Contains(got, "warning") || !strings.Contains(got, "hello") {
		t.Fatalf("issue = %s", got)
	}
}

// A schedule on a pull request goes on with it at every run.
func TestScheduleOnAPullRequestRunsAgain(t *testing.T) {
	forgejo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/repos/me/app":
			fmt.Fprint(w, `{"default_branch":"main"}`)
		case "/api/v1/repos/me/app/pulls/7":
			fmt.Fprint(w, `{"number":7,"title":"Login","state":"open","html_url":"https://git.example.com/me/app/pulls/7","head":{"ref":"feature/login","sha":"abc","repo":{"full_name":"me/app"}},"base":{"ref":"main","repo":{"full_name":"me/app"}}}`)
		case "/api/v1/repos/me/app/commits/abc/status":
			fmt.Fprint(w, `{}`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}))
	defer forgejo.Close()
	t.Setenv("ANVIL_FORGEJO_URL", forgejo.URL)
	t.Setenv("ANVIL_FORGEJO_TOKEN", "token")
	runs := make(chan config.RunConfig, 1)
	srv := New(func(_ context.Context, cfg config.RunConfig, _ *slog.Logger) error { runs <- cfg; return nil }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.tasks["prev"] = &Task{ID: "prev", Status: "completed", TaskDetails: TaskDetails{Branch: "feature/login", PullRequestURL: "https://git.example.com/me/app/pulls/7"}}
	srv.schedules["s1"] = &Schedule{ID: "s1", Enabled: true, Cron: "@daily", LastTaskID: "prev", Task: CreateTaskRequest{RepositoryURL: "https://git.example.com/me/app.git", Task: "Keep it current", PullRequest: 7, CreatePR: true, Timeout: "5m"}}
	if _, err := srv.runSchedule("s1", time.Now(), true); err != nil {
		t.Fatal(err)
	}
	if cfg := <-runs; cfg.ContinueBranch != "feature/login" || cfg.AllowPushBranch != "feature/login" {
		t.Fatalf("run = %+v", cfg)
	}
}
