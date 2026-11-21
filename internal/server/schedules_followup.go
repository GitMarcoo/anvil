package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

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

type pullRequestState struct {
	Open     bool
	Title    string
	URL      string
	Feedback string
}

// apiClient is the Forgejo API surface follow-ups need.
type apiClient interface {
	API(ctx context.Context, method, endpointPath string, body any, out any) error
}

// followUpClient returns a Forgejo/Gitea client acting for the schedule's
// owner: their own connection, or the server's token for administrators.
func (s *Server) followUpClient(ctx context.Context, ownerID, repoURL string) (apiClient, error) {
	if connection, err := s.gitConnectionFor(ctx, ownerID, "", repoURL); err == nil && connection != nil {
		return s.forgeClient(ctx, connection)
	}
	if s.mustUseOwnGit(ctx, ownerID) {
		return nil, fmt.Errorf("no git host connection for this repository")
	}
	return forge.NewForgejo(os.Getenv("ANVIL_FORGEJO_URL"), os.Getenv("ANVIL_FORGEJO_TOKEN"), nil)
}

// pullRequestNumber parses ".../owner/repo/pulls/7".
func pullRequestNumber(raw string) (owner, repo string, number int64, err error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", "", 0, err
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 4 || parts[len(parts)-2] != "pulls" {
		return "", "", 0, fmt.Errorf("not a pull request URL: %s", raw)
	}
	number, err = strconv.ParseInt(parts[len(parts)-1], 10, 64)
	if err != nil {
		return "", "", 0, err
	}
	return parts[len(parts)-4], parts[len(parts)-3], number, nil
}

// pullRequestFeedback reads whether a pull request is open, and its reviews,
// comments and CI results as text for the agent.
func pullRequestFeedback(ctx context.Context, client apiClient, prURL string) (pullRequestState, error) {
	owner, repo, number, err := pullRequestNumber(prURL)
	if err != nil {
		return pullRequestState{}, err
	}
	base := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	var pull struct {
		Title  string `json:"title"`
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		URL    string `json:"html_url"`
		Head   struct {
			Sha string `json:"sha"`
		} `json:"head"`
	}
	if err := client.API(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d", base, number), nil, &pull); err != nil {
		return pullRequestState{}, err
	}
	state := pullRequestState{Open: pull.State == "open" && !pull.Merged, Title: pull.Title, URL: pull.URL}
	if !state.Open {
		return state, nil
	}
	var b strings.Builder
	var status struct {
		State    string `json:"state"`
		Statuses []struct {
			Context     string `json:"context"`
			Status      string `json:"status"`
			Description string `json:"description"`
		} `json:"statuses"`
	}
	if pull.Head.Sha != "" && client.API(ctx, http.MethodGet, base+"/commits/"+url.PathEscape(pull.Head.Sha)+"/status", nil, &status) == nil && status.State != "" {
		fmt.Fprintf(&b, "CI result: %s\n", status.State)
		for _, check := range status.Statuses {
			if check.Status != "success" {
				fmt.Fprintf(&b, "- %s: %s %s\n", check.Context, check.Status, check.Description)
			}
		}
	}
	type comment struct {
		Body  string `json:"body"`
		Path  string `json:"path"`
		State string `json:"state"`
		User  struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	var reviews, comments []comment
	_ = client.API(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d/reviews", base, number), nil, &reviews)
	_ = client.API(ctx, http.MethodGet, fmt.Sprintf("%s/issues/%d/comments", base, number), nil, &comments)
	for _, review := range reviews {
		if strings.TrimSpace(review.Body) != "" {
			fmt.Fprintf(&b, "\nReview by %s (%s):\n%s\n", review.User.Login, review.State, strings.TrimSpace(review.Body))
		}
	}
	for _, item := range comments {
		if strings.TrimSpace(item.Body) != "" {
			where := ""
			if item.Path != "" {
				where = " on " + item.Path
			}
			fmt.Fprintf(&b, "\nComment by %s%s:\n%s\n", item.User.Login, where, strings.TrimSpace(item.Body))
		}
	}
	state.Feedback = b.String()
	if len(state.Feedback) > 12000 {
		state.Feedback = state.Feedback[:12000] + "\n[…more feedback on the pull request]"
	}
	return state, nil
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
	client, err := s.followUpClient(ctx, schedule.OwnerID, req.RepositoryURL)
	if err != nil {
		s.logger.Warn("schedule follow-up: no forge access; starting fresh", "schedule_id", schedule.ID, "error", err)
		return req, "", false
	}
	state, err := pullRequestFeedback(ctx, client, lastTask.PullRequestURL)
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
	req.ContinueBranch = lastTask.Branch
	req.PullRequestURL = lastTask.PullRequestURL
	req.CreatePR = true
	req.Task = followUpPrompt(req.Task, state, lastTask.Branch)
	return req, lastTask.ID, false
}
