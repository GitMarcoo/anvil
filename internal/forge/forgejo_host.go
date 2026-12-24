package forge

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// forgejoHost is Host for Forgejo and Gitea.
type forgejoHost struct {
	client   *ForgejoClient
	provider string
	web      string
}

func (h *forgejoHost) Provider() string { return h.provider }
func (h *forgejoHost) WebURL() string   { return h.web }

func (h *forgejoHost) repoPath(repo Repository, rest string) string {
	return "/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name) + rest
}

func (h *forgejoHost) AuthenticatedUser(ctx context.Context) (User, error) {
	return h.client.AuthenticatedUser(ctx)
}

func (h *forgejoHost) DefaultBranch(ctx context.Context, repo Repository) (string, error) {
	var info struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := h.client.API(ctx, http.MethodGet, h.repoPath(repo, ""), nil, &info)
	return info.DefaultBranch, err
}

type forgejoPull struct {
	Number    int64  `json:"number"`
	Title     string `json:"title"`
	URL       string `json:"html_url"`
	State     string `json:"state"`
	Draft     bool   `json:"draft"`
	Merged    bool   `json:"merged"`
	Mergeable bool   `json:"mergeable"`
	Head      struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// info is shared with GitHub, whose pull requests look the same.
func (p forgejoPull) info() PullRequestInfo {
	state := "closed"
	switch {
	case p.Merged:
		state = "merged"
	case p.State == "open":
		state = "open"
	}
	fork := p.Head.Repo == nil || (p.Base.Repo != nil && !strings.EqualFold(p.Head.Repo.FullName, p.Base.Repo.FullName))
	return PullRequestInfo{Number: p.Number, Title: p.Title, URL: p.URL, State: state, Draft: p.Draft, Mergeable: p.Mergeable,
		HeadBranch: p.Head.Ref, HeadSHA: p.Head.SHA, BaseBranch: p.Base.Ref, FromFork: fork}
}

func (h *forgejoHost) PullRequest(ctx context.Context, repo Repository, number int64) (PullRequestInfo, error) {
	var pull forgejoPull
	if err := h.client.API(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/pulls/%d", number)), nil, &pull); err != nil {
		return PullRequestInfo{}, err
	}
	return pull.info(), nil
}

func (h *forgejoHost) OpenPullRequests(ctx context.Context, repo Repository) ([]PullRequestInfo, error) {
	var pulls []forgejoPull
	if err := h.client.API(ctx, http.MethodGet, h.repoPath(repo, "/pulls?state=open&sort=newest&limit=50"), nil, &pulls); err != nil {
		return nil, err
	}
	return pullInfos(pulls), nil
}

func pullInfos(pulls []forgejoPull) []PullRequestInfo {
	out := []PullRequestInfo{}
	for _, pull := range pulls {
		out = append(out, pull.info())
	}
	return out
}

func (h *forgejoHost) OpenPullRequest(ctx context.Context, req CreatePullRequestRequest, reviewers []string) (PullRequest, error) {
	user, err := h.client.AuthenticatedUser(ctx)
	if err != nil {
		return PullRequest{}, fmt.Errorf("get pull request assignee: %w", err)
	}
	req.Assignees = []string{user.Username}
	pr, err := h.client.CreatePullRequest(ctx, req)
	if err != nil {
		return PullRequest{}, err
	}
	err = h.client.RequestReviewers(ctx, RequestReviewersRequest{Repository: req.Repository, PRIndex: pr.Index, Reviewers: reviewersOtherThan(reviewers, user.Username)})
	return pr, err
}

func (h *forgejoHost) Checks(ctx context.Context, repo Repository, pull PullRequestInfo) (Checks, error) {
	var status struct {
		State    string `json:"state"`
		Statuses []struct {
			Context     string `json:"context"`
			Status      string `json:"status"`
			Description string `json:"description"`
			TargetURL   string `json:"target_url"`
		} `json:"statuses"`
	}
	if pull.HeadSHA == "" {
		return Checks{Details: []Check{}}, nil
	}
	if err := h.client.API(ctx, http.MethodGet, h.repoPath(repo, "/commits/"+url.PathEscape(pull.HeadSHA)+"/status"), nil, &status); err != nil {
		return Checks{Details: []Check{}}, err
	}
	checks := Checks{State: status.State, Details: []Check{}}
	for _, item := range status.Statuses {
		checks.Details = append(checks.Details, Check{Name: item.Context, Status: item.Status, Description: item.Description, URL: item.TargetURL})
	}
	return checks, nil
}

// giteaComment is a Forgejo or GitHub comment or review.
type giteaComment struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	Submitted string `json:"submitted_at"`
	State     string `json:"state"`
	Path      string `json:"path"`
	URL       string `json:"html_url"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (c giteaComment) comment() Comment {
	return Comment{ID: c.ID, Author: c.User.Login, Body: c.Body, CreatedAt: firstNonEmpty(c.CreatedAt, c.Submitted), State: c.State, Path: c.Path, URL: c.URL}
}

func (h *forgejoHost) Comments(ctx context.Context, repo Repository, number int64, pullRequest bool) ([]Comment, error) {
	// This list has no pages; the reviews do.
	var comments []giteaComment
	err := h.client.API(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/issues/%d/comments", number)), nil, &comments)
	out := []Comment{}
	if pullRequest {
		// Until an empty page: a server can cap pages below the limit asked for.
		reviews, reviewsErr := commentPages(1, func(page int, out *[]giteaComment) error {
			return h.client.API(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/pulls/%d/reviews?limit=50&page=%d", number, page)), nil, out)
		})
		if reviewsErr != nil {
			err = errors.Join(err, fmt.Errorf("reviews: %w", reviewsErr))
		}
		for _, review := range reviews {
			out = append(out, review.comment())
		}
	}
	for _, comment := range comments {
		out = append(out, comment.comment())
	}
	return out, err
}

func (h *forgejoHost) AddComment(ctx context.Context, repo Repository, number int64, _ bool, body string) (Comment, error) {
	var created giteaComment
	err := h.client.API(ctx, http.MethodPost, h.repoPath(repo, fmt.Sprintf("/issues/%d/comments", number)), map[string]string{"body": body}, &created)
	return created.comment(), err
}

func (h *forgejoHost) EditComment(ctx context.Context, repo Repository, _ int64, _ bool, id int64, body string) error {
	return h.client.API(ctx, http.MethodPatch, h.repoPath(repo, "/issues/comments/"+strconv.FormatInt(id, 10)), map[string]string{"body": body}, nil)
}

// AddLineComments posts one review holding all comments.
func (h *forgejoHost) AddLineComments(ctx context.Context, repo Repository, number int64, commit, summary string, comments []LineComment) ([]PlacedComment, error) {
	type lineComment struct {
		Path string `json:"path"`
		Line int    `json:"new_position"`
		Body string `json:"body"`
	}
	review := struct {
		Event    string        `json:"event"`
		CommitID string        `json:"commit_id,omitempty"`
		Body     string        `json:"body"`
		Comments []lineComment `json:"comments"`
	}{Event: "COMMENT", CommitID: commit, Body: summary}
	placed := []PlacedComment{}
	for i, comment := range comments {
		review.Comments = append(review.Comments, lineComment(comment))
		placed = append(placed, PlacedComment{Index: i})
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := h.client.API(ctx, http.MethodPost, h.repoPath(repo, fmt.Sprintf("/pulls/%d/reviews", number)), review, &created); err != nil {
		return nil, err
	}
	// The answer doesn't have the comments' ids. Without them they are posted
	// all the same, but can't be updated later.
	var posted []struct {
		ID   int64  `json:"id"`
		Path string `json:"path"`
		Body string `json:"body"`
	}
	_ = h.client.API(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/pulls/%d/reviews/%d/comments", number, created.ID)), nil, &posted)
	for i := range placed {
		for _, comment := range posted {
			if comment.Path == comments[i].Path && strings.TrimSpace(comment.Body) == strings.TrimSpace(comments[i].Body) {
				placed[i].ID = strconv.FormatInt(comment.ID, 10)
			}
		}
	}
	return placed, nil
}

func (h *forgejoHost) ResolveLineComment(ctx context.Context, repo Repository, number int64, id, body string) error {
	comment, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return fmt.Errorf("comment id %q: %w", id, err)
	}
	return h.EditComment(ctx, repo, number, true, comment, body)
}

type giteaIssue struct {
	Number int64  `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Body   string `json:"body"`
	URL    string `json:"html_url"`
	// PullRequest is set on GitHub issues that are pull requests.
	PullRequest *struct{} `json:"pull_request"`
}

func (i giteaIssue) issue() Issue {
	return Issue{Number: i.Number, Title: i.Title, State: i.State, Body: i.Body, URL: i.URL}
}

func (h *forgejoHost) Issues(ctx context.Context, repo Repository, state string) ([]Issue, error) {
	var issues []giteaIssue
	if err := h.client.API(ctx, http.MethodGet, h.repoPath(repo, "/issues?type=issues&limit=50&state="+issueState(state)), nil, &issues); err != nil {
		return nil, err
	}
	out := []Issue{}
	for _, issue := range issues {
		out = append(out, issue.issue())
	}
	return out, nil
}

func issueState(state string) string {
	if state != "closed" && state != "all" {
		return "open"
	}
	return state
}

func (h *forgejoHost) Issue(ctx context.Context, repo Repository, number int64) (Issue, error) {
	var issue giteaIssue
	err := h.client.API(ctx, http.MethodGet, h.repoPath(repo, fmt.Sprintf("/issues/%d", number)), nil, &issue)
	return issue.issue(), err
}

func (h *forgejoHost) Merge(ctx context.Context, repo Repository, number int64, method string) error {
	if method != "rebase" && method != "squash" {
		method = "merge"
	}
	return h.client.API(ctx, http.MethodPost, h.repoPath(repo, fmt.Sprintf("/pulls/%d/merge", number)), map[string]string{"Do": method}, nil)
}

func (h *forgejoHost) ReadFile(ctx context.Context, repo Repository, path, ref string) ([]byte, error) {
	var file struct {
		Content string `json:"content"`
	}
	if err := h.client.API(ctx, http.MethodGet, h.repoPath(repo, "/contents/"+escapeSegments(path)+"?ref="+url.QueryEscape(ref)), nil, &file); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
}

func (h *forgejoHost) CreateWebhook(ctx context.Context, repo Repository, target, secret string) (int64, error) {
	hook := map[string]any{
		"type":   "forgejo",
		"active": true,
		"events": []string{"pull_request"},
		"config": map[string]string{"url": target, "content_type": "json", "secret": secret},
	}
	var created struct {
		ID int64 `json:"id"`
	}
	err := h.client.API(ctx, http.MethodPost, h.repoPath(repo, "/hooks"), hook, &created)
	if err != nil {
		hook["type"] = "gitea" // Gitea, and Forgejo before 1.21
		if h.client.API(ctx, http.MethodPost, h.repoPath(repo, "/hooks"), hook, &created) == nil {
			err = nil
		}
	}
	return created.ID, err
}

func (h *forgejoHost) DeleteWebhook(ctx context.Context, repo Repository, id int64) error {
	return h.client.API(ctx, http.MethodDelete, h.repoPath(repo, "/hooks/"+strconv.FormatInt(id, 10)), nil, nil)
}
