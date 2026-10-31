package server

import (
	"strings"
	"testing"
)

func TestTerminalExecArgsProvidesOpenCodeConfigToInteractiveShell(t *testing.T) {
	t.Setenv("ANVIL_OPENAI_API_KEY", "test-secret-not-in-args")
	t.Setenv("OPENAI_API_KEY", "")
	session := &Session{ID: "session-1", Agent: "opencode", Model: "openai/gpt-5.5", WorkspacePath: "/workspace/repo"}
	args := terminalExecArgs(session, session.ID, session.Agent, "if command -v bash; then exec bash -l; fi")
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "test-secret-not-in-args") || !strings.Contains(joined, "--env OPENAI_API_KEY") {
		t.Fatalf("API key should be passed by variable name, not in process arguments: %#v", args)
	}
	for _, want := range []string{
		"OPENCODE_CONFIG_CONTENT=",
		`"model":"openai/gpt-5.5"`,
		"/workspace/repo/.git/ANVIL_AGENT_INSTRUCTIONS.md",
		"-it anvil-session-1 -- sh -lc",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("terminal args %q do not contain %q", joined, want)
		}
	}
}

func TestTerminalExecArgsUsesConfiguredDefaultModel(t *testing.T) {
	t.Setenv("ANVIL_MODEL", "openai/gpt-5.4")
	session := &Session{ID: "session-1", Agent: "opencode", WorkspacePath: "/workspace/repo"}
	args := terminalExecArgs(session, session.ID, session.Agent, "exec bash -l")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, `"model":"openai/gpt-5.4"`) {
		t.Fatalf("terminal args did not include ANVIL_MODEL: %s", joined)
	}
}

func TestTerminalExecArgsEnablesRequestedJVMDebugEnvironment(t *testing.T) {
	session := &Session{ID: "session-1", Agent: "shell", WorkspacePath: "/workspace/repo", DebugEnabled: true}
	args := terminalExecArgs(session, session.ID, session.Agent, "exec bash -l")
	if !strings.Contains(strings.Join(args, " "), "--env ANVIL_JDWP=1") {
		t.Fatalf("debug-enabled terminal args = %#v", args)
	}
}
