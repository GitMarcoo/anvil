package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"anvil/internal/forge"
)

const minorReview = `{"verdict":"approve","summary":"Fine.","findings":[{"id":"hidden","file":"a.ts","line":3,"severity":"minor","issue":"hides a run","suggestion":"show it"},{"id":"typo","severity":"nit","issue":"typo"}],"questions":["Is six enough?"]}`

func followUp(t *testing.T, s *Server, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/pr-reviews/"+id+"/follow-up", strings.NewReader(body)))
	return w
}

func needingYou(t *testing.T, s *Server) int {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/pr-reviews/needs-you", nil))
	var out struct{ Count int }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
		t.Fatalf("needs-you = %d %s", w.Code, w.Body.String())
	}
	return out.Count
}

// reviewedLoop runs a review that ends with a minor finding, a nit and a question.
func reviewedLoop(t *testing.T, s *Server) *ReviewLoop {
	t.Helper()
	if _, _, err := s.startReviewLoop(context.Background(), s.reviews().repos["repo1"], 7, "", nil); err != nil {
		t.Fatal(err)
	}
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status == "approved" })
	waitIdle(t, s)
	return loop
}

func waitIdle(t *testing.T, s *Server) {
	t.Helper()
	m := s.reviews()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		m.mu.Lock()
		running := len(m.running)
		m.mu.Unlock()
		if running == 0 {
			return
		}
	}
	t.Fatal("a review is still running")
}

func waitFollowUp(t *testing.T, s *Server, id string) *ReviewFollowUp {
	t.Helper()
	return waitForLoop(t, s, func(l *ReviewLoop) bool { return l.ID == id && l.FollowUp != nil && l.FollowUp.Status != "sending" }).FollowUp
}

func TestReviewFollowUpFixesWhatWasPicked(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, []string{minorReview, `{"verdict":"approve","summary":"Good.","findings":[]}`}, true)
	loop := reviewedLoop(t, s)
	if needingYou(t, s) != 1 {
		t.Fatal("a review with a question and findings needs a person")
	}
	for body, want := range map[string]int{`{"action":"fix"}`: 400, `{"action":"fix","findings":["nope"]}`: 400, `{"action":"merge"}`: 400} {
		if w := followUp(t, s, loop.ID, body); w.Code != want {
			t.Fatalf("%s = %d %s", body, w.Code, w.Body.String())
		}
	}
	if w := followUp(t, s, loop.ID, `{"action":"fix","findings":["hidden"],"answers":[{"question":"Is six enough?","answer":"No, drop the limit"},{"question":"made up","answer":"x"}],"remarks":"keep it small"}`); w.Code != http.StatusAccepted {
		t.Fatalf("fix = %d %s", w.Code, w.Body.String())
	}
	fixed := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.ID != loop.ID && l.Status == "approved" })
	if len(fixed.Rounds) != 2 || !fixed.Rounds[0].Chosen || fixed.Rounds[0].FixCommit != "fix-1" || fixed.Rounds[1].Number != 2 || len(*runs) != 3 {
		t.Fatalf("want a fix and then a review: %+v, %d runs", fixed, len(*runs))
	}
	fix, review := (*runs)[1], (*runs)[2]
	for _, want := range []string{"[hidden]", "show it", "Decision: No, drop the limit", "keep it small"} {
		if !strings.Contains(fix.Task, want) {
			t.Errorf("the fix lacks %q: %s", want, fix.Task)
		}
	}
	if strings.Contains(fix.Task, "[typo]") || strings.Contains(fix.Task, "made up") || !fix.CreatePR || !strings.Contains(review.Task, "drop the limit") {
		t.Fatalf("fix = %s\nreview = %s", fix.Task, review.Task)
	}
	waitIdle(t, s)
	if needingYou(t, s) != 0 {
		t.Fatal("nothing is left for a person")
	}
	if w := followUp(t, s, loop.ID, `{"action":"done"}`); w.Code != http.StatusConflict {
		t.Fatalf("only the latest review takes a follow-up: %d", w.Code)
	}
}

func TestReviewNeedsYouUntilDoneOrClosed(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{minorReview}, true)
	loop := reviewedLoop(t, s)
	m := s.reviews()
	mark := func(open ...forge.PullRequestInfo) {
		m.mu.Lock()
		m.markClosedLocked("repo1", open)
		m.mu.Unlock()
	}
	if mark(); needingYou(t, s) != 0 {
		t.Fatal("a merged pull request needs nobody")
	}
	if mark(forge.PullRequestInfo{Number: 7}); needingYou(t, s) != 1 {
		t.Fatal("a reopened pull request does again")
	}
	if mark(make([]forge.PullRequestInfo, openPullRequestsLimit)...); needingYou(t, s) != 1 {
		t.Fatal("missing from a full list does not mean closed")
	}
	if w := followUp(t, s, loop.ID, `{"action":"done"}`); w.Code != http.StatusAccepted || needingYou(t, s) != 0 {
		t.Fatalf("done = %d %s", w.Code, w.Body.String())
	}
}

func TestReviewAgentForPrefersWhoOpenedThePullRequest(t *testing.T) {
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	loop := &ReviewLoop{Repo: "https://git.example.test/o/r.git", PullRequestURL: "https://git.example.test/o/r/pulls/7", HeadBranch: "feature/login"}
	if got := s.reviewAgentFor(loop); got != nil {
		t.Fatalf("no workspaces: %+v", got)
	}
	now := time.Now()
	workspace := func(id string, age time.Duration, change func(*Session)) {
		session := &Session{ID: id, Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: "ssh://git@git.example.test/o/r.git", CreatedAt: now.Add(-age)}
		change(session)
		s.sessions[id] = session
	}
	workspace("other-repo", 0, func(x *Session) {
		x.RepositoryURL, x.PublishBranch = "https://git.example.test/o/other.git", "feature/login"
	})
	workspace("codex", 0, func(x *Session) { x.Agent, x.PublishBranch = "codex", "feature/login" })
	workspace("someone", 0, func(x *Session) { x.OwnerID, x.PublishBranch = "u2", "feature/login" })
	if got := s.reviewAgentFor(loop); got != nil {
		t.Fatalf("none of these can take it: %+v", got)
	}
	workspace("branch", time.Hour, func(x *Session) { x.PublishBranch = "feature/login" })
	if got := s.reviewAgentFor(loop); got == nil || got.Session != "branch" {
		t.Fatalf("got %+v", got)
	}
	// It opened the pull request, and another since.
	workspace("opener", 2*time.Hour, func(x *Session) {
		x.addPullRequest(loop.PullRequestURL)
		x.addPullRequest("https://git.example.test/o/r/pulls/8")
	})
	if got := s.reviewAgentFor(loop); got == nil || got.Session != "opener" || got.Thread != "" {
		t.Fatalf("got %+v", got)
	}
	s.sessions["opener"].Threads = []Thread{{ID: "login", Branch: "feature/login", Agent: "claude"}}
	if got := s.reviewAgentFor(loop); got == nil || got.Session != "opener" || got.Thread != "login" {
		t.Fatalf("the session on the branch goes before Main: %+v", got)
	}
}

// A branch's name says nothing about a fork's pull request, or one from a
// branch everybody has checked out.
func TestReviewAgentForNeedsMoreThanASharedBranch(t *testing.T) {
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const repo, pull = "https://git.example.test/o/r.git", "https://git.example.test/o/r/pulls/7"
	s.sessions["w1"] = &Session{ID: "w1", Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: repo, PublishBranch: "work", Threads: []Thread{{ID: "t1", Branch: "main"}}}
	loops := []*ReviewLoop{
		{Repo: repo, PullRequestURL: pull, HeadBranch: "work", FromFork: true},
		{Repo: repo, PullRequestURL: pull, HeadBranch: "work", SharedBranch: true},
		{Repo: repo, PullRequestURL: pull, HeadBranch: "main"},
	}
	for _, loop := range loops {
		if got := s.reviewAgentFor(loop); got != nil {
			t.Errorf("%+v matched %+v", loop, got)
		}
	}
	s.sessions["w1"].addPullRequest(pull)
	for _, loop := range loops {
		if got := s.reviewAgentFor(loop); got == nil || got.Thread != "" {
			t.Errorf("%+v: the workspace that opened it: %+v", loop, got)
		}
	}
}

func TestReviewFollowUpGoesToTheAgent(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{minorReview}, true)
	loop := reviewedLoop(t, s)
	dir := t.TempDir()
	if err := os.MkdirAll(dir+"/.git/anvil-terminal", 0o755); err != nil {
		t.Fatal(err)
	}
	s.sessions["work"] = &Session{ID: "work", Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: loop.Repo, PullRequestURL: loop.PullRequestURL, WorkspacePath: dir, Sandbox: &Sandbox{Name: "anvil-work"}}
	state := agentStatePath(dir, "agent")
	writer, agent := newFakeAgent(t, state)
	s.terminals = map[string]*terminalProcess{terminalKey("work", false): {pty: writer, statePath: state, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}
	chatPasteDelay = 0
	t.Cleanup(func() { chatPasteDelay = 300 * time.Millisecond })
	body := `{"action":"send","findings":["hidden"],"answers":[{"question":"Is six enough?","answer":"No"}]}`

	// A permission prompt would take the message as its answer.
	if err := os.WriteFile(state, []byte("waiting permission\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := followUp(t, s, loop.ID, body); w.Code != http.StatusAccepted {
		t.Fatalf("send = %d %s", w.Code, w.Body.String())
	}
	if got := waitFollowUp(t, s, loop.ID); got.Status != "failed" || !strings.Contains(got.Error, "waiting for an answer") || needingYou(t, s) != 1 {
		t.Fatalf("follow-up = %+v", got)
	}

	if err := os.WriteFile(state, []byte("idle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := followUp(t, s, loop.ID, body); w.Code != http.StatusAccepted {
		t.Fatalf("send = %d %s", w.Code, w.Body.String())
	}
	if got := waitFollowUp(t, s, loop.ID); got.Status != "sent" || got.Session != "work" || got.Created || needingYou(t, s) != 0 {
		t.Fatalf("follow-up = %+v", got)
	}
	typed := agent.text(writer)
	for _, want := range []string{"pull request #7", "[hidden] minor a.ts:3: hides a run Suggestion: show it", "Decision: No", "`feature/login`"} {
		if !strings.Contains(string(typed), want) {
			t.Errorf("message lacks %q: %s", want, typed)
		}
	}
	if strings.Count(string(typed), "\x1b[200~") != 1 {
		t.Errorf("nothing should be typed while the agent waits: %q", typed)
	}
}

func TestReviewFollowUpStartsAWorkspaceWhenTheAgentIsGone(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{minorReview}, true)
	loop := reviewedLoop(t, s)
	created := make(chan CreateSessionRequest, 1)
	s.creator = func(_ context.Context, req CreateSessionRequest, id string, _ *slog.Logger) (*Session, error) {
		created <- req
		return nil, context.Canceled
	}
	if w := followUp(t, s, loop.ID, `{"action":"send","findings":["hidden","typo"]}`); w.Code != http.StatusAccepted {
		t.Fatalf("send = %d %s", w.Code, w.Body.String())
	}
	req := <-created
	if req.BaseBranch != "feature/login" || req.Agent != "claude" || !req.StartAgent || !strings.Contains(req.Instruction, "[typo]") {
		t.Fatalf("request = %+v", req)
	}
	got := waitFollowUp(t, s, loop.ID)
	if session := s.sessionSnapshot(got.Session); got.Status != "sent" || !got.Created || session == nil || session.PullRequestURL != loop.PullRequestURL {
		t.Fatalf("follow-up = %+v", got)
	}
}
