package server

import (
	"context"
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
