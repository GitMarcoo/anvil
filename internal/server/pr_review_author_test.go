package server

import (
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// reviewAuthorIn adds the workspace that made the pull request. Each message
// typed to its agent is answered with the next of replies, which may push.
func reviewAuthorIn(t *testing.T, s *Server, fake *fakeForgejo, replies ...func() string) (messages func() []string, setState func(string)) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(dir+"/.git/anvil-terminal", 0o755); err != nil {
		t.Fatal(err)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	statePath := agentStatePath(dir, "agent")
	setState = func(state string) {
		if err := os.WriteFile(statePath, []byte(state+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setState("idle")
	s.sessions["work"] = &Session{ID: "work", Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: "https://git.example.test/o/r.git", PullRequestURL: fake.pull.URL, WorkspacePath: dir, Sandbox: &Sandbox{Name: "anvil-work"}}
	s.terminals = map[string]*terminalProcess{terminalKey("work", false): {pty: writer, statePath: statePath, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}}
	delay, quiet, pickUp := chatPasteDelay, authorQuietTime, pickUpTime
	chatPasteDelay, authorQuietTime, pickUpTime = 0, 300*time.Millisecond, 300*time.Millisecond
	var mu sync.Mutex
	got := []string{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		path := regexp.MustCompile(`write your answer to (\S+\.json)`)
		pending, buffer := "", make([]byte, 64<<10)
		for {
			n, err := reader.Read(buffer)
			if err != nil {
				return
			}
			pending += string(buffer[:n])
			// The Enter after a message can arrive in a read of its own.
			if strings.TrimLeft(pending, "\r") == "\x1b" {
				fake.mu.Lock()
				fake.escapes++
				fake.mu.Unlock()
				pending = ""
				continue
			}
			match := path.FindStringSubmatch(pending)
			if match == nil || !strings.Contains(pending, "\x1b[201~") {
				continue
			}
			mu.Lock()
			got = append(got, pending)
			turn := len(got) - 1
			mu.Unlock()
			pending = ""
			// It starts on the message, as Claude Code's hooks report.
			_ = os.WriteFile(statePath, []byte("working\n"), 0o644)
			if turn < len(replies) {
				_ = os.WriteFile(match[1], []byte(replies[turn]()), 0o644)
			}
		}
	}()
	t.Cleanup(func() {
		waitIdle(t, s)
		writer.Close()
		<-done
		reader.Close()
		chatPasteDelay, authorQuietTime, pickUpTime = delay, quiet, pickUp
	})
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), got...) }, setState
}

func (f *fakeForgejo) push(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pull.HeadRef.SHA = sha
}

const authorFirstReview = `{"summary":"Hm.","findings":[{"id":"bug","file":"a.go","line":3,"severity":"major","issue":"broken"},{"id":"taste","severity":"nit","issue":"rename"}],"questions":["Why   a map?","Which colour?"]}`

func TestReviewGoesBackAndForthWithTheAuthor(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, []string{authorFirstReview, `{"summary":"Good.","findings":[]}`}, true)
	messages, _ := reviewAuthorIn(t, s, fake, func() string {
		fake.push("author-1")
		return `{"summary":"Fixed it.","fixed":["bug","made-up"],"skipped":[{"id":"taste","reason":"matches the rest"}],"answers":[{"id":"q1","answer":"Lookups"},{"id":"q9","answer":"x"}]}`
	})
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	first := loop.Rounds[0]
	if loop.Status != "approved" || len(loop.Rounds) != 2 || first.FixCommit != "author-1" || strings.Join(first.Fixed, ",") != "bug" || first.FixTask != "" || strings.Join(loop.Pushed, ",") != "author-1" {
		t.Fatalf("loop = %+v", loop)
	}
	// What the author can't answer is left for the person.
	if strings.Join(loop.Questions, "|") != "Which colour?" || len(first.Answers) != 1 {
		t.Fatalf("questions = %q, answers = %+v", loop.Questions, first.Answers)
	}
	if len(*runs) != 2 || (*runs)[1].CreatePR {
		t.Fatalf("want two reviews and no fixer: %d runs", len(*runs))
	}
	if message := messages()[0]; strings.Index(message, "These are smaller") < strings.Index(message, "[bug]") || strings.Index(message, "These are smaller") > strings.Index(message, "[taste]") {
		t.Fatalf("only what the settings say must be fixed: %s", message)
	}
	if message := messages()[0]; !strings.Contains(message, "[taste]") || !strings.Contains(message, "[q2] Which colour?") {
		t.Fatalf("the author should get everything: %s", message)
	}
	for _, want := range []string{"matches the rest", "Answer: Lookups"} {
		if !strings.Contains((*runs)[1].Task, want) {
			t.Errorf("the new reviewer should know %q: %s", want, (*runs)[1].Task)
		}
	}
	next := &ReviewLoop{}
	next.carryOver(loop)
	if len(next.AuthorAnswers) != 2 || next.AuthorAnswers[1].Answer != "matches the rest" {
		t.Fatalf("the next review should know what was settled: %+v", next.AuthorAnswers)
	}
}

func TestReviewerJudgesTheAuthorsReasons(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}, config: "max_rounds: 5\nfix_by: ' Author'\n"}
	s, runs := reviewTestServer(t, fake, []string{`{"findings":[{"id":"bug","severity":"major","issue":"broken"}]}`}, true)
	dispute := func() string { return `{"skipped":[{"id":"bug","reason":"it can't happen"}]}` }
	reviewAuthorIn(t, s, fake, dispute, dispute)
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	// Two reviewers saw the same thing; a third on the same commit adds nothing.
	if loop.Status != "open-findings" || len(*runs) != 2 || loop.Note != "" || !strings.Contains((*runs)[1].Task, "it can't happen") {
		t.Fatalf("a disagreement ends with the person: %+v, %d runs", loop, len(*runs))
	}
	if waitIdle(t, s); needingYou(t, s) != 1 {
		t.Fatal("the person should be asked")
	}
}

func TestAuthorSettlesSmallFindings(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, []string{`{"findings":[{"id":"taste","severity":"nit","issue":"rename"}]}`}, true)
	reviewAuthorIn(t, s, fake, func() string { return `{"skipped":[{"id":"taste","reason":"matches the rest"}]}` })
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	if waitIdle(t, s); loop.Status != "approved" || len(*runs) != 1 || needingYou(t, s) != 0 {
		t.Fatalf("loop = %+v, %d runs", loop, len(*runs))
	}
}

func TestImplementerStandsInForTheAuthor(t *testing.T) {
	for name, state := range map[string]string{"waits for the person": "waiting permission", "does not answer": "idle"} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeForgejo{comments: map[int64]string{}}
			s, runs := reviewTestServer(t, fake, []string{`{"findings":[{"id":"bug","severity":"major","issue":"broken"}]}`, `{"findings":[]}`}, true)
			_, setState := reviewAuthorIn(t, s, fake)
			setState(state)
			webhook(t, s, "opened", "head1")
			loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
			if loop.Status != "approved" || len(*runs) != 3 || loop.Rounds[0].Author == nil || loop.Rounds[0].Author.Error == "" || loop.Rounds[0].FixCommit != "fix-1" {
				t.Fatalf("loop = %+v, %d runs", loop, len(*runs))
			}
		})
	}
	t.Run("is interrupted", func(t *testing.T) {
		fake := &fakeForgejo{comments: map[int64]string{}}
		s, _ := reviewTestServer(t, fake, []string{`{"findings":[{"id":"bug","severity":"major","issue":"broken"}]}`, `{"findings":[]}`}, true)
		_, setState := reviewAuthorIn(t, s, fake)
		setState("idle")
		webhook(t, s, "opened", "head1")
		waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fake.escapes == 0 {
			t.Fatal("the author should be interrupted when it does not answer")
		}
	})
	t.Run("fix_by", func(t *testing.T) {
		fake := &fakeForgejo{comments: map[int64]string{}, config: "fix_by: implementer\n"}
		s, _ := reviewTestServer(t, fake, []string{`{"findings":[{"id":"bug","severity":"major","issue":"broken"}]}`, `{"findings":[]}`}, true)
		messages, _ := reviewAuthorIn(t, s, fake)
		webhook(t, s, "opened", "head1")
		loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
		if loop.Rounds[0].Author != nil || len(messages()) != 0 {
			t.Fatalf("loop = %+v", loop)
		}
	})
}

func TestReviewStopsWhenThePullRequestIsMerged(t *testing.T) {
	fake := &fakeForgejo{comments: map[int64]string{}}
	s, runs := reviewTestServer(t, fake, []string{authorFirstReview}, true)
	reviewAuthorIn(t, s, fake, func() string {
		fake.mu.Lock()
		fake.pull.State = "closed"
		fake.mu.Unlock()
		return `{"fixed":["bug"]}`
	})
	webhook(t, s, "opened", "head1")
	loop := waitForLoop(t, s, func(l *ReviewLoop) bool { return l.Status != "running" })
	if loop.Status != "stopped" || len(*runs) != 1 {
		t.Fatalf("loop = %+v, %d runs", loop, len(*runs))
	}
}

func TestFixBySetting(t *testing.T) {
	for value, want := range map[string]struct {
		fixBy string
		note  bool
	}{"": {"author", false}, "fix_by: Implementer": {"implementer", false}, "fix_by: implementor\nenabled: false": {"author", true}} {
		cfg, err := parseReviewConfig([]byte(value))
		if err != nil || cfg.FixBy != want.fixBy || (cfg.note != "") != want.note {
			t.Errorf("%q = %+v, %v", value, cfg, err)
		}
		if want.note && cfg.enabled() {
			t.Error("a typo in fix_by should not drop the other settings")
		}
	}
}
