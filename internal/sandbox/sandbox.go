package sandbox

import "time"

const WorkspacePath = "/workspace"

type Spec struct {
	ID string
	// Agent is the sbx agent the sandbox is created for; empty means OpenCode.
	Agent         string
	Template      string
	Command       []string
	WorkspacePath string
	KeepSandbox   bool
	PublishPorts  []string
	Timeout       time.Duration
	Model         string
	OpenAIAPIKey  string
}

type SessionSpec struct {
	ID            string
	Agent         string
	Template      string
	WorkspacePath string
	PublishPorts  []string
}

func Name(id string) string {
	return "anvil-" + id
}
