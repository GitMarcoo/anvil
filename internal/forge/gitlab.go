package forge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// gitlabHost is Host for gitlab.com and self-managed GitLab. GitLab calls
// pull requests merge requests and numbers them per project (iid); comments
// are notes.
type gitlabHost struct{ rest *restClient }

func (h *gitlabHost) Provider() string { return "gitlab" }
func (h *gitlabHost) WebURL() string   { return h.rest.web }

// project is the API path of a project; its full path is one URL-encoded
// segment.
func (h *gitlabHost) project(repo Repository, rest string) string {
	return "/projects/" + strings.ReplaceAll(url.PathEscape(repo.FullPath()), "/", "%2F") + rest
}

type gitlabUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

func (h *gitlabHost) user(ctx context.Context) (gitlabUser, error) {
	var user gitlabUser
	err := h.rest.call(ctx, http.MethodGet, "/user", nil, &user)
	return user, err
}

func (h *gitlabHost) AuthenticatedUser(ctx context.Context) (User, error) {
	user, err := h.user(ctx)
	return User{Username: user.Username}, err
}

func (h *gitlabHost) DefaultBranch(ctx context.Context, repo Repository) (string, error) {
	var info struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := h.rest.call(ctx, http.MethodGet, h.project(repo, ""), nil, &info)
	return info.DefaultBranch, err
}

type gitlabMergeRequest struct {
	IID                 int64  `json:"iid"`
	Title               string `json:"title"`
	URL                 string `json:"web_url"`
	State               string `json:"state"`
	Draft               bool   `json:"draft"`
	WorkInProgress      bool   `json:"work_in_progress"`
	SourceBranch        string `json:"source_branch"`
	TargetBranch        string `json:"target_branch"`
	SHA                 string `json:"sha"`
	SourceProjectID     int64  `json:"source_project_id"`
	TargetProjectID     int64  `json:"target_project_id"`
	MergeStatus         string `json:"merge_status"`
	DetailedMergeStatus string `json:"detailed_merge_status"`
	HasConflicts        bool   `json:"has_conflicts"`
	HeadPipeline        *struct {
		Status string `json:"status"`
		URL    string `json:"web_url"`
	} `json:"head_pipeline"`
}

func (h *gitlabHost) PullRequest(ctx context.Context, repo Repository, number int64) (PullRequestInfo, error) {
	var mr gitlabMergeRequest
	if err := h.rest.call(ctx, http.MethodGet, h.project(repo, fmt.Sprintf("/merge_requests/%d", number)), nil, &mr); err != nil {
		return PullRequestInfo{}, err
	}
	return mr.info(), nil
}

// OpenPullRequests lists open merge requests. GitLab's list leaves out the
// head pipeline: read one with PullRequest for its checks.
func (h *gitlabHost) OpenPullRequests(ctx context.Context, repo Repository) ([]PullRequestInfo, error) {
	var mrs []gitlabMergeRequest
	if err := h.rest.call(ctx, http.MethodGet, h.project(repo, "/merge_requests?state=opened&order_by=created_at&sort=desc&per_page=50"), nil, &mrs); err != nil {
		return nil, err
	}
	out := []PullRequestInfo{}
	for _, mr := range mrs {
		out = append(out, mr.info())
	}
	return out, nil
}

func (mr gitlabMergeRequest) info() PullRequestInfo {
	state := map[string]string{"opened": "open", "merged": "merged"}[mr.State]
	if state == "" {
		state = "closed" // closed, locked
	}
	info := PullRequestInfo{Number: mr.IID, Title: mr.Title, URL: mr.URL, State: state, Draft: mr.Draft || mr.WorkInProgress,
		Mergeable:  !mr.HasConflicts && (mr.DetailedMergeStatus == "mergeable" || mr.MergeStatus == "can_be_merged"),
		HeadBranch: mr.SourceBranch, HeadSHA: mr.SHA, BaseBranch: mr.TargetBranch, FromFork: mr.SourceProjectID != mr.TargetProjectID}
	if mr.HeadPipeline != nil {
		info.pipeline = &Check{Name: "pipeline", Status: gitlabCheckStatus(mr.HeadPipeline.Status), Description: mr.HeadPipeline.Status, URL: mr.HeadPipeline.URL}
	}
	return info
}

func gitlabCheckStatus(status string) string {
	switch status {
	case "success", "skipped", "manual":
		return "success"
	case "failed", "canceled", "canceling":
		return "failure"
	}
	return "pending" // created, waiting_for_resource, preparing, pending, running, scheduled
}

func (h *gitlabHost) OpenPullRequest(ctx context.Context, req CreatePullRequestRequest, reviewers []string) (PullRequest, error) {
	user, err := h.user(ctx)
	if err != nil {
		return PullRequest{}, fmt.Errorf("get merge request assignee: %w", err)
	}
	body := map[string]any{"source_branch": req.HeadBranch, "target_branch": req.BaseBranch, "title": req.Title, "description": req.Body, "assignee_id": user.ID}
	var ids []int64
	for _, name := range reviewersOtherThan(reviewers, user.Username) {
		var found []gitlabUser
		if err := h.rest.call(ctx, http.MethodGet, "/users?username="+url.QueryEscape(name), nil, &found); err != nil || len(found) == 0 {
			return PullRequest{}, fmt.Errorf("find reviewer %q on GitLab", name)
		}
		ids = append(ids, found[0].ID)
	}
	if len(ids) > 0 {
		body["reviewer_ids"] = ids
	}
	var created gitlabMergeRequest
	if err := h.rest.call(ctx, http.MethodPost, h.project(req.Repository, "/merge_requests"), body, &created); err != nil {
		return PullRequest{}, err
	}
	return PullRequest{Index: created.IID, URL: created.URL}, nil
}

// Checks reads the merge request's head pipeline, or else the commit's
// statuses.
func (h *gitlabHost) Checks(ctx context.Context, repo Repository, pull PullRequestInfo) (Checks, error) {
	checks := Checks{Details: []Check{}}
	if pull.pipeline != nil {
		checks.Details = append(checks.Details, *pull.pipeline)
	} else if pull.HeadSHA != "" {
		var statuses []struct {
			Name        string `json:"name"`
			Status      string `json:"status"`
			Description string `json:"description"`
			TargetURL   string `json:"target_url"`
		}
		if err := h.rest.call(ctx, http.MethodGet, h.project(repo, "/repository/commits/"+url.PathEscape(pull.HeadSHA)+"/statuses"), nil, &statuses); err != nil {
			return checks, err
		}
		for _, status := range statuses {
			checks.Details = append(checks.Details, Check{Name: status.Name, Status: gitlabCheckStatus(status.Status), Description: status.Description, URL: status.TargetURL})
		}
	}
	checks.State = checksState(checks.Details)
	return checks, nil
}

func (h *gitlabHost) notes(repo Repository, number int64, pullRequest bool) string {
	kind := "issues"
	if pullRequest {
		kind = "merge_requests"
	}
	return h.project(repo, fmt.Sprintf("/%s/%d/notes", kind, number))
}

type gitlabNote struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	System    bool   `json:"system"`
	Author    struct {
		Username string `json:"username"`
	} `json:"author"`
	Position *struct {
		NewPath string `json:"new_path"`
	} `json:"position"`
}

func (h *gitlabHost) Comments(ctx context.Context, repo Repository, number int64, pullRequest bool) ([]Comment, error) {
	// Newest first, so a cut-off list misses the oldest.
	notes, err := commentPages(100, func(page int, out *[]gitlabNote) error {
		return h.rest.call(ctx, http.MethodGet, h.notes(repo, number, pullRequest)+fmt.Sprintf("?sort=desc&order_by=created_at&per_page=100&page=%d", page), nil, out)
	})
	slices.Reverse(notes)
	out := []Comment{}
	for _, note := range notes {
		if note.System { // "added 2 commits", "changed the description", …
			continue
		}
		comment := Comment{ID: note.ID, Author: note.Author.Username, Body: note.Body, CreatedAt: note.CreatedAt}
		if note.Position != nil {
			comment.Path = note.Position.NewPath
		}
		out = append(out, comment)
	}
	return out, err
}

func (h *gitlabHost) AddComment(ctx context.Context, repo Repository, number int64, pullRequest bool, body string) (Comment, error) {
	var note gitlabNote
	if err := h.rest.call(ctx, http.MethodPost, h.notes(repo, number, pullRequest), map[string]string{"body": body}, &note); err != nil {
		return Comment{}, err
	}
	return Comment{ID: note.ID, Author: note.Author.Username, Body: note.Body, CreatedAt: note.CreatedAt}, nil
}

func (h *gitlabHost) EditComment(ctx context.Context, repo Repository, number int64, pullRequest bool, id int64, body string) error {
	return h.rest.call(ctx, http.MethodPut, h.notes(repo, number, pullRequest)+"/"+strconv.FormatInt(id, 10), map[string]string{"body": body}, nil)
}

func (h *gitlabHost) AddLineComments(ctx context.Context, repo Repository, number int64, commit, _ string, comments []LineComment) ([]PlacedComment, error) {
	var mr struct {
		DiffRefs struct {
			Base  string `json:"base_sha"`
			Start string `json:"start_sha"`
			Head  string `json:"head_sha"`
		} `json:"diff_refs"`
	}
	path := h.project(repo, fmt.Sprintf("/merge_requests/%d", number))
	if err := h.rest.call(ctx, http.MethodGet, path, nil, &mr); err != nil {
		return nil, err
	}
	if commit != "" && mr.DiffRefs.Head != commit {
		return nil, errors.New("the merge request has newer commits than the reviewed one")
	}
	return placeEach(comments, func(comment LineComment) (string, error) {
		var discussion struct {
			ID string `json:"id"`
		}
		err := h.rest.call(ctx, http.MethodPost, path+"/discussions", map[string]any{
			"body": comment.Body,
			"position": map[string]any{
				"position_type": "text", "base_sha": mr.DiffRefs.Base, "start_sha": mr.DiffRefs.Start, "head_sha": mr.DiffRefs.Head,
				"old_path": comment.Path, "new_path": comment.Path, "new_line": comment.Line,
			},
		}, &discussion)
		return discussion.ID, err
	})
}

func (h *gitlabHost) ResolveLineComment(ctx context.Context, repo Repository, number int64, id, _ string) error {
	return h.rest.call(ctx, http.MethodPut, h.project(repo, fmt.Sprintf("/merge_requests/%d/discussions/%s", number, url.PathEscape(id))), map[string]bool{"resolved": true}, nil)
}

type gitlabIssue struct {
	IID         int64  `json:"iid"`
	Title       string `json:"title"`
	State       string `json:"state"`
	Description string `json:"description"`
	URL         string `json:"web_url"`
}

func (i gitlabIssue) issue() Issue {
	state := i.State
	if state == "opened" {
		state = "open"
	}
	return Issue{Number: i.IID, Title: i.Title, State: state, Body: i.Description, URL: i.URL}
}

func (h *gitlabHost) Issues(ctx context.Context, repo Repository, state string) ([]Issue, error) {
	state = issueState(state)
	if state == "open" {
		state = "opened"
	}
	var issues []gitlabIssue
	if err := h.rest.call(ctx, http.MethodGet, h.project(repo, "/issues?per_page=50&state="+state), nil, &issues); err != nil {
		return nil, err
	}
	out := []Issue{}
	for _, issue := range issues {
		out = append(out, issue.issue())
	}
	return out, nil
}

func (h *gitlabHost) Issue(ctx context.Context, repo Repository, number int64) (Issue, error) {
	var issue gitlabIssue
	err := h.rest.call(ctx, http.MethodGet, h.project(repo, fmt.Sprintf("/issues/%d", number)), nil, &issue)
	return issue.issue(), err
}

// Merge merges with the project's merge method; squash squashes first.
// GitLab has no per-merge rebase.
func (h *gitlabHost) Merge(ctx context.Context, repo Repository, number int64, method string) error {
	if method == "rebase" {
		return fmt.Errorf("GitLab merges with the project's merge method; use merge or squash")
	}
	return h.rest.call(ctx, http.MethodPut, h.project(repo, fmt.Sprintf("/merge_requests/%d/merge", number)), map[string]bool{"squash": method == "squash"}, nil)
}

func (h *gitlabHost) ReadFile(ctx context.Context, repo Repository, path, ref string) ([]byte, error) {
	file := strings.ReplaceAll(url.PathEscape(strings.Trim(path, "/")), "/", "%2F")
	return h.rest.raw(ctx, http.MethodGet, h.project(repo, "/repository/files/"+file+"/raw?ref="+url.QueryEscape(ref)), nil)
}

// CreateWebhook adds a merge request hook. GitLab sends the secret back as
// is in X-Gitlab-Token rather than signing the body.
func (h *gitlabHost) CreateWebhook(ctx context.Context, repo Repository, target, secret string) (int64, error) {
	hook := map[string]any{"url": target, "token": secret, "merge_requests_events": true, "push_events": false, "enable_ssl_verification": strings.HasPrefix(target, "https://")}
	var created struct {
		ID int64 `json:"id"`
	}
	err := h.rest.call(ctx, http.MethodPost, h.project(repo, "/hooks"), hook, &created)
	return created.ID, err
}

func (h *gitlabHost) DeleteWebhook(ctx context.Context, repo Repository, id int64) error {
	return h.rest.call(ctx, http.MethodDelete, h.project(repo, "/hooks/"+strconv.FormatInt(id, 10)), nil, nil)
}
