package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"anvil/internal/config"
	"anvil/internal/forge"
	gitpkg "anvil/internal/git"
	taskpkg "anvil/internal/task"
	"anvil/internal/validation"
)

type publishResult struct {
	Status         string
	Branch         string
	Commit         string
	PullRequestURL string
	ChangedFiles   int
}

// agent is the agent's own summary of the changes, for task runs; sessions
// pass none and describe their changes in t.Description. Validation commands
// run in validationSandbox, never on this host.
func handleRepositoryChanges(ctx context.Context, cfg config.RunConfig, gitClient *gitpkg.Client, repositoryPath string, t taskpkg.Task, summary gitpkg.ChangeSummary, agent agentSummary, validationSandbox string, cleanupWorkspace *bool, existingPullRequestURL string) (publishResult, error) {
	result := publishResult{Status: "skipped", Branch: t.WorkingBranch, ChangedFiles: summary.ChangedFileCount()}
	if noMeaningfulChanges(summary) {
		fmt.Fprintln(os.Stdout, "No meaningful repository changes detected; skipping validation, commit, push, and pull request.")
		result.Status = "no_changes"
		return result, nil
	}
	commands, err := validation.ParseCommands(cfg.ValidationCommands)
	if err != nil {
		return result, fmt.Errorf("parse validation commands: %w", err)
	}
	var validationResults []validation.Result
	if len(commands) > 0 {
		if validationSandbox == "" {
			return result, fmt.Errorf("validation commands need a sandbox to run in")
		}
		fmt.Fprintf(os.Stdout, "\nValidation (in sandbox %s):\n", validationSandbox)
		validator := validation.NewInSandbox(os.Stdout, os.Stderr, cfg.Timeout, validationSandbox)
		validationResults, err = validator.Run(ctx, repositoryPath, commands)
		printValidationResults(os.Stdout, validationResults)
		if err != nil {
			var failure validation.FailureError
			if errors.As(err, &failure) {
				return result, fmt.Errorf("required validation failed")
			}
			return result, fmt.Errorf("run validation: %w", err)
		}
	}
	if !cfg.CreatePR {
		fmt.Fprintln(os.Stdout, "Publishing disabled; leaving changes uncommitted.")
		result.Status = "uncommitted"
		return result, nil
	}
	commitMessage := cfg.CommitMessage
	if commitMessage == "" && agent.Title != "" {
		commitMessage = agent.Title + "\n\nAnvil task " + t.ID
	} else if commitMessage == "" {
		commitMessage = "Apply Anvil task " + t.ID
	}
	if err := gitClient.StageAll(ctx, repositoryPath); err != nil {
		return result, fmt.Errorf("stage changes: %w", err)
	}
	sha, err := gitClient.Commit(ctx, repositoryPath, gitpkg.CommitOptions{AuthorName: cfg.AuthorName, AuthorEmail: cfg.AuthorEmail, Message: commitMessage})
	if err != nil {
		return result, fmt.Errorf("create commit: %w", err)
	}
	result.Commit = sha
	fmt.Fprintf(os.Stdout, "Created commit: %s\n", sha)
	if err := gitClient.PushBranch(ctx, repositoryPath, t.WorkingBranch); err != nil {
		*cleanupWorkspace = false
		fmt.Fprintf(os.Stderr, "Push failed after commit. Workspace preserved at %s. Branch: %s Commit: %s\n", repositoryPath, t.WorkingBranch, sha)
		return result, fmt.Errorf("push branch: %w", err)
	}
	fmt.Fprintf(os.Stdout, "Pushed branch: %s\n", t.WorkingBranch)
	if existingPullRequestURL != "" {
		result.Status = "published"
		result.PullRequestURL = existingPullRequestURL
		fmt.Fprintf(os.Stdout, "Updated pull request branch: %s\n", existingPullRequestURL)
		return result, nil
	}
	pr, err := createPullRequest(ctx, cfg, t, sha, validationResults, summary, agent)
	if err != nil {
		*cleanupWorkspace = false
		fmt.Fprintf(os.Stderr, "Pull request creation failed after push. Workspace preserved at %s. Branch: %s Commit: %s\n", repositoryPath, t.WorkingBranch, sha)
		return result, fmt.Errorf("create pull request: %w", err)
	}
	result.Status = "published"
	result.PullRequestURL = pr.URL
	fmt.Fprintf(os.Stdout, "Created pull request: %s\n", pr.URL)
	return result, nil
}

// reviewersOtherThan drops the pull request's author: Forgejo refuses to make
// the poster a reviewer, which would fail the whole publish.
func reviewersOtherThan(reviewers []string, author string) []string {
	kept := make([]string, 0, len(reviewers))
	for _, reviewer := range reviewers {
		if !strings.EqualFold(strings.TrimSpace(reviewer), author) {
			kept = append(kept, reviewer)
		}
	}
	return kept
}

func noMeaningfulChanges(summary gitpkg.ChangeSummary) bool {
	return summary.ChangedFileCount() == 0 && strings.TrimSpace(summary.DiffStat) == ""
}

func createPullRequest(ctx context.Context, cfg config.RunConfig, t taskpkg.Task, sha string, results []validation.Result, summary gitpkg.ChangeSummary, agent agentSummary) (forge.PullRequest, error) {
	repo, err := forge.ParseRepositoryURL(t.RepositoryURL)
	if err != nil {
		return forge.PullRequest{}, err
	}
	client, err := forge.NewForgejo(cfg.ForgejoURL, cfg.ForgejoToken, nil)
	if err != nil {
		return forge.PullRequest{}, err
	}
	user, err := client.AuthenticatedUser(ctx)
	if err != nil {
		return forge.PullRequest{}, fmt.Errorf("get pull request assignee: %w", err)
	}
	title, body := pullRequestTitle(t.Description), pullRequestBody(t, sha, summary, results)
	if agent.Title != "" {
		title = agent.Title
	}
	if agent.Body != "" {
		body = agentPullRequestBody(t, sha, summary, results, agent)
	}
	pr, err := client.CreatePullRequest(ctx, forge.CreatePullRequestRequest{
		Repository: repo,
		Title:      title,
		Body:       body,
		HeadBranch: t.WorkingBranch,
		BaseBranch: t.BaseBranch,
		Assignees:  []string{user.Username},
	})
	if err != nil {
		return forge.PullRequest{}, err
	}
	if err := client.RequestReviewers(ctx, forge.RequestReviewersRequest{Repository: repo, PRIndex: pr.Index, Reviewers: reviewersOtherThan(cfg.PRReviewers, user.Username)}); err != nil {
		return forge.PullRequest{}, err
	}
	return pr, nil
}
