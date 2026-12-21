package server

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"anvil/internal/forge"
)

// Findings are also posted on the lines they are about, once each: neither a
// later round nor the review of a later version repeats a comment.

// postLineComments comments the last round's findings on their lines. What
// can't be placed is still in the summary comment.
func (s *Server) postLineComments(ctx context.Context, loop *ReviewLoop) {
	round := &loop.Rounds[len(loop.Rounds)-1]
	posted := s.postedLineComments(loop)
	comments, findings := []forge.LineComment{}, []int{}
	for i, finding := range round.Findings {
		file := path.Clean(finding.File)
		if finding.File == "" || finding.Line <= 0 || path.IsAbs(file) || file == "." || strings.HasPrefix(file, "..") || posted[lineCommentKey(finding)] {
			continue
		}
		posted[lineCommentKey(finding)] = true
		comments = append(comments, forge.LineComment{Path: file, Line: finding.Line, Body: lineCommentBody(finding)})
		findings = append(findings, i)
	}
	if len(comments) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	host, repo, err := s.gitHost(ctx, loop.OwnerID, "", loop.Repo)
	if err != nil {
		s.logger.Warn("review line comments", "loop_id", loop.ID, "error", err)
		return
	}
	placed, err := host.AddLineComments(ctx, repo, loop.PullRequest, loop.reviewedCommit(), fmt.Sprintf("Anvil review, round %d", round.Number), comments)
	if err != nil {
		s.logger.Warn("review line comments", "loop_id", loop.ID, "error", err)
		return
	}
	for _, i := range placed {
		round.Findings[findings[i]].Commented = true
	}
	s.saveReviewLoop(loop)
}

// postedLineComments are the findings already commented on in the loop's pull
// request, by lineCommentKey.
func (s *Server) postedLineComments(loop *ReviewLoop) map[string]bool {
	m := s.reviews()
	m.mu.Lock()
	defer m.mu.Unlock()
	posted := map[string]bool{}
	for _, other := range m.loops {
		if other.RepoID != loop.RepoID || other.PullRequest != loop.PullRequest {
			continue
		}
		for _, round := range other.Rounds {
			for _, finding := range round.Findings {
				if finding.Commented {
					posted[lineCommentKey(finding)] = true
				}
			}
		}
	}
	return posted
}

func lineCommentKey(finding ReviewFinding) string {
	return path.Clean(finding.File) + "\x00" + finding.ID
}

func lineCommentBody(finding ReviewFinding) string {
	body := "**" + finding.Severity + "**: " + finding.Issue
	if finding.Suggestion != "" {
		body += "\n\n_Suggestion: " + finding.Suggestion + "_"
	}
	return body
}

// carryOver tells a new review what became of the previous one of the same
// pull request, so it doesn't start from nothing on every push.
func (loop *ReviewLoop) carryOver(previous *ReviewLoop) {
	loop.Dismissed = slices.Clone(previous.Dismissed)
	loop.DismissedQuestions = slices.Clone(previous.DismissedQuestions)
	loop.AuthorAnswers = append(slices.Clone(previous.AuthorAnswers), previous.settledByAuthor()...)
	answers := slices.Clone(previous.Answers)
	open, questions := previous.openFindings(), previous.Questions
	if len(previous.Rounds) == 0 {
		open = previous.Earlier // it never got to a review
	}
	if done := previous.FollowUp; done != nil && done.Status != "failed" {
		answers = append(answers, done.Answers...)
		if done.Action == "done" {
			loop.Dismissed = append(loop.Dismissed, open...)
			loop.DismissedQuestions = append(loop.DismissedQuestions, questions...)
			open = nil
		}
	}
	loop.Earlier = slices.Clone(open)
	// This review's own answers come last and win.
	merged := []ReviewAnswer{}
	for _, answer := range append(answers, loop.Answers...) {
		merged = slices.DeleteFunc(merged, func(other ReviewAnswer) bool { return other.Question == answer.Question })
		merged = append(merged, answer)
	}
	loop.Answers = merged
}

func writeEarlierReview(b *strings.Builder, loop *ReviewLoop) {
	if len(loop.Earlier) > 0 {
		b.WriteString("\nAn earlier version of this pull request was reviewed before. That review left these open; report one again (same id) only if it is still there:\n")
		for _, finding := range loop.Earlier {
			b.WriteString(findingForAgent(finding))
		}
	}
	if len(loop.Dismissed) > 0 || len(loop.DismissedQuestions) > 0 {
		b.WriteString("\nA person saw these and decided nothing needs to be done; do not bring them up again:\n")
		for _, finding := range loop.Dismissed {
			b.WriteString(findingForAgent(finding))
		}
		for _, question := range loop.DismissedQuestions {
			b.WriteString("- " + question + "\n")
		}
	}
}
