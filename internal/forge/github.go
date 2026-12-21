package forge

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// githubHost is Host for github.com and GitHub Enterprise Server.
type githubHost struct{ rest *restClient }

func (h *githubHost) Provider() string { return "github" }
func (h *githubHost) WebURL() string   { return h.rest.web }

func (h *githubHost) repoPath(repo Repository, rest string) string {
	return "/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name) + rest
}

func (h *githubHost) AuthenticatedUser(ctx context.Context) (User, error) {
	var user struct {
		Login string `json:"login"`
	}
	if err := h.rest.call(ctx, http.MethodGet, "/user", nil, &user); err != nil {
		return User{}, err
	}
	return User{Username: user.Login}, nil
}

func (h *githubHost) DefaultBranch(ctx context.Context, repo Repository) (string, error) {
	var info struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, ""), nil, &info)
	return info.DefaultBranch, err
}

func (h *githubHost) PullRequest(ctx context.Context, repo Repository, number int64) (PullRequestInfo, error) {
	var pull forgejoPull
	if err := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/pulls/%d", number)), nil, &pull); err != nil {
		return PullRequestInfo{}, err
	}
	return pull.info(), nil
}

func (h *githubHost) OpenPullRequests(ctx context.Context, repo Repository) ([]PullRequestInfo, error) {
	var pulls []forgejoPull
	if err := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, "/pulls?state=open&sort=created&direction=desc&per_page=50"), nil, &pulls); err != nil {
		return nil, err
	}
	return pullInfos(pulls), nil
}

func (h *githubHost) OpenPullRequest(ctx context.Context, req CreatePullRequestRequest, reviewers []string) (PullRequest, error) {
	user, err := h.AuthenticatedUser(ctx)
	if err != nil {
		return PullRequest{}, fmt.Errorf("get pull request assignee: %w", err)
	}
	var created forgejoPull
	body := map[string]string{"title": req.Title, "body": req.Body, "head": req.HeadBranch, "base": req.BaseBranch}
	if err := h.rest.call(ctx, http.MethodPost, h.repoPath(req.Repository, "/pulls"), body, &created); err != nil {
		return PullRequest{}, err
	}
	pr := PullRequest{Index: created.Number, URL: created.URL}
	if err := h.rest.call(ctx, http.MethodPost, h.repoPath(req.Repository, fmt.Sprintf("/issues/%d/assignees", pr.Index)), map[string][]string{"assignees": {user.Username}}, nil); err != nil {
		return pr, fmt.Errorf("assign the pull request: %w", err)
	}
	if others := reviewersOtherThan(reviewers, user.Username); len(others) > 0 {
		if err := h.rest.call(ctx, http.MethodPost, h.repoPath(req.Repository, fmt.Sprintf("/pulls/%d/requested_reviewers", pr.Index)), map[string][]string{"reviewers": others}, nil); err != nil {
			return pr, fmt.Errorf("request reviewers: %w", err)
		}
	}
	return pr, nil
}

// Checks combines commit statuses and check runs (GitHub Actions report the
// latter).
func (h *githubHost) Checks(ctx context.Context, repo Repository, pull PullRequestInfo) (Checks, error) {
	checks := Checks{Details: []Check{}}
	if pull.HeadSHA == "" {
		return checks, nil
	}
	sha := url.PathEscape(pull.HeadSHA)
	var status struct {
		Statuses []struct {
			Context     string `json:"context"`
			State       string `json:"state"`
			Description string `json:"description"`
			TargetURL   string `json:"target_url"`
		} `json:"statuses"`
	}
	statusErr := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, "/commits/"+sha+"/status"), nil, &status)
	for _, item := range status.Statuses {
		checks.Details = append(checks.Details, Check{Name: item.Context, Status: item.State, Description: item.Description, URL: item.TargetURL})
	}
	var runs struct {
		CheckRuns []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			URL        string `json:"html_url"`
			Output     struct {
				Title string `json:"title"`
			} `json:"output"`
		} `json:"check_runs"`
	}
	runsErr := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, "/commits/"+sha+"/check-runs?per_page=100"), nil, &runs)
	for _, run := range runs.CheckRuns {
		state := "pending"
		if run.Status == "completed" {
			switch run.Conclusion {
			case "success", "neutral", "skipped":
				state = "success"
			default:
				state = "failure"
			}
		}
		checks.Details = append(checks.Details, Check{Name: run.Name, Status: state, Description: run.Output.Title, URL: run.URL})
	}
	checks.State = checksState(checks.Details)
	if statusErr != nil && runsErr != nil {
		return checks, statusErr
	}
	return checks, nil
}

func (h *githubHost) Comments(ctx context.Context, repo Repository, number int64, pullRequest bool) ([]Comment, error) {
	var comments []giteaComment
	if err := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/issues/%d/comments?per_page=100", number)), nil, &comments); err != nil {
		return nil, err
	}
	out := []Comment{}
	for _, comment := range comments {
		out = append(out, comment.comment())
	}
	if pullRequest {
		var reviews, lines []giteaComment
		_ = h.rest.call(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/pulls/%d/reviews?per_page=100", number)), nil, &reviews)
		_ = h.rest.call(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/pulls/%d/comments?per_page=100", number)), nil, &lines)
		for _, review := range reviews {
			if strings.TrimSpace(review.Body) != "" || review.State != "COMMENTED" {
				out = append(out, review.comment())
			}
		}
		for _, line := range lines {
			out = append(out, line.comment())
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	}
	return out, nil
}

func (h *githubHost) AddComment(ctx context.Context, repo Repository, number int64, _ bool, body string) (Comment, error) {
	var created giteaComment
	err := h.rest.call(ctx, http.MethodPost, h.repoPath(repo, fmt.Sprintf("/issues/%d/comments", number)), map[string]string{"body": body}, &created)
	return created.comment(), err
}

func (h *githubHost) EditComment(ctx context.Context, repo Repository, _ int64, _ bool, id int64, body string) error {
	return h.rest.call(ctx, http.MethodPatch, h.repoPath(repo, "/issues/comments/"+strconv.FormatInt(id, 10)), map[string]string{"body": body}, nil)
}

func (h *githubHost) AddLineComments(ctx context.Context, repo Repository, number int64, commit, _ string, comments []LineComment) ([]int, error) {
	return placeEach(comments, func(comment LineComment) error {
		return h.rest.call(ctx, http.MethodPost, h.repoPath(repo, fmt.Sprintf("/pulls/%d/comments", number)), map[string]any{
			"body": comment.Body, "commit_id": commit, "path": comment.Path, "line": comment.Line, "side": "RIGHT",
		}, nil)
	})
}

func (h *githubHost) Issues(ctx context.Context, repo Repository, state string) ([]Issue, error) {
	var issues []giteaIssue
	if err := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, "/issues?per_page=50&state="+issueState(state)), nil, &issues); err != nil {
		return nil, err
	}
	out := []Issue{}
	for _, issue := range issues {
		if issue.PullRequest == nil { // GitHub lists pull requests as issues too
			out = append(out, issue.issue())
		}
	}
	return out, nil
}

func (h *githubHost) Issue(ctx context.Context, repo Repository, number int64) (Issue, error) {
	var issue giteaIssue
	err := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/issues/%d", number)), nil, &issue)
	return issue.issue(), err
}

func (h *githubHost) Merge(ctx context.Context, repo Repository, number int64, method string) error {
	if method != "rebase" && method != "squash" {
		method = "merge"
	}
	return h.rest.call(ctx, http.MethodPut, h.repoPath(repo, fmt.Sprintf("/pulls/%d/merge", number)), map[string]string{"merge_method": method}, nil)
}

func (h *githubHost) ReadFile(ctx context.Context, repo Repository, path, ref string) ([]byte, error) {
	var file struct {
		Content string `json:"content"`
	}
	if err := h.rest.call(ctx, http.MethodGet, h.repoPath(repo, "/contents/"+escapeSegments(path)+"?ref="+url.QueryEscape(ref)), nil, &file); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
}

func (h *githubHost) CreateWebhook(ctx context.Context, repo Repository, target, secret string) (int64, error) {
	hook := map[string]any{
		"name":   "web",
		"active": true,
		"events": []string{"pull_request"},
		"config": map[string]string{"url": target, "content_type": "json", "secret": secret, "insecure_ssl": "0"},
	}
	var created struct {
		ID int64 `json:"id"`
	}
	err := h.rest.call(ctx, http.MethodPost, h.repoPath(repo, "/hooks"), hook, &created)
	return created.ID, err
}

func (h *githubHost) DeleteWebhook(ctx context.Context, repo Repository, id int64) error {
	return h.rest.call(ctx, http.MethodDelete, h.repoPath(repo, "/hooks/"+strconv.FormatInt(id, 10)), nil, nil)
}
