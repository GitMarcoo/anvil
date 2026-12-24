package server

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"anvil/internal/forge"
)

// Follow-up: when a schedule's previous run opened a pull request that is
// still open, the next run continues that branch instead of opening another
// pull request. The agent first gets the review comments and CI results, so it
// can fix what was wrong; its push updates the same pull request.

const (
	FollowUpContinue = "follow-up"
	FollowUpSkip     = "skip"
	FollowUpFresh    = "fresh"
)

func normalizeFollowUp(mode string) (string, error) {
	switch strings.TrimSpace(mode) {
	case "", FollowUpContinue:
		return FollowUpContinue, nil
	case FollowUpSkip, FollowUpFresh:
		return strings.TrimSpace(mode), nil
	}
	return "", fmt.Errorf("followUp must be follow-up, skip or fresh")
}

// feedbackLimit is how much of a pull request's feedback goes to the agent.
const feedbackLimit = 12000

type pullRequestState struct {
	Open     bool
	Title    string
	URL      string
	Feedback string
}

// pullRequestFeedback reads whether a pull request is open, and its reviews,
// comments and CI results as text for the agent.
func pullRequestFeedback(ctx context.Context, host forge.Host, repo forge.Repository, repoURL, prURL string) (pullRequestState, error) {
	number, err := forge.PullRequestNumber(prURL)
	if err != nil {
		return pullRequestState{}, err
	}
	if !forge.OnHost(host, prURL, repoURL) {
		return pullRequestState{}, fmt.Errorf("%s is not on %s", prURL, host.WebURL())
	}
	pull, err := host.PullRequest(ctx, repo, number)
	if err != nil {
		return pullRequestState{}, err
	}
	state := pullRequestState{Open: pull.State == "open", Title: pull.Title, URL: pull.URL}
	if !state.Open {
		return state, nil
	}
	var b strings.Builder
	if checks, err := host.Checks(ctx, repo, pull); err == nil && checks.State != "" {
		fmt.Fprintf(&b, "CI result: %s\n", checks.State)
		for _, check := range checks.Details {
			if check.Status != "success" {
				fmt.Fprintf(&b, "- %s: %s %s\n", check.Name, check.Status, check.Description)
			}
		}
	}
	comments, err := host.Comments(ctx, repo, number, true)
	if err != nil {
		fmt.Fprintf(&b, "\n%s\n", commentsWarning(comments, err))
	}
	head := b.String()
	if len(head) > feedbackLimit/3 {
		head = strings.ToValidUTF8(head[:feedbackLimit/3], "") + "\n[…]\n"
	}
	b.Reset()
	// By time, as the newest are kept when it gets too long.
	sort.SliceStable(comments, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339, comments[i].CreatedAt)
		b, _ := time.Parse(time.RFC3339, comments[j].CreatedAt)
		return a.Before(b)
	})
	for _, item := range comments {
		if strings.TrimSpace(item.Body) == "" {
			continue
		}
		if item.State != "" {
			fmt.Fprintf(&b, "\nReview by %s (%s):\n%s\n", item.Author, item.State, strings.TrimSpace(item.Body))
			continue
		}
		where := ""
		if item.Path != "" {
			where = " on " + item.Path
		}
		fmt.Fprintf(&b, "\nComment by %s%s:\n%s\n", item.Author, where, strings.TrimSpace(item.Body))
	}
	discussion := b.String()
	if cut := len(head) + len(discussion) - feedbackLimit; cut > 0 {
		discussion = "\n[…older feedback on the pull request]\n" + strings.ToValidUTF8(discussion[cut:], "")
	}
	state.Feedback = head + discussion
	return state, nil
}

// commentsWarning says that comments are missing, given what Host.Comments
// returned with an error.
func commentsWarning(comments []forge.Comment, err error) string {
	what := "The comments could not be read"
	if len(comments) > 0 {
		what = "Some comments could not be read"
	}
	return what + ": " + oneLine(err.Error(), 300)
}

func followUpPrompt(original string, state pullRequestState, branch string) string {
	feedback := strings.TrimSpace(state.Feedback)
	if feedback == "" {
		feedback = "No review comments or CI failures were found."
	}
	return fmt.Sprintf(`This is a scheduled follow-up. A previous run of this schedule opened a pull request that is still open:
%s (%s), branch %s. You are on that branch with its earlier commits.

First address the feedback below: fix failing checks and act on review comments. Then do the scheduled work again if anything new is needed. Your changes are pushed to the same pull request.

Feedback on the pull request:
%s

The scheduled instruction:
%s`, state.Title, state.URL, branch, feedback, original)
}

// prepareScheduledRun decides how a schedule's run starts, based on the
// previous run's pull request. skip reports that the run should not start.
func (s *Server) prepareScheduledRun(ctx context.Context, schedule *Schedule, req CreateTaskRequest, lastTask *Task) (CreateTaskRequest, string, bool) {
	mode, _ := normalizeFollowUp(schedule.FollowUp)
	if mode == FollowUpFresh || lastTask == nil || lastTask.PullRequestURL == "" || lastTask.Branch == "" {
		return req, "", false
	}
	host, repo, err := s.gitHost(ctx, schedule.OwnerID, "", req.RepositoryURL)
	if err != nil {
		s.logger.Warn("schedule follow-up: no git host access; starting fresh", "schedule_id", schedule.ID, "error", err)
		return req, "", false
	}
	state, err := pullRequestFeedback(ctx, host, repo, req.RepositoryURL, lastTask.PullRequestURL)
	if err != nil {
		s.logger.Warn("schedule follow-up: could not read the pull request; starting fresh", "schedule_id", schedule.ID, "error", err)
		return req, "", false
	}
	if !state.Open {
		return req, "", false
	}
	if mode == FollowUpSkip {
		return req, "", true
	}
	if req.PullRequest == 0 {
		req.ContinueBranch = lastTask.Branch
		req.PullRequestURL = lastTask.PullRequestURL
	} // else onPullRequest fills them in from the pull request it names
	req.CreatePR = true
	req.Task = followUpPrompt(req.Task, state, lastTask.Branch)
	return req, lastTask.ID, false
}
