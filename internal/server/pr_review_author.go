package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"anvil/internal/forge"
	"anvil/internal/safefs"
)

// The agent that made a pull request knows why it is the way it is, so a
// review's findings and questions go to it first. It fixes them, or says why
// not, and a new reviewer looks at the result and its reasons. The
// implementer (a fresh agent) takes over when that agent can't be reached. A
// person gets the questions the agent can't answer and what the two still
// disagree on in the end.

// ReviewAuthor is the agent a round's findings were sent to.
type ReviewAuthor struct {
	Session string `json:"session"`
	Thread  string `json:"thread,omitempty"`
	// Error is why it gave no answer; the implementer took over.
	Error string `json:"error,omitempty"`
}

// authorReply is what the agent writes to authorReplyPath.
type authorReply struct {
	Summary string       `json:"summary"`
	Fixed   []string     `json:"fixed"`
	Skipped []ReviewSkip `json:"skipped"`
	Answers []struct {
		ID     string `json:"id"`
		Answer string `json:"answer"`
	} `json:"answers"`
	Questions []string `json:"questions"`
}

const authorReplyLimit = 256 << 10

// authorQuietTime is how long an agent may sit idle without having replied.
var authorQuietTime = 10 * time.Minute

// authorReplyPath is in the workspace's own .git, which Anvil can read. The
// name is new for every round, so an old reply is never taken for this one.
func authorReplyPath(workspacePath, loopID string, round int) string {
	return filepath.Join(workspacePath, ".git", fmt.Sprintf("anvil-%s-%d.json", loopID, round))
}

type authorResult int

const (
	authorUnavailable authorResult = iota // the implementer should take over
	authorDone                            // the loop is finished
	authorReview                          // there is something to review again
)

// askReviewAuthor gives the last round's findings, and questions, to the agent
// that made the pull request, and waits for its reply.
func (s *Server) askReviewAuthor(loop *ReviewLoop, cfg reviewConfig, questions []string, finish func(status, outcome string)) authorResult {
	agent := s.reviewAgentFor(loop)
	if agent == nil {
		return authorUnavailable
	}
	last := &loop.Rounds[len(loop.Rounds)-1]
	last.Author = &ReviewAuthor{Session: agent.Session, Thread: agent.Thread}
	// Only a push made during the author's turn is its own.
	before := loop.reviewedCommit()
	if pull, err := s.reviewPullRequest(loop); err == nil && pull.HeadSHA != "" {
		before = pull.HeadSHA
	}
	loop.RunningStep = "author"
	s.saveReviewLoop(loop)
	reply, err := s.authorReply(loop, cfg, agent, questions)
	loop.RunningStep = ""

	pull, pullErr := s.reviewPullRequest(loop)
	if pullErr != nil {
		finish("failed", fmt.Sprintf("Could not read the pull request after round %d: %s", last.Number, pullErr))
		return authorDone
	}
	if pull.State != "open" {
		finish("stopped", "The pull request was closed or merged during the review.")
		return authorDone
	}
	pushed := pull.HeadSHA != "" && pull.HeadSHA != before
	// The host may need a moment to show a push.
	for try := 0; err == nil && !pushed && len(reply.Fixed) > 0 && try < 4; try++ {
		time.Sleep(s.reviewPollInterval())
		if pull, pullErr = s.reviewPullRequest(loop); pullErr == nil {
			pushed = pull.HeadSHA != "" && pull.HeadSHA != before
		}
	}
	if err != nil {
		last.Author.Error = err.Error()
		s.logger.Info("review author gave no answer", "loop_id", loop.ID, "error", err)
		if !pushed {
			return authorUnavailable
		}
		// The reviewer finds out what it did.
		last.Author.Error, reply.Summary = "", "It pushed changes without saying which findings they fix."
	}

	known := func(id string) bool {
		return slices.ContainsFunc(last.Findings, func(f ReviewFinding) bool { return f.ID == id })
	}
	last.FixSummary = oneLine(reply.Summary, 1000)
	for _, skip := range reply.Skipped {
		if skip.Reason = oneLine(skip.Reason, 2000); known(skip.ID) && skip.Reason != "" {
			last.Skipped = append(last.Skipped, skip)
		}
	}
	for _, answer := range reply.Answers {
		var number int
		if _, err := fmt.Sscanf(answer.ID, "q%d", &number); err != nil || number < 1 || number > len(questions) || strings.TrimSpace(answer.Answer) == "" {
			continue
		}
		question := questions[number-1]
		answered := ReviewAnswer{Question: question, Answer: oneLine(answer.Answer, 2000)}
		last.Answers = append(last.Answers, answered)
		loop.AuthorAnswers = append(loop.AuthorAnswers, answered)
		loop.Questions = slices.DeleteFunc(loop.Questions, func(other string) bool { return other == question })
	}
	for i := range reply.Questions {
		reply.Questions[i] = oneLine(reply.Questions[i], 2000)
	}
	loop.Questions = mergeQuestions(loop.Questions, reply.Questions)

	if pushed {
		for _, id := range reply.Fixed {
			if known(id) && !slices.Contains(last.Fixed, id) {
				last.Fixed = append(last.Fixed, id)
			}
		}
		last.FixCommit = pull.HeadSHA
		loop.Pushed = append(loop.Pushed, pull.HeadSHA)
		s.saveReviewLoop(loop)
		s.postReviewComment(context.Background(), loop)
		return authorReview
	}
	// Nothing was pushed, so what it says it fixed is still open.
	disputed, again, ignored := 0, 0, 0
	for _, finding := range last.Findings {
		skipped := slices.ContainsFunc(last.Skipped, func(skip ReviewSkip) bool { return skip.ID == finding.ID })
		switch {
		case !cfg.fixes(finding):
			if skipped {
				last.Settled = append(last.Settled, finding.ID)
			}
		case skipped:
			disputed++
			if loop.disputedBefore(finding.ID) {
				again++
			}
		default:
			ignored++
		}
	}
	switch {
	case ignored > 0:
		finish("stopped", fmt.Sprintf("Stopped in round %d: the agent that made the pull request pushed no fix for %d finding(s).", last.Number, ignored))
		return authorDone
	case disputed > 0 && again == disputed:
		// A second reviewer didn't accept its reasons either.
		finish("open-findings", fmt.Sprintf("Stopped in round %d: the reviewer and the agent that made the pull request disagree on %d finding(s).", last.Number, disputed))
		return authorDone
	case disputed > 0:
		// A new reviewer weighs its reasons.
		s.saveReviewLoop(loop)
		s.postReviewComment(context.Background(), loop)
		return authorReview
	}
	s.resolveLineComments(context.Background(), loop)
	finish("approved", fmt.Sprintf("Approved in round %d: the agent that made the pull request answered what was left.", last.Number))
	return authorDone
}

// disputedBefore reports whether the author gave a reason not to fix the
// finding in a round before the last.
func (loop *ReviewLoop) disputedBefore(id string) bool {
	for _, round := range loop.Rounds[:len(loop.Rounds)-1] {
		if round.Author != nil && round.Author.Error == "" && slices.ContainsFunc(round.Skipped, func(skip ReviewSkip) bool { return skip.ID == id }) {
			return true
		}
	}
	return false
}

// reviewedCommit is the commit the latest round looked at.
func (loop *ReviewLoop) reviewedCommit() string {
	if len(loop.Pushed) > 0 {
		return loop.Pushed[len(loop.Pushed)-1]
	}
	return loop.HeadSHA
}

func (s *Server) reviewPullRequest(loop *ReviewLoop) (forge.PullRequestInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	host, repo, err := s.gitHost(ctx, loop.OwnerID, "", loop.Repo)
	if err != nil {
		return forge.PullRequestInfo{}, err
	}
	return host.PullRequest(ctx, repo, loop.PullRequest)
}

// authorReply sends the last round to agent and waits until it has replied.
func (s *Server) authorReply(loop *ReviewLoop, cfg reviewConfig, agent *reviewAgent, questions []string) (authorReply, error) {
	session := s.sessionSnapshot(agent.Session)
	if session == nil || session.WorkspacePath == "" {
		return authorReply{}, errAgentSessionNotFound
	}
	round := loop.Rounds[len(loop.Rounds)-1]
	path := authorReplyPath(session.WorkspacePath, loop.ID, round.Number)
	ctx, cancel := context.WithTimeout(context.Background(), sessionRestoreTimeout+5*time.Minute)
	err := s.wakeAndSend(ctx, agent.Session, agent.Thread, authorMessage(loop, cfg, questions, path))
	cancel()
	// Unconfirmed may still come: wait for its answer as usual, and the
	// implementer only takes over once the agent goes quiet (and is stopped).
	if err != nil && !errors.Is(err, errDeliveryUnconfirmed) {
		return authorReply{}, err
	}
	timeout, err := time.ParseDuration(cfg.Timeout)
	if err != nil {
		timeout = 30 * time.Minute
	}
	key := terminalKey(agent.Session, false)
	if agent.Thread != "" {
		key = threadTerminalKey(agent.Session, false, agent.Thread)
	}
	// It may first finish what it was doing, so time counts from when it was
	// last seen working, up to a limit.
	started, active := time.Now(), time.Now()
	for {
		time.Sleep(s.reviewPollInterval())
		if data, err := safefs.ReadGitFile(path, authorReplyLimit); err == nil {
			var reply authorReply
			if json.Unmarshal(data, &reply) == nil { // else still being written
				return reply, nil
			}
		}
		if session := s.sessionSnapshot(agent.Session); session == nil || session.Status == "deleted" {
			return authorReply{}, errAgentSessionNotFound
		}
		quiet := min(authorQuietTime, timeout)
		switch s.terminalActivity(key).State {
		case "working":
			active = time.Now()
		case "waiting":
			quiet = timeout // a person may still answer it
		}
		if time.Since(active) > quiet || time.Since(started) > 3*timeout {
			// Stop it before the implementer takes over the branch.
			return s.stopAuthor(agent, key, path)
		}
	}
}

// stopAuthor interrupts an agent that did not answer in time, so it can't go
// on working while the implementer takes over, and takes a reply that landed
// meanwhile.
func (s *Server) stopAuthor(agent *reviewAgent, key, path string) (authorReply, error) {
	if target, _, _ := s.chatTargetIn(agent.Session, agent.Thread); target != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, _ = s.sendToAgent(ctx, target, "", "escape")
		cancel()
	}
	for try := 0; try < 3; try++ {
		time.Sleep(s.reviewPollInterval())
		if data, err := safefs.ReadGitFile(path, authorReplyLimit); err == nil {
			var reply authorReply
			if json.Unmarshal(data, &reply) == nil {
				return reply, nil
			}
		}
		if s.terminalActivity(key).State != "working" {
			break
		}
	}
	return authorReply{}, errors.New("it did not answer in time")
}

// authorMessage asks the agent that made the pull request to handle a round.
func authorMessage(loop *ReviewLoop, cfg reviewConfig, questions []string, replyPath string) string {
	var b strings.Builder
	round := loop.Rounds[len(loop.Rounds)-1]
	fmt.Fprintf(&b, "Anvil's reviewer looked at your pull request #%d %q (%s), branch `%s`. This is round %d of at most %d. A new reviewer reads your answer, so no person needs to pass it on.\n", loop.PullRequest, loop.Title, loop.PullRequestURL, loop.HeadBranch, round.Number, loop.MaxRounds)
	writeFindings := func(title string, fixes bool) {
		for _, finding := range round.Findings {
			if cfg.fixes(finding) == fixes {
				b.WriteString(title + findingForAgent(finding))
				title = ""
			}
		}
	}
	writeFindings("\nFix these findings. If one is wrong, leave it and say why:\n", true)
	writeFindings("\nThese are smaller. Fix one only if that is quick and makes the change better; otherwise leave it and say why:\n", false)
	if len(questions) > 0 {
		b.WriteString("\nQuestions. Answer those you can from the code, the task you were given and what the person told you. Don't guess: leave out what only the person can decide, and Anvil asks them.\n")
		for i, question := range questions {
			fmt.Fprintf(&b, "- [q%d] %s\n", i+1, question)
		}
	}
	writeDecisions(&b, loop.Answers, loop.Remarks)
	fmt.Fprintf(&b, "\nWork on branch `%s` and get its latest commits first. Keep unrelated work out of it. Run the relevant tests", loop.HeadBranch)
	if len(cfg.Validation) > 0 {
		fmt.Fprintf(&b, " and these checks: `%s`", strings.Join(cfg.Validation, "`, `"))
	}
	b.WriteString(", then commit and push once to that branch. Don't merge, and don't wait for the person.\n")
	fmt.Fprintf(&b, "\nLast, after pushing, write your answer to %s in this JSON format; the review goes on when it is there:\n", replyPath)
	b.WriteString(`{
  "summary": "what you changed",
  "fixed": ["ids of the findings you fixed and pushed"],
  "skipped": [{"id": "finding id", "reason": "why you left it"}],
  "answers": [{"id": "q1", "answer": "your answer"}],
  "questions": ["new decisions only the person can make"]
}`)
	return b.String()
}

// settledByAuthor are findings the author gave a reason for and no later
// round brought up again, for the next review to know.
func (loop *ReviewLoop) settledByAuthor() []ReviewAnswer {
	settled := []ReviewAnswer{}
	for i, round := range loop.Rounds {
		if round.Author == nil || round.Author.Error != "" {
			continue
		}
		for _, skip := range round.Skipped {
			again := i == len(loop.Rounds)-1 && !slices.Contains(round.Settled, skip.ID)
			for _, later := range loop.Rounds[i+1:] {
				again = again || slices.ContainsFunc(later.Findings, func(f ReviewFinding) bool { return f.ID == skip.ID })
			}
			for _, finding := range round.Findings {
				if finding.ID == skip.ID && !again {
					settled = append(settled, ReviewAnswer{Question: strings.TrimSpace(strings.TrimPrefix(findingForAgent(finding), "- ")), Answer: skip.Reason})
				}
			}
		}
	}
	return settled
}
