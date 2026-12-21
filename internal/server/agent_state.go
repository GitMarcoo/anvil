package server

import (
	"embed"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Agents report what they are doing by writing one line to a file next to
// their start script, in the workspace's .git directory that the sandbox
// shares: "working", "idle", or "waiting" with a reason. Claude Code does it
// from hooks, OpenCode from a plugin, and Codex through the state sequences it
// prints. An agent that can't (Gemini CLI, older versions, or one started
// before an Anvil update) is judged by its output alone.

//go:embed agentstate
var agentStateFiles embed.FS

// agentReport is the last thing an agent said about itself.
type agentReport struct {
	// state is working, waiting or idle.
	state string
	// reason is why it waits: permission, question or error.
	reason string
	// at is when the state began.
	at time.Time
}

func agentStatePath(workspacePath, kind string) string {
	return filepath.Join(workspacePath, ".git", "anvil-terminal", kind+".state")
}

// readAgentReport reads an agent's report. The sandbox can put anything at
// path, so only a short regular file with a known state counts.
func readAgentReport(path string) (agentReport, bool) {
	if path == "" {
		return agentReport{}, false
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return agentReport{}, false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return agentReport{}, false
	}
	data, err := io.ReadAll(io.LimitReader(file, 64))
	if err != nil {
		return agentReport{}, false
	}
	switch text := strings.TrimSpace(string(data)); text {
	case "working", "idle":
		return agentReport{state: text, at: info.ModTime()}, true
	case "waiting permission", "waiting question", "waiting error":
		return agentReport{state: "waiting", reason: strings.TrimPrefix(text, "waiting "), at: info.ModTime()}, true
	}
	return agentReport{}, false
}

// noteInput notices when someone answers a permission prompt in the terminal.
// Claude Code only reports again once the approved command has finished, and
// older versions not at all after Escape.
func (p *terminalProcess) noteInput(data string) {
	escape := data == "\x1b"
	// Other escape sequences are arrow keys and the browser terminal's own replies.
	if data == "" || (!escape && strings.HasPrefix(data, "\x1b")) {
		return
	}
	report, ok := readAgentReport(p.statePath)
	if !ok || report.state != "waiting" || (report.reason != "permission" && !escape) {
		return
	}
	p.mu.Lock()
	p.answered = report.at
	p.mu.Unlock()
}

// writeAgentStateFiles stores what an agent needs to report its state and
// returns the start of its start script, which forgets the previous agent's
// report and tells the start commands below where everything is.
func writeAgentStateFiles(workspacePath, kind string) (string, error) {
	dir := filepath.Join(workspacePath, ".git", "anvil-terminal")
	for _, name := range []string{"state.sh", "transcript.sh", "codex.pl", "opencode.js"} {
		data, err := agentStateFiles.ReadFile("agentstate/" + name)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return "", err
		}
	}
	state := agentStatePath(workspacePath, kind)
	settings := filepath.Join(dir, kind+".claude.json")
	data, err := json.Marshal(claudeStateSettings(dir, state, transcriptRecordPath(workspacePath, kind)))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(settings, data, 0o644); err != nil {
		return "", err
	}
	quoted := terminalShellQuote(state)
	return "rm -f " + quoted + "\nanvil_agent_state=" + quoted + "\nanvil_agent_dir=" + terminalShellQuote(dir) + "\nanvil_claude_settings=" + terminalShellQuote(settings) + "\n", nil
}

// claudeStateSettings are Claude Code settings with hooks that report its
// state, and where it writes the conversation for the chat view (see
// agent_chat.go). Claude Code adds them to the person's and the project's own
// hooks.
func claudeStateSettings(dir, state, transcript string) map[string]any {
	command := func(script string, args ...string) map[string]any {
		// A hook that fails could block the prompt, so it never does.
		line := "sh " + terminalShellQuote(filepath.Join(dir, script))
		for _, arg := range args {
			line += " " + arg
		}
		return map[string]any{"type": "command", "timeout": 10, "command": line + " 2>/dev/null || true"}
	}
	record := command("transcript.sh", terminalShellQuote(transcript))
	hook := func(matcher, report string, extra ...map[string]any) []any {
		hooks := []any{command("state.sh", terminalShellQuote(state), report)}
		for _, more := range extra {
			hooks = append(hooks, more)
		}
		entry := map[string]any{"hooks": hooks}
		if matcher != "" {
			entry["matcher"] = matcher
		}
		return []any{entry}
	}
	return map[string]any{"hooks": map[string]any{
		// Not "compact", which happens in the middle of work. The conversation's
		// file changes when Claude Code starts, resumes or clears it; a prompt
		// also records it, for versions that report no start.
		"SessionStart":       hook("startup|resume|clear", "idle", record),
		"UserPromptSubmit":   hook("", "working", record),
		"PreToolUse":         hook("AskUserQuestion|ExitPlanMode", "waiting question"),
		"Notification":       hook("permission_prompt|elicitation_dialog|elicitation_url_dialog", "waiting permission"),
		"PostToolUse":        hook("", "working"),
		"PostToolUseFailure": hook("", "working"),
		"Stop":               hook("", "idle"),
		"StopFailure":        hook("", "waiting error"),
		"Interrupt":          hook("", "idle"),
	}}
}

// claudeStateSetup adds the hooks to Claude Code's arguments.
const claudeStateSetup = `if [ -f "${anvil_claude_settings:-}" ] && printf '%s' "$anvil_claude_help" | grep -q -- '--settings '; then set -- "$@" --settings "$anvil_claude_settings"; fi; `

// codexStateSetup has tmux copy Codex's raw output to the script that picks
// out its state.
const codexStateSetup = `if [ -n "${anvil_agent_state:-}" ] && [ -n "${TMUX_PANE:-}" ] && command -v perl >/dev/null 2>&1; then ` +
	// tmux expands % and # in the command.
	`tmux pipe-pane -O -t "$TMUX_PANE" "$(printf "exec perl '%s' '%s'" "$anvil_agent_dir/codex.pl" "$anvil_agent_state" | sed 's/[%#]/&&/g')" >/dev/null 2>&1; fi; `

// openCodeStateSetup adds the plugin to OpenCode's configuration. With any
// plugin, OpenCode waits at startup until its plugin packages are installed,
// which takes minutes on a slow connection. It installs them in the background
// anyway, so the plugin is left out until they are there.
func openCodeStateSetup(workspacePath string) string {
	plugin := (&url.URL{Scheme: "file", Path: filepath.Join(workspacePath, ".git", "anvil-terminal", "opencode.js")}).String()
	return `{ if [ -n "${anvil_agent_state:-}" ]; then ` +
		`anvil_opencode_version="$(opencode --version 2>/dev/null | tail -n 1)"; anvil_opencode_ready=1; ` +
		`for anvil_dir in "${XDG_CONFIG_HOME:-$HOME/.config}/opencode" "$HOME/.opencode" .opencode; do ` +
		`if [ ! -d "$anvil_dir" ]; then case "$anvil_dir" in */opencode) anvil_opencode_ready=;; esac; continue; fi; ` +
		`{ [ -f "$anvil_dir/package-lock.json" ] || [ -f "$anvil_dir/bun.lock" ]; } && [ -d "$anvil_dir/node_modules/@opencode-ai/plugin" ] && ` +
		`grep -qF "\"$anvil_opencode_version\"" "$anvil_dir/package.json" 2>/dev/null || anvil_opencode_ready=; done; ` +
		`case "$anvil_opencode_ready${OPENCODE_CONFIG_CONTENT:-}" in '1{"'*) ` +
		`export ANVIL_AGENT_STATE_FILE="$anvil_agent_state"; ` +
		`export OPENCODE_CONFIG_CONTENT="{\"plugin\":["` + terminalShellQuote(`"`+plugin+`"`) + `"],${OPENCODE_CONFIG_CONTENT#?}";; esac; fi; }`
}
