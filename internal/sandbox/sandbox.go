package sandbox

import "time"

const WorkspacePath = "/workspace"

type Spec struct {
	ID            string
	Template      string
	Command       []string
	WorkspacePath string
	Timeout       time.Duration
}
