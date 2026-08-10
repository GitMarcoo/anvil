package main

import (
	"fmt"
	"io"
	"strings"
	"time"

	gitpkg "anvil/internal/git"
	taskpkg "anvil/internal/task"
	"anvil/internal/validation"
)

func printChangeSummary(w io.Writer, summary gitpkg.ChangeSummary) {
	fmt.Fprintln(w, "\nGit change summary:")
	if summary.ChangedFileCount() == 0 && strings.TrimSpace(summary.DiffStat) == "" {
		fmt.Fprintln(w, "No meaningful changes")
		return
	}
	if summary.OnlyUntracked() {
		fmt.Fprintln(w, "Only untracked files were created.")
	}
	fmt.Fprintf(w, "Changed files: %d\n", summary.ChangedFileCount())
	printList(w, "Modified tracked files", summary.ModifiedTracked)
	printList(w, "Added/untracked files", summary.AddedUntracked)
	printList(w, "Deleted files", summary.Deleted)
	if len(summary.Renamed) > 0 {
		fmt.Fprintln(w, "Renamed files:")
		for _, rename := range summary.Renamed {
			fmt.Fprintf(w, "  %s -> %s\n", rename.From, rename.To)
		}
	}
	fmt.Fprintln(w, "Tracked diff stat:")
	if strings.TrimSpace(summary.DiffStat) == "" {
		fmt.Fprintln(w, "  No tracked file diff")
	} else {
		fmt.Fprint(w, summary.DiffStat)
	}
}

func printList(w io.Writer, title string, values []string) {
	if len(values) == 0 {
		return
	}
	fmt.Fprintln(w, title+":")
	for _, value := range values {
		fmt.Fprintln(w, "  "+value)
	}
}

func printValidationResults(w io.Writer, results []validation.Result) {
	for _, result := range results {
		status := "failed"
		if result.Passed {
			status = "passed"
		}
		fmt.Fprintf(w, "- `%s` — %s (%s)\n", result.Command.Name, status, result.Duration.Round(time.Millisecond))
		if !result.Passed && strings.TrimSpace(result.Output) != "" {
			fmt.Fprintln(w, strings.TrimSpace(result.Output))
		}
	}
}

func printManualPRInstructions(w io.Writer, t taskpkg.Task, sha string, results []validation.Result, changedFiles int) {
	fmt.Fprintln(w, "\nManual pull request required:")
	fmt.Fprintf(w, "- Repository: %s\n", gitpkg.RedactURL(t.RepositoryURL))
	fmt.Fprintf(w, "- Branch: %s\n", t.WorkingBranch)
	fmt.Fprintf(w, "- Base branch: %s\n", t.BaseBranch)
	fmt.Fprintf(w, "- Commit: %s\n", sha)
	fmt.Fprintf(w, "- Changed files: %d\n", changedFiles)
	fmt.Fprintln(w, "Create a pull request in Forgejo from the pushed agent branch to the base branch. Anvil did not call the Forgejo API or merge anything.")
}
