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

When finished, provide a concise merge request summary using this exact structure:

## Why
Explain the requested outcome and why it was needed.

## What Was Implemented
Describe the implementation, including important design or behavior changes.

## Validation
List every validation command run and whether it passed. Explain skipped or failed validation.

## Files Changed
List the important files and what changed in each.

Do not claim work or validation that was not actually performed.`, t.Description, sandboxRepositoryPath, t.WorkingBranch, t.BaseBranch)) + "\n"
}
