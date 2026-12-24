package server

import (
	"embed"
	"encoding/json"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"anvil/internal/safefs"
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

// maxSubagents is how many of an agent's subagents are shown, and
// maxSubagentEntries how many entries of their folder are looked at.
const (
	maxSubagents       = 8
	maxSubagentEntries = 200
)

// subagentsDir is where an agent's hooks keep its running subagents
// (subagents.sh): a file per subagent, holding its description.
func subagentsDir(statePath string) string {
	return strings.TrimSuffix(statePath, ".state") + ".subagents"
}

var subagentID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// readSubagents returns what an agent's subagents are doing, the newest last.
// The sandbox can put anything there, so only short printable descriptions of
// regular files come through, and only so many are looked at.
func readSubagents(statePath string) []string {
	if statePath == "" {
		return nil
	}
	dir := subagentsDir(statePath)
	base, err := safefs.Workspace(dir)
	if err != nil {
		return nil
	}
	// The sandbox decides how big the folder is, so only so much is read.
	entries, err := safefs.ReadDir(base, dir, maxSubagentEntries)
	if err != nil {
		return nil
	}
	type helper struct {
		name string
		at   time.Time
	}
	found := []helper{}
	for _, entry := range entries {
		if !subagentID.MatchString(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		if info, err := entry.Info(); err == nil {
			found = append(found, helper{entry.Name(), info.ModTime()})
		}
	}
	// The newest by time, read only those.
	sort.Slice(found, func(i, j int) bool { return found[i].at.Before(found[j].at) })
	out := []string{}
	for _, item := range found[max(0, len(found)-maxSubagents):] {
		data, err := safefs.ReadGitFile(filepath.Join(dir, item.name), 512)
		if err != nil {
			continue
		}
		what := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, string(data))
		if what = strings.TrimSpace(oneLine(what, 80)); what == "" {
			what = "Subagent"
		}
		out = append(out, what)
	}
	return out
}

// readAgentReport reads an agent's report. The sandbox can put anything at
// path, so only a short regular file with a known state counts.
func readAgentReport(path string) (agentReport, bool) {
	if path == "" {
		return agentReport{}, false
	}
	data, info, err := safefs.ReadGitFileInfo(path, 64)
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

// Claude Code can stop on a question at startup: a warning about its settings,
// whether to trust the folder, a new API key, or a new default it suggests.
// Until someone answers, it takes in everything typed, and some come after its
// session started, when its hooks have already reported idle. Each ends in a
// line such as "Enter to confirm"; after a wrong key some say "Not answered
// yet". Anvil spots that line, so the agent shows as waiting.
var startupDialogPattern = regexp.MustCompile(`(?i)enter\s+to\s+(confirm|continue)|not\s+answered\s+yet`)

// terminalControl is a colour, style or title sequence, which can sit inside a word.
var terminalControl = regexp.MustCompile(`\x1b\[[0-9;:]*m|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// dialogMove is one or more arrow keys, Tab or Shift+Tab.
var dialogMove = regexp.MustCompile(`^(?:\x1b[\[O][A-D]|\x1b\[Z|\t)+$`)

const (
	// startupDialogCarry is how much of the previous output is kept to find
	// the question's line when it is split between two reads.
	startupDialogCarry = 64
	// startupDialogTail is how many visible characters can follow that line
	// while the question is open: it is the last thing on the screen. In a
	// conversation that only mentions it, the rest and the input box follow.
	startupDialogTail = 80
)

// noteOutput looks for a startup question in new output. The caller holds p.mu.
func (p *terminalProcess) noteOutput(data string, now time.Time) {
	if p.statePath == "" {
		return
	}
	carry := p.dialogCarry
	// Cursor moves stand for the blanks tmux skips; colours are dropped.
	text := func(raw string) string {
		return ansiPattern.ReplaceAllString(terminalControl.ReplaceAllString(raw, ""), " ")
	}
	visible := func(plain string) int {
		count := 0
		for _, r := range plain {
			// Block characters are Claude Code's logo, which moves by itself.
			if !unicode.IsSpace(r) && !unicode.IsControl(r) && (r < 0x2580 || r > 0x259f) {
				count++
			}
		}
		return count
	}
	before, joinedText := len(text(carry)), text(carry+data)
	matches := startupDialogPattern.FindAllStringIndex(joinedText, -1)
	// A match that ends in the carry was seen already, and may have been answered.
	if last := len(matches) - 1; last >= 0 && matches[last][1] > before {
		// Also when nobody looks at the agent: see whether it is under way.
		p.noteReport(readAgentReport(p.statePath))
		if !p.underway {
			p.dialogAt, p.dialogTail = now, visible(joinedText[matches[last][1]:])
		}
	} else if !p.dialogMoving {
		p.dialogTail += visible(text(data))
	}
	joined := carry + data
	if len(joined) > startupDialogCarry {
		joined = joined[len(joined)-startupDialogCarry:]
	}
	p.dialogCarry = joined
}

// noteReport notices when the agent has got to work, or reports idle a second
// time: startup is over, and a line that looks like a question is just part
// of the conversation. The caller holds p.mu.
func (p *terminalProcess) noteReport(report agentReport, reported bool) {
	if !reported || p.underway || report.at.Equal(p.leftoverAt) {
		return
	}
	if report.state == "idle" && (p.startedIdle.IsZero() || report.at.Equal(p.startedIdle)) {
		p.startedIdle = report.at
		return
	}
	p.underway, p.dialogAt = true, time.Time{}
}

// startupDialog tells whether the agent waits on a startup question: one has
// been drawn, nobody has answered it, and it is still the last thing on the
// screen. The agent hasn't reported yet, never does, or reported idle. The
// caller holds p.mu.
func (p *terminalProcess) startupDialog(report agentReport, reported bool) bool {
	p.noteReport(report, reported)
	if p.dialogAt.IsZero() || p.dialogTail > startupDialogTail {
		return false
	}
	return !reported || report.state == "idle" || report.at.Equal(p.leftoverAt)
}

// noteInput notices when someone answers a permission prompt in the terminal.
// Claude Code only reports again once the approved command has finished, and
// older versions not at all after Escape.
func (p *terminalProcess) noteInput(data string) {
	escape := data == "\x1b"
	if dialogMove.MatchString(data) {
		// Moving between a question's choices redraws them, but not the line
		// it is recognized by; the question stays open.
		p.mu.Lock()
		p.dialogMoving = !p.dialogAt.IsZero() && p.dialogTail <= startupDialogTail
		p.mu.Unlock()
		return
	}
	// Other escape sequences are the browser terminal's own replies.
	if data == "" || (!escape && strings.HasPrefix(data, "\x1b")) {
		return
	}
	p.mu.Lock()
	p.dialogAt, p.dialogMoving = time.Time{}, false
	p.mu.Unlock()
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
	for _, name := range []string{"state.sh", "subagents.sh", "transcript.sh", "codex.pl", "opencode.js", brain2Collector, "scrub.py"} {
		data, err := agentStateFiles.ReadFile("agentstate/" + name)
		if err != nil {
			return "", err
		}
		if err := safefs.WriteGitFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return "", err
		}
	}
	state := agentStatePath(workspacePath, kind)
	settings := filepath.Join(dir, kind+".claude.json")
	data, err := json.Marshal(claudeStateSettings(dir, state, transcriptRecordPath(workspacePath, kind)))
	if err != nil {
		return "", err
	}
	if err := safefs.WriteGitFile(settings, data, 0o644); err != nil {
		return "", err
	}
	// The same with auto mode as the default, for versions that have it:
	// otherwise Claude Code asks at startup whether to make it that, because
	// the sandbox's own settings say bypassPermissions.
	auto := claudeStateSettings(dir, state, transcriptRecordPath(workspacePath, kind))
	auto["permissions"] = map[string]any{"defaultMode": "auto"}
	if data, err = json.Marshal(auto); err != nil {
		return "", err
	}
	if err := safefs.WriteGitFile(filepath.Join(dir, kind+".claude-auto.json"), data, 0o644); err != nil {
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
	// Subagents (the Agent tool, Task in older versions) are kept next to the
	// state, for the Studio. A background one ends when it has started.
	subagents := subagentsDir(state)
	helpers := func(action string) map[string]any {
		return map[string]any{"matcher": "Agent|Task", "hooks": []any{command("subagents.sh", terminalShellQuote(subagents), action)}}
	}
	reset := command("subagents.sh", terminalShellQuote(subagents), "reset")
	withHelpers := func(entries []any, action string) []any { return append(entries, helpers(action)) }
	return map[string]any{"hooks": map[string]any{
		// Not "compact", which happens in the middle of work. The conversation's
		// file changes when Claude Code starts, resumes or clears it; a prompt
		// also records it, for versions that report no start.
		"SessionStart":       hook("startup|resume|clear", "idle", record, reset),
		"UserPromptSubmit":   hook("", "working", record),
		"PreToolUse":         withHelpers(hook("AskUserQuestion|ExitPlanMode", "waiting question"), "start"),
		"Notification":       hook("permission_prompt|elicitation_dialog|elicitation_url_dialog", "waiting permission"),
		"PostToolUse":        withHelpers(hook("", "working"), "end"),
		"PostToolUseFailure": withHelpers(hook("", "working"), "end"),
		"Stop":               hook("", "idle", reset),
		"StopFailure":        hook("", "waiting error"),
	}}
}

// claudeStateSetup adds the hooks to Claude Code's arguments.
const claudeStateSetup = `if printf '%s' "$anvil_claude_help" | grep -q '"auto"' && [ -f "${anvil_claude_settings%.json}-auto.json" ]; then anvil_claude_settings="${anvil_claude_settings%.json}-auto.json"; fi; ` +
	`if [ -f "${anvil_claude_settings:-}" ] && printf '%s' "$anvil_claude_help" | grep -q -- '--settings '; then set -- "$@" --settings "$anvil_claude_settings"; fi; `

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
