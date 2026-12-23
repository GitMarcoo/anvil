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

	"anvil/internal/config"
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
