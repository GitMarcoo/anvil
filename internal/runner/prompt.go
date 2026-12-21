package runner

import (
	"fmt"
	"strings"

	"anvil/internal/task"
)

func BuildPrompt(t task.Task, sandboxRepositoryPath string) string {
	return strings.TrimSpace(fmt.Sprintf(`You are running inside an isolated Anvil task sandbox.

Requested task:
%s

Repository path: %s
Working branch: %s
Base branch: %s

Safety constraints:
- Inspect the existing code before editing.
- Stay inside the repository path.
- Do not push branches, create pull requests, or call Forgejo APIs.
- Do not commit changes unless explicitly requested by the task.
- Do not expose or request remote Git credentials.
- Run available tests or validation commands when practical.
- If validation cannot be run or fails, report that honestly with the reason.

When finished, if you changed any files, write the pull request description to .git/ANVIL_MERGE_REQUEST.md in the repository (it is not part of the repository, so it is never committed). Anvil uses it for the pull request's title and description and the commit message. Use this exact structure:

# A short title in the imperative that says what changed, under 72 characters

## Why
Explain the requested outcome and why it was needed.

## What Was Implemented
Describe each change and what it does, including important design or behavior changes. If you fixed problems, list each one: what was wrong, what could have gone wrong, and how it was fixed and tested.

## Validation
List every validation command run and whether it passed. Explain skipped or failed validation.

Add other sections when the task asks for them, such as findings that still need a decision. Describe only changes present on the branch. If you changed nothing, do not write the file. End your reply with the same summary.

Do not claim work or validation that was not actually performed.`, t.Description, sandboxRepositoryPath, t.WorkingBranch, t.BaseBranch)) + "\n"
}
