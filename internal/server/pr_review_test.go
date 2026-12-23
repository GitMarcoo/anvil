package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"anvil/internal/config"
	"anvil/internal/forge"
)

func TestParseReviewConfig(t *testing.T) {
	cfg, err := parseReviewConfig([]byte("max_rounds: 50\nreviewer:\n  agent: claude\n  model: opus\nimplementer:\n  agent: unknown\nfix: [Blocking, nit, bogus]\nfocus: security\nvalidation: [go test ./...]\ntimeout: soon\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxRounds != reviewMaxRoundsLimit || cfg.Reviewer.Model != "opus" || cfg.Implementer.Agent != "claude" || cfg.Timeout != "30m" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if strings.Join(cfg.Fix, ",") != "blocking,nit" || !cfg.enabled() || !cfg.OnPush {
		t.Fatalf("fix = %v, enabled %v, on push %v", cfg.Fix, cfg.enabled(), cfg.OnPush)
	}
	off, _ := parseReviewConfig([]byte("enabled: false\n"))
	if off.enabled() || off.MaxRounds != 3 || strings.Join(off.Fix, ",") != "blocking,major" {
		t.Fatalf("off = %+v", off)
	}
	if _, err := parseReviewConfig([]byte("max_rounds: [\n")); err == nil {
		t.Fatal("invalid YAML accepted")
	}
}

func sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// testPull is a Forgejo pull request as the API returns it.
type testPull struct {
	Number  int64  `json:"number"`
	URL     string `json:"html_url"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Merged  bool   `json:"merged"`
	Draft   bool   `json:"draft"`
	HeadRef struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	BaseRef struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// fakeForgejo serves the pull request, the review settings and comments.
type fakeForgejo struct {
	mu       sync.Mutex
	comments map[int64]string
	edits    int
	// lines are the line comments posted, as path:line body.
	lines []string
	// resolved are the line comments' new texts, by index in lines.
	resolved map[int]string
	config   string
	// configStatus and editStatus make reading the settings, or editing the
	// summary comment, fail.
	configStatus, editStatus int
	pull                     testPull
	// escapes counts the escape keys typed to the author's agent.
	escapes int
}

func (f *fakeForgejo) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/repos/o/r"):
			_ = json.NewEncoder(w).Encode(map[string]string{"default_branch": "main"})
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls/7"):
			_ = json.NewEncoder(w).Encode(f.pull)
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls"):
			_ = json.NewEncoder(w).Encode([]testPull{f.pull})
		case r.Method == http.MethodGet && strings.Contains(path, "/contents/.anvil/review.yml"):
			if r.URL.Query().Get("ref") != "main" {
				t.Errorf("settings read from %q, want the base branch", r.URL.Query().Get("ref"))
			}
			if f.configStatus != 0 {
				http.Error(w, `{"message":"no"}`, f.configStatus)
				return
			}
			if f.config == "" {
				http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(f.config)), "encoding": "base64"})
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/issues/7/comments"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := int64(len(f.comments) + 1)
			f.comments[id] = body["body"]
			_ = json.NewEncoder(w).Encode(map[string]int64{"id": id})
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/pulls/7/reviews"):
			var body struct {
				Event    string
				CommitID string `json:"commit_id"`
				Comments []struct {
					Path string
					Line int `json:"new_position"`
					Body string
				}
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Event != "COMMENT" {
				t.Errorf("review event = %q", body.Event)
			}
			for _, comment := range body.Comments {
				f.lines = append(f.lines, fmt.Sprintf("%s %s:%d %s", body.CommitID, comment.Path, comment.Line, comment.Body))
			}
			_ = json.NewEncoder(w).Encode(map[string]int64{"id": 1})
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls/7/reviews/1/comments"):
			comments := []map[string]any{}
			for i, line := range f.lines {
				at, body, _ := strings.Cut(line[strings.Index(line, " ")+1:], " ")
				comments = append(comments, map[string]any{"id": 100 + i, "path": strings.Split(at, ":")[0], "body": body})
			}
			_ = json.NewEncoder(w).Encode(comments)
		case r.Method == http.MethodPatch && strings.Contains(path, "/issues/comments/10"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if f.resolved == nil {
				f.resolved = map[int]string{}
			}
			f.resolved[int(path[len(path)-1]-'0')] = body["body"]
			_ = json.NewEncoder(w).Encode(map[string]int64{"id": 1})
		case r.Method == http.MethodPatch && strings.Contains(path, "/issues/comments/"):
			if f.editStatus != 0 {
				http.Error(w, `{"message":"no"}`, f.editStatus)
				return
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.comments[1] = body["body"]
			f.edits++
			_ = json.NewEncoder(w).Encode(map[string]int64{"id": 1})
		default:
			t.Errorf("unexpected %s %s", r.Method, path)
			http.NotFound(w, r)
		}
	})
}

// finalComment waits for the loop's last edit of its comment.
func (f *fakeForgejo) finalComment(t *testing.T) (string, int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if body, count := f.comment(); body != "" && !strings.Contains(body, "Review in progress") {
			return body, count
		}
	}
	return f.comment()
}

func (f *fakeForgejo) comment() (string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.comments[1], len(f.comments)
}

// reviewTestServer runs tasks with a fake executor: the reviewer's answers
// come from reviews, one per round; fixes push commit fix-<n>.
func reviewTestServer(t *testing.T, fake *fakeForgejo, reviews []string, fixPushes bool) (*Server, *[]config.RunConfig) {
	t.Helper()
	forgejo := httptest.NewServer(fake.handler(t))
	t.Cleanup(forgejo.Close)
	t.Setenv("ANVIL_FORGEJO_URL", forgejo.URL)
	t.Setenv("ANVIL_FORGEJO_TOKEN", "token")
	t.Setenv("ANVIL_PUBLIC_URL", "https://anvil.example.test")
	var mu sync.Mutex
	runs := []config.RunConfig{}
	reviewed, fixed := 0, 0
	executor := func(ctx context.Context, cfg config.RunConfig, _ *slog.Logger) error {
		mu.Lock()
		runs = append(runs, cfg)
		mu.Unlock()
		if !cfg.CreatePR {
			review := reviews[min(reviewed, len(reviews)-1)]
			reviewed++
			ReportTaskResult(ctx, TaskResult{Status: "uncommitted", Review: review})
			return nil
		}
		fixed++
		if !fixPushes {
			ReportTaskResult(ctx, TaskResult{Status: "no_changes", Review: `{"summary":"could not","skipped":[{"id":"x","reason":"needs a decision"}]}`})
			return nil
		}
		ReportTaskResult(ctx, TaskResult{Status: "published", Commit: "fix-" + string(rune('0'+fixed)), Branch: cfg.ContinueBranch, PullRequestURL: cfg.ExistingPullRequestURL, Review: `{"summary":"Fixed the nil check.","fixed":["nil-deref"]}`})
		return nil
	}
	s := New(executor, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.reviewPoll = 10 * time.Millisecond
	fake.pull.Number, fake.pull.URL, fake.pull.Title, fake.pull.State = 7, "https://git.example.test/o/r/pulls/7", "Add login", "open"
	fake.pull.HeadRef.Ref, fake.pull.HeadRef.SHA, fake.pull.BaseRef.Ref = "feature/login", "head1", "main"
	fake.pull.HeadRef.Repo.FullName, fake.pull.BaseRef.Repo.FullName = "o/r", "o/r"
	m := s.reviews()
	m.repos["repo1"] = &ReviewRepo{ID: "repo1", Repo: "https://git.example.test/o/r.git", Secret: "s3cret", CreatedAt: time.Now()}
	return s, &runs
}

func waitForLoop(t *testing.T, s *Server, done func(*ReviewLoop) bool) *ReviewLoop {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		m := s.reviews()
		m.mu.Lock()
		for _, loop := range m.loops {
			if done(loop) {
				copy := cloneReviewLoop(loop)
				m.mu.Unlock()
				return copy
			}
		}
		m.mu.Unlock()
	}
	t.Fatal("the review loop did not finish")
	return nil
}

func webhook(t *testing.T, s *Server, action, sha string) *httptest.ResponseRecorder {
	t.Helper()
	body := []byte(`{"action":"` + action + `","number":7,"pull_request":{"head":{"sha":"` + sha + `"}}}`)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/forgejo/repo1", bytes.NewReader(body))
	req.Header.Set("X-Forgejo-Event", "pull_request")
	req.Header.Set("X-Forgejo-Signature", sign("s3cret", body))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return w
}

func TestReviewLoopFixesThenApproves(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}, config: "max_rounds: 3\nvalidation: [go test ./...]\n"}
	s, runs := reviewTestServer(t, fake, []string{
		`{"verdict":"changes","summary":"Mostly fine.","findings":[{"id":"nil-deref","file":"login.go","line":12,"severity":"major","issue":"user can be nil"},{"id":"name","severity":"nit","issue":"rename x"}],"questions":["Should failed logins be rate limited?"]}`,
		`{"verdict":"approve","summary":"The fix is right.","findings":[]}`,
	}, true)
	if w := webhook(t, s, "opened", "head1"); w.Code != http.StatusAccepted {
		t.Fatalf("webhook = %d %s", w.Code, w.Body.String())
	}
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	if loop.Status != "approved" || len(loop.Rounds) != 2 || loop.Rounds[0].FixCommit != "fix-1" || strings.Join(loop.Pushed, ",") != "fix-1" {
		t.Fatalf("loop = %+v", loop)
	}
	if len(*runs) != 3 {
		t.Fatalf("ran %d tasks, want review, fix, review", len(*runs))
	}
	review, fix := (*runs)[0], (*runs)[1]
	if review.CreatePR || review.AllowPushBranch != "" || !review.ReviewOutput || review.ContinueBranch != "feature/login" {
		t.Fatalf("review run = %+v", review)
	}
	if !fix.CreatePR || fix.AllowPushBranch != "feature/login" || fix.ContinueBranch != "feature/login" || fix.ExistingPullRequestURL != fake.pull.URL || strings.Join(fix.ValidationCommands, ",") != "go test ./..." {
		t.Fatalf("fix run = %+v", fix)
	}
	for i, step := range []string{"review", "fix", "review"} {
		task := s.taskSnapshot((*runs)[i].TaskID)
		if task == nil || task.ExternalID != loop.ID || task.ReviewStep != step || task.ReviewPullRequest != loop.PullRequest {
			t.Fatalf("run %d should be the loop's %s of #%d: %+v", i, step, loop.PullRequest, task)
		}
	}
	if !strings.Contains(fix.Task, "[nil-deref]") || strings.Contains(fix.Task, "[name]") {
		t.Fatalf("the fix should only get the findings to fix: %s", fix.Task)
	}
	if !strings.Contains((*runs)[2].Task, "Fixed: nil-deref") {
		t.Fatalf("the second review should know what was fixed: %s", (*runs)[2].Task)
	}
	body, count := fake.finalComment(t)
	if count != 1 {
		t.Fatalf("%d comments, want one that is edited", count)
	}
	for _, want := range []string{reviewCommentMarker, "Anvil review: Approved", "### Round 1", "user can be nil", "pushed fix-1", "### Round 2", "No findings", "### Needs a person", "rate limited", "review=", "run=", "agent session", "Open in Anvil"} {
		if !strings.Contains(body, want) {
			t.Errorf("comment is missing %q:\n%s", want, body)
		}
	}
	// The loop's own push does not start another review.
	if w := webhook(t, s, "synchronized", "fix-1"); !strings.Contains(w.Body.String(), "review loop") {
		t.Fatalf("own push = %s", w.Body.String())
	}
}

func TestReviewLoopStopsWhenNothingIsFixed(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, []string{`{"verdict":"changes","findings":[{"id":"x","severity":"blocking","issue":"breaks the build"}]}`}, false)
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	if loop.Status != "stopped" || len(*runs) != 2 {
		t.Fatalf("loop = %+v after %d runs", loop, len(*runs))
	}
	body, _ := fake.finalComment(t)
	for _, want := range []string{"Stopped with findings left", "### Still open", "breaks the build", "Not fixed: `x`: needs a decision"} {
		if !strings.Contains(body, want) {
			t.Errorf("comment is missing %q:\n%s", want, body)
		}
	}
}

func TestReviewLoopStopsAtMaxRounds(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}, config: "max_rounds: 2\n"}
	s, runs := reviewTestServer(t, fake, []string{`{"findings":[{"id":"x","severity":"major","issue":"still wrong"}]}`}, true)
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	// review, fix, review: the last round only reviews.
	if loop.Status != "open-findings" || len(loop.Rounds) != 2 || len(*runs) != 3 {
		t.Fatalf("loop = %+v after %d runs", loop, len(*runs))
	}
}

func TestReviewWebhookChecks(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}, config: "on_push: false\n"}
	s, runs := reviewTestServer(t, fake, []string{`{"findings":[]}`}, true)
	body := []byte(`{"action":"opened","number":7}`)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/forgejo/repo1", bytes.NewReader(body))
	req.Header.Set("X-Forgejo-Event", "pull_request")
	req.Header.Set("X-Forgejo-Signature", sign("wrong", body))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature = %d", w.Code)
	}
	if w := webhook(t, s, "closed", "head1"); !strings.Contains(w.Body.String(), "ignored") {
		t.Fatalf("closed = %s", w.Body.String())
	}
	// With on_push off, a push by a person is not reviewed.
	webhook(t, s, "synchronized", "head2")
	time.Sleep(100 * time.Millisecond)
	if len(*runs) != 0 {
		t.Fatalf("a push started %d runs with on_push off", len(*runs))
	}
	// A fork is reviewed once and not fixed.
	fake.mu.Lock()
	fake.pull.HeadRef.Repo.FullName = "someone/r"
	fake.mu.Unlock()
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	if loop.MaxRounds != 1 || !strings.Contains(loop.Note, "fork") || loop.Status != "approved" {
		t.Fatalf("fork loop = %+v", loop)
	}
}

func TestReviewOfAForkKeepsItsFindings(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, []string{`{"findings":[{"id":"x","severity":"blocking","issue":"breaks the build"}]}`}, true)
	// The fork's branch has the name of one in the repository.
	fake.pull.HeadRef.Repo.FullName, fake.pull.HeadRef.Ref = "someone/r", "main"
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	if loop.Status != "open-findings" || !strings.Contains(loop.Outcome, "fork") || len(*runs) != 1 {
		t.Fatalf("loop = %+v after %d runs", loop, len(*runs))
	}
	run := (*runs)[0]
	if run.ContinueRef != "refs/pull/7/head" || run.ContinueCommit != "head1" || run.ContinueBranch != "anvil-fork-pr-7" || run.CreatePR || run.AllowPushBranch != "" {
		t.Fatalf("run = %+v", run)
	}
	if !strings.Contains(run.Task, "`anvil-fork-pr-7`") {
		t.Fatalf("the reviewer should know its branch: %s", run.Task)
	}
}

func TestReviewNeverFixesOnAProtectedBranch(t *testing.T) {
	// main is the default branch, master one the connection protects.
	for _, branch := range []string{"main", "master"} {
		fake := &fakeForgejo{comments: map[int64]string{}}
		s, runs := reviewTestServer(t, fake, []string{`{"findings":[{"id":"x","severity":"major","issue":"wrong"}]}`}, true)
		fake.pull.HeadRef.Ref = branch
		webhook(t, s, "opened", "head1")
		loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
		if loop.Status != "open-findings" || !strings.Contains(loop.Outcome, "pushing to "+branch+" is blocked") || len(*runs) != 1 {
			t.Fatalf("%s: loop = %+v after %d runs", branch, loop, len(*runs))
		}
	}
}

func TestReviewReusesTheLatestComment(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{`{"findings":[]}`}, true)
	m := s.reviews()
	at := time.Now().Add(-time.Hour)
	for i := int64(1); i <= 8; i++ {
		id := fmt.Sprintf("old-%d", i)
		m.loops[id] = &ReviewLoop{ID: id, RepoID: "repo1", PullRequest: 7, Status: "approved", CommentID: i, CreatedAt: at.Add(time.Duration(i) * time.Minute)}
	}
	loop, _, err := s.startReviewLoop(context.Background(), m.repos["repo1"], 7, "", nil)
	if err != nil || loop.CommentID != 8 {
		t.Fatalf("loop = %+v, %v; want the newest comment, 8", loop, err)
	}
	waitForLoop(t, s, func(l *ReviewLoop) bool { return l.ID == loop.ID && l.Status == "approved" })
}

// Settings that can't be read may turn reviews off: nothing starts by itself.
func TestReviewWaitsForUnreadableSettings(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}, configStatus: http.StatusBadGateway}
	s, _ := reviewTestServer(t, fake, []string{`{"verdict":"approve","summary":"ok","findings":[]}`}, true)
	repo := s.reviews().repos["repo1"]
	if _, status, err := s.startReviewLoop(t.Context(), repo, 7, "opened", nil); err == nil || status != http.StatusBadGateway {
		t.Fatalf("automatic start: %d %v", status, err)
	}
	// By hand it still works, and says so.
	loop, _, err := s.startReviewLoop(t.Context(), repo, 7, "", nil)
	if err != nil || !strings.Contains(loop.Note, "using the defaults") {
		t.Fatalf("by hand: %+v %v", loop, err)
	}
	waitIdle(t, s)
}

// Two registrations of one repository share the running review and its pushes.
func TestReviewsAcrossRegistrations(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{`{"verdict":"approve","summary":"ok","findings":[]}`}, true)
	m := s.reviews()
	other := &ReviewRepo{ID: "repo2", OwnerID: "u2", Repo: "ssh://git@git.example.test:2222/O/r", Polled: true}
	m.repos["repo2"] = other
	first := "https://git.example.test/o/r.git"
	m.running[pullKey(first, 7)] = "x"
	if s.pollAction(other, forge.PullRequestInfo{Number: 7, HeadSHA: "a"}, 0) != "" || !s.reviewPushedBy(other.Repo, 7, "a") {
		t.Fatal("started next to the other registration's review")
	}
	if _, status, err := s.startReviewLoop(t.Context(), m.repos["repo1"], 7, "opened", nil); status != http.StatusConflict {
		t.Fatalf("second review: %d %v", status, err)
	}
	delete(m.running, pullKey(first, 7))
	m.loops["mine"] = &ReviewLoop{ID: "mine", RepoID: "repo2", Repo: other.Repo, PullRequest: 7, HeadSHA: "a", CreatedAt: time.Now()}
	m.loops["theirs"] = &ReviewLoop{ID: "theirs", RepoID: "repo1", Repo: first, PullRequest: 7, HeadSHA: "a", Pushed: []string{"fix"}, CreatedAt: time.Now()}
	if action := s.pollAction(other, forge.PullRequestInfo{Number: 7, HeadSHA: "fix"}, 0); action != "" {
		t.Fatalf("the other registration's fix counted as %q", action)
	}
	if action := s.pollAction(other, forge.PullRequestInfo{Number: 7, HeadSHA: "new"}, 0); action != "synchronized" {
		t.Fatalf("a person's push counted as %q", action)
	}
	// The same repository by its other address is refused.
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/pr-reviews/repos", strings.NewReader(`{"repo":"git@git.example.test:o/r.git"}`)))
	if w.Code != http.StatusConflict {
		t.Fatalf("registered twice: %d %s", w.Code, w.Body.String())
	}
}

// Nothing is fixed on a pull request that was merged during the review.
func TestReviewStopsWhenThePullRequestIsClosed(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, nil, true)
	fake.pull.State = "closed"
	loop := &ReviewLoop{ID: "l", RepoID: "repo1", Repo: "https://git.example.test/o/r.git", PullRequest: 7, HeadBranch: "feature/login", Rounds: []ReviewRound{{Number: 1}}}
	status := ""
	if s.fixReviewRound(loop, defaultReviewConfig(), nil, func(got, _ string) { status = got }) || status != "stopped" || len(*runs) != 0 {
		t.Fatalf("status %q, %d runs", status, len(*runs))
	}
}

// A comment is only replaced when it is gone.
func TestReviewCommentIsNotDuplicated(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{1: "old"}, editStatus: http.StatusBadGateway}
	s, _ := reviewTestServer(t, fake, nil, true)
	loop := &ReviewLoop{ID: "l", RepoID: "repo1", Repo: "https://git.example.test/o/r.git", PullRequest: 7, CommentID: 1, Status: "running"}
	s.postReviewComment(t.Context(), loop)
	if _, count := fake.comment(); count != 1 || loop.CommentID != 1 {
		t.Fatalf("%d comments after a failed edit", count)
	}
	fake.editStatus = http.StatusNotFound
	s.postReviewComment(t.Context(), loop)
	if _, count := fake.comment(); count != 2 || loop.CommentID != 2 {
		t.Fatalf("%d comments after the old one was deleted", count)
	}
	fake.editStatus = http.StatusTooManyRequests
	s.postReviewComment(t.Context(), loop)
	if _, count := fake.comment(); count != 2 {
		t.Fatalf("%d comments after a rate limit", count)
	}
	// Another account's comment, which this one may never edit.
	fake.editStatus = http.StatusForbidden
	s.postReviewComment(t.Context(), loop)
	if _, count := fake.comment(); count != 3 || loop.CommentID != 3 {
		t.Fatalf("%d comments after the edit was refused", count)
	}
}
