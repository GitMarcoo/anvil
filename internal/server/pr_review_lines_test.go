package server

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"
)

func (f *fakeForgejo) lineComments() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.lines...)
}

func TestReviewCommentsOnLinesOnce(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{
		`{"findings":[{"id":"nil-deref","file":"./login.go","line":12,"severity":"major","issue":"user can be nil","suggestion":"check it"},{"id":"old","file":"a.go","line":3,"severity":"minor","issue":"old"},{"id":"general","severity":"minor","issue":"no tests"},{"id":"outside","file":"../x","line":1,"severity":"nit","issue":"x"}]}`,
		`{"findings":[{"id":"old","file":"a.go","line":4,"severity":"minor","issue":"old, still"},{"id":"new","file":"b.go","line":9,"severity":"nit","issue":"new"}]}`,
	}, true)
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status == "approved" })
	want := []string{"head1 login.go:12 **major**: user can be nil\n\n_Suggestion: check it_", "head1 a.go:3 **minor**: old", "fix-1 b.go:9 **nit**: new"}
	if got := fake.lineComments(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("line comments = %q", got)
	}
	if first := loop.Rounds[0].Findings; !first[0].Commented || first[2].Commented || first[3].Commented {
		t.Fatalf("findings = %+v", first)
	}
}

func TestNewCommitsStartANewReviewWithAllRounds(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}, config: "max_rounds: 2\n"}
	s, runs := reviewTestServer(t, fake, []string{`{"findings":[{"id":"x","file":"a.go","line":1,"severity":"major","issue":"still wrong"}],"questions":["Keep it?"]}`}, true)
	m := s.reviews()
	m.repos["repo1"].Polled, m.repos["repo1"].PolledFrom = true, 6
	s.pollReviews(context.Background())
	first := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status == "open-findings" })
	waitIdle(t, s)
	if w := followUp(t, s, first.ID, `{"action":"done"}`); w.Code != http.StatusAccepted {
		t.Fatalf("done = %d %s", w.Code, w.Body.String())
	}
	fake.mu.Lock()
	fake.pull.HeadRef.SHA = "head2"
	fake.mu.Unlock()
	s.pollReviews(context.Background())
	second := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.HeadSHA == "head2" && l.Status == "open-findings" })
	// Again review, fix, review: the count starts over.
	if len(second.Rounds) != 2 || len(*runs) != 6 {
		t.Fatalf("second = %+v after %d runs", second, len(*runs))
	}
	if task := (*runs)[3].Task; !strings.Contains(task, "do not bring them up again") || !strings.Contains(task, "still wrong") || !strings.Contains(task, "Keep it?") {
		t.Fatalf("the new review should know what was dismissed: %s", task)
	}
	if got := fake.lineComments(); len(got) != 1 {
		t.Fatalf("the same finding was commented again: %q", got)
	}
}

func TestCarryOver(t *testing.T) {
	previous := &ReviewLoop{Questions: []string{"a", "b"}, Answers: []ReviewAnswer{{"a", "old"}},
		Rounds:   []ReviewRound{{Findings: []ReviewFinding{{ID: "open"}, {ID: "fixed"}}, Fixed: []string{"fixed"}}},
		FollowUp: &ReviewFollowUp{Action: "send", Status: "sent", Answers: []ReviewAnswer{{"a", "new"}}}}
	loop := &ReviewLoop{Answers: []ReviewAnswer{{"b", "yes"}}}
	loop.carryOver(previous)
	if len(loop.Earlier) != 1 || loop.Earlier[0].ID != "open" || len(loop.Dismissed) != 0 || len(loop.Answers) != 2 || loop.Answers[0].Answer != "new" || loop.Answers[1].Answer != "yes" {
		t.Fatalf("carried over = %+v", loop)
	}
}

func (f *fakeForgejo) resolvedComments() map[int]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.resolved)
}

func TestFixedCommentsAreResolvedOnceAReviewerAgrees(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, _ := reviewTestServer(t, fake, []string{
		`{"findings":[{"id":"bug","file":"a.go","line":1,"severity":"major","issue":"broken"},{"id":"worse","file":"a.go","line":5,"severity":"major","issue":"worse"},{"id":"taste","file":"b.go","line":2,"severity":"nit","issue":"rename"}]}`,
		`{"findings":[{"id":"worse","file":"a.go","line":6,"severity":"minor","issue":"still"}]}`,
		`{"findings":[]}`,
	}, true)
	reviewAuthorIn(t, s, fake, func() string {
		fake.push("author-1")
		return `{"fixed":["bug","worse"],"skipped":[{"id":"taste","reason":"matches the rest"}]}`
	}, func() string { return `{}` })
	webhook(t, s, "opened", "head1")
	first := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status == "approved" })
	waitIdle(t, s)
	got := fake.resolvedComments()
	// "worse" is still there, whatever the author said.
	if len(got) != 2 || !strings.HasPrefix(got[0], "✅ Fixed in author-1") || !strings.Contains(got[0], "broken") || !strings.HasPrefix(got[2], "✅ Left as is: matches the rest") {
		t.Fatalf("resolved = %v", got)
	}
	// A later version's review resolves what the earlier one left.
	fake.push("head3")
	webhook(t, s, "synchronized", "head3")
	waitForLoop(t, s, func(l *ReviewLoop) bool { return l.ID != first.ID && l.Status == "approved" })
	waitIdle(t, s)
	if got := fake.resolvedComments(); len(got) != 3 || !strings.HasPrefix(got[1], "✅ ") {
		t.Fatalf("resolved = %v", got)
	}
	if stored := s.reviews().loops[first.ID]; !stored.Rounds[0].Findings[1].Resolved || len(fake.lineComments()) != 3 {
		t.Fatalf("stored = %+v", stored.Rounds[0].Findings)
	}
}
