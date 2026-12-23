package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func reviewLoopCount(s *Server) int {
	m := s.reviews()
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.loops)
}

func TestReviewPollingLeavesPullRequestsOpenBeforeAlone(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, []string{`{"verdict":"approve","summary":"Fine.","findings":[]}`}, true)
	s.pollReviews(context.Background())
	repo := s.reviews().repos["repo1"]
	if !repo.Polled || repo.PolledFrom != 7 || repo.LastChecked.IsZero() || repo.CheckError != "" {
		t.Fatalf("the first look should only note what is open: %+v", repo)
	}
	s.pollReviews(context.Background())
	if len(*runs) != 0 || reviewLoopCount(s) != 0 {
		t.Fatalf("pull request #7 was open before and should not be reviewed: %d runs", len(*runs))
	}
}

func TestReviewPollingReviewsNewPullRequestsAndPushes(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, []string{`{"verdict":"approve","summary":"Fine.","findings":[]}`}, true)
	m := s.reviews()
	m.repos["repo1"].Polled, m.repos["repo1"].PolledFrom = true, 6

	s.pollReviews(context.Background())
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status == "approved" })
	if loop.PullRequest != 7 || loop.HeadSHA != "head1" || len(*runs) != 1 {
		t.Fatalf("loop = %+v, %d runs", loop, len(*runs))
	}
	s.pollReviews(context.Background())
	if reviewLoopCount(s) != 1 {
		t.Fatal("a reviewed commit should not be reviewed again")
	}

	// A new push with on_push off is noted once and not reviewed.
	fake.mu.Lock()
	fake.config, fake.pull.HeadRef.SHA = "on_push: false\n", "head2"
	fake.mu.Unlock()
	s.pollReviews(context.Background())
	s.pollReviews(context.Background())
	if reviewLoopCount(s) != 1 {
		t.Fatal("with on_push off a push should not start a review")
	}

	// By default the next push is.
	fake.mu.Lock()
	fake.config, fake.pull.HeadRef.SHA = "", "head3"
	fake.mu.Unlock()
	s.pollReviews(context.Background())
	waitForLoop(t, s, func(l *ReviewLoop) bool { return l.HeadSHA == "head3" && l.Status == "approved" })
}

func TestReviewPollingSkipsTheLoopsOwnPushes(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}, config: ""}
	s, _ := reviewTestServer(t, fake, []string{
		`{"verdict":"changes","summary":"Bug.","findings":[{"id":"bug","severity":"major","issue":"broken"}]}`,
		`{"verdict":"approve","summary":"Fixed.","findings":[]}`,
	}, true)
	m := s.reviews()
	m.repos["repo1"].Polled, m.repos["repo1"].PolledFrom = true, 6
	s.pollReviews(context.Background())
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status == "approved" })
	if len(loop.Pushed) != 1 {
		t.Fatalf("loop = %+v", loop)
	}
	fake.mu.Lock()
	fake.pull.HeadRef.SHA = loop.Pushed[0]
	fake.mu.Unlock()
	s.pollReviews(context.Background())
	time.Sleep(50 * time.Millisecond)
	if reviewLoopCount(s) != 1 {
		t.Fatal("the loop's own fix should not start another review")
	}
}

// The list of open pull requests doesn't say what became of the others.
func TestReviewPollingLearnsWhatWasMerged(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{`{"verdict":"approve","summary":"Fine.","findings":[]}`}, true)
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	m := s.reviews()
	m.mu.Lock()
	m.loops[loop.ID].Closed = true
	m.mu.Unlock()
	look := func() string {
		s.learnClosedAs(context.Background(), m.repos["repo1"])
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.loops[loop.ID].ClosedAs
	}
	if got := look(); got != "" {
		t.Fatalf("still open on the host, but closedAs = %q", got)
	}
	fake.mu.Lock()
	fake.pull.State, fake.pull.Merged = "closed", true
	fake.mu.Unlock()
	if got := look(); got != "merged" {
		t.Fatalf("closedAs = %q, want merged", got)
	}
}

func TestClosedLookupsMoveOnAfterFailures(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{`{"verdict":"approve","summary":"Fine.","findings":[]}`}, true)
	fake.mu.Lock()
	fake.pull.State, fake.pull.Merged = "closed", true
	fake.mu.Unlock()
	m := s.reviews()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/pulls/7"):
			fake.handler(t).ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/pulls/99"):
			http.Error(w, "gone", http.StatusNotFound)
		default:
			http.Error(w, "broken", http.StatusInternalServerError)
		}
	}))
	defer host.Close()
	t.Setenv("ANVIL_FORGEJO_URL", host.URL)
	repo := *m.repos["repo1"]
	repo.Repo = host.URL + "/o/r.git"
	at := time.Now()
	add := func(number int64, age time.Duration) string {
		id := fmt.Sprintf("loop-%d", number)
		m.loops[id] = &ReviewLoop{ID: id, RepoID: "repo1", PullRequest: number, Status: "approved", Closed: true, CreatedAt: at.Add(-age)}
		return id
	}
	old, deleted := add(7, time.Hour), add(99, 0)
	for i := int64(0); i < closedLookups; i++ {
		add(100+i, time.Minute)
	}
	for range 2 {
		s.learnClosedAs(context.Background(), &repo)
	}
	if got := m.loops[deleted].ClosedAs; got != "closed" {
		t.Errorf("deleted pull request = %q, want closed", got)
	}
	if got := m.loops[old].ClosedAs; got != "merged" {
		t.Errorf("older pull request = %q, want merged: failing ones hold it up", got)
	}
}

// savedReviews keeps the last saved state of each review.
type savedReviews struct {
	ReviewStore
	mu    sync.Mutex
	loops map[string]*ReviewLoop
}

func (store *savedReviews) SaveReviewLoop(_ context.Context, loop *ReviewLoop) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.loops[loop.ID] = cloneReviewLoop(loop)
	return nil
}

func TestPollingSavesHowAPullRequestWasClosed(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{`{"findings":[]}`}, true)
	fake.pull.State, fake.pull.Merged = "closed", true
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/pulls") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		fake.handler(t).ServeHTTP(w, r)
	}))
	defer host.Close()
	t.Setenv("ANVIL_FORGEJO_URL", host.URL)
	store := &savedReviews{loops: map[string]*ReviewLoop{}}
	m := s.reviews()
	m.store = store
	m.repos["repo1"].Polled = true
	m.loops["done"] = &ReviewLoop{ID: "done", RepoID: "repo1", PullRequest: 7, Status: "approved", CreatedAt: time.Now()}
	s.pollReviews(context.Background())
	if saved := store.loops["done"]; saved == nil || !saved.Closed || saved.ClosedAs != "merged" {
		t.Fatalf("saved = %+v, want closed as merged", saved)
	}
}
