package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"anvil/internal/config"
	"anvil/internal/safefs"
	"anvil/internal/sandbox"
	"anvil/internal/workspace"

	"github.com/creack/pty"
	"golang.org/x/net/websocket"
)

type terminalMessage struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// terminalScrollbackLimit is how much recent output a reconnecting browser is
// sent so it can redraw the screen.
const terminalScrollbackLimit = 512 * 1024

// terminalExitedMarker is an OSC sequence xterm ignores. The browser uses it to
// tell a finished process apart from a dropped connection, so it does not
// reconnect (which would start a new process).
const terminalExitedMarker = "\x1b]777;anvil-exited\x07"

// terminalProcess is an agent or shell running in a sandbox. It outlives the
// websocket that started it: closing or refreshing the browser tab detaches,
// and the next connection replays recent output and continues the same process.
type terminalProcess struct {
	key     string
	pty     *os.File
	command *exec.Cmd

	mu         sync.Mutex
	scrollback []byte
	clients    map[*terminalClient]struct{}
	exited     bool
	lastOutput time.Time
	// workingSince is when the current stretch of output began: the first
	// output after at least terminalWorkingWindow of quiet.
	workingSince time.Time
	// activity is a decaying average of output in bytes per second, as of
	// activityAt.
	activity   float64
	activityAt time.Time
	// size is the terminal's current size, which watchers draw it at.
	size pty.Winsize
	// statePath is where the agent reports its state; empty for shells.
	statePath string
	// answered is the time of the waiting report someone has since answered.
	answered time.Time
	// dialogAt is when a startup dialog was drawn that nobody has answered yet
	// (see noteOutput); dialogCarry is the end of the previous output.
	// dialogTail counts the visible characters drawn after it.
	dialogAt   time.Time
	dialogTail int
	// dialogMoving is set while someone moves between its choices.
	dialogMoving bool
	// startedIdle is the idle report the session started with; underway is
	// set at any other report, when startup is over (see noteReport).
	startedIdle time.Time
	underway    bool
	// leftoverAt is the time of the report that was there before this
	// process started, which says nothing about its startup.
	leftoverAt  time.Time
	dialogCarry string
	done        chan struct{}
	// startedAt is when the terminal (and the agent in it) started.
	startedAt time.Time
}

// terminalWorkingWindow is how recent output must be for an agent to count as
// working.
const terminalWorkingWindow = 90 * time.Second

// terminalActivityHalfLife sets how fast the output rate decays when the
// agent goes quiet.
const terminalActivityHalfLife = 5 * time.Second

// outputRate is the decayed output rate in bytes per second at now. The caller
// holds p.mu.
func (p *terminalProcess) outputRate(now time.Time) float64 {
	if p.activityAt.IsZero() {
		return 0
	}
	return p.activity * math.Exp2(-now.Sub(p.activityAt).Seconds()/terminalActivityHalfLife.Seconds())
}

type terminalClient struct {
	output chan string
	once   sync.Once
	// watching clients only look: they can't type or resize, are told the
	// terminal's size, and don't keep the sandbox awake.
	watching bool
}

// terminalDefaultSize is a terminal's size until a browser resizes it.
var terminalDefaultSize = pty.Winsize{Cols: 120, Rows: 32}

// terminalSizeMarker tells a watching browser the terminal's size, as an OSC
// sequence like terminalExitedMarker.
func terminalSizeMarker(size pty.Winsize) string {
	return fmt.Sprintf("\x1b]777;anvil-size;%d;%d\x07", size.Cols, size.Rows)
}

func (c *terminalClient) close() {
	c.once.Do(func() { close(c.output) })
}

func (c *terminalClient) send(data string) bool {
	select {
	case c.output <- data:
		return true
	default:
		return false
	}
}

func terminalKey(id string, shell bool) string {
	if shell {
		return id + ":shell"
	}
	return id + ":agent"
}

func (s *Server) terminal(ws *websocket.Conn) {
	id := strings.TrimPrefix(ws.Request().URL.Path, "/terminal/")
	session := s.sessionSnapshot(id)
	if session != nil && !s.canAccessSession(ws.Request(), id) {
		session = nil
	}
	if session == nil || session.Sandbox == nil || session.WorkspacePath == "" {
		_ = websocket.Message.Send(ws, "terminal session not found")
		return
	}
	shell := ws.Request().URL.Query().Get("shell") == "true"
	var thread *Thread
	if threadID := ws.Request().URL.Query().Get("thread"); threadID != "" {
		if validThreadID(threadID) != nil {
			_ = websocket.Message.Send(ws, "terminal session not found")
			return
		}
		if _, thread = s.findThread(id, threadID); thread == nil {
			_ = websocket.Message.Send(ws, "this session was closed")
			return
		}
	}
	if ws.Request().URL.Query().Get("watch") == "true" {
		s.watchTerminal(ws, id, shell, thread)
		return
	}
	process, err := s.attachTerminalProcess(session, id, shell, thread)
	if err != nil {
		_ = websocket.Message.Send(ws, "start terminal: "+err.Error())
		return
	}
	client, replay := process.attach()
	defer process.detach(client)

	go sendTerminalOutput(ws, client, replay)

	for {
		var raw []byte
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			return
		}
		var message terminalMessage
		if json.Unmarshal(raw, &message) == nil && message.Type != "" {
			switch message.Type {
			case "input":
				process.noteInput(message.Data)
				_, _ = io.WriteString(process.pty, message.Data)
			case "resize":
				if message.Cols > 0 && message.Rows > 0 {
					process.resize(pty.Winsize{Cols: message.Cols, Rows: message.Rows})
				}
			}
			continue
		}
		process.noteInput(string(raw))
		_, _ = process.pty.Write(raw)
	}
}

// sendTerminalOutput writes a terminal's recent and new output to a browser
// and closes the connection when the output ends.
func sendTerminalOutput(ws *websocket.Conn, client *terminalClient, replay string) {
	if replay != "" {
		if websocket.Message.Send(ws, replay) != nil {
			return
		}
	}
	for data := range client.output {
		if websocket.Message.Send(ws, data) != nil {
			return
		}
	}
	_ = ws.Close()
}

// watchTerminal shows a running terminal without touching it. Opening a
// terminal normally starts its agent and resizes it, and the redraw counts as
// work; watching does neither, so looking at an agent never changes its state.
func (s *Server) watchTerminal(ws *websocket.Conn, id string, shell bool, thread *Thread) {
	key := terminalKey(id, shell)
	if thread != nil {
		key = threadTerminalKey(id, shell, thread.ID)
	}
	s.terminalsMu.Lock()
	process := s.terminals[key]
	s.terminalsMu.Unlock()
	if process == nil || process.hasExited() {
		_ = websocket.Message.Send(ws, terminalExitedMarker)
		return
	}
	client, replay := process.watch()
	defer process.detach(client)
	go sendTerminalOutput(ws, client, replay)
	// Nothing a watcher sends is used; reading only notices when it leaves.
	for {
		var ignored []byte
		if websocket.Message.Receive(ws, &ignored) != nil {
			return
		}
	}
}

// attachTerminalProcess returns the session's running terminal, starting it
// if there is none or the previous one has exited.
func (s *Server) attachTerminalProcess(session *Session, id string, shell bool, thread *Thread) (*terminalProcess, error) {
	process, _, err := s.ensureTerminalProcess(session, id, shell, thread, "")
	return process, err
}

// ensureTerminalProcess is attachTerminalProcess that also reports whether it
// started the process. prompt is the Main agent's first message, used only
// when this call starts it (a thread's comes from its Instruction).
func (s *Server) ensureTerminalProcess(session *Session, id string, shell bool, thread *Thread, prompt string) (*terminalProcess, bool, error) {
	key := terminalKey(id, shell)
	if thread != nil {
		key = threadTerminalKey(id, shell, thread.ID)
	}
	s.terminalsMu.Lock()
	defer s.terminalsMu.Unlock()
	if s.terminals == nil {
		s.terminals = map[string]*terminalProcess{}
	}
	if existing := s.terminals[key]; existing != nil && !existing.hasExited() {
		return existing, false, nil
	}
	choice := s.claudeChoiceFor(session)
	command := terminalCommandWithPrompt(session, id, shell, prompt, choice)
	if thread != nil {
		command = threadTerminalCommand(session, id, shell, thread, choice)
	}
	statePath := ""
	if !shell {
		kind := "agent"
		if thread != nil {
			kind = threadAgentKind(thread.ID)
		}
		statePath = agentStatePath(session.WorkspacePath, kind)
		// Says something about the previous connection only.
		_ = safefs.RemoveAll(session.WorkspacePath, filepath.Join(".git", "anvil-terminal", filepath.Base(attachedPath("", kind))))
	}
	// Read before starting: the start script removes an earlier agent's
	// report only once it runs in the sandbox.
	leftover, _ := readAgentReport(statePath)
	size := terminalDefaultSize
	terminal, err := pty.StartWithSize(command, &size)
	if err != nil {
		return nil, false, err
	}
	process := &terminalProcess{key: key, pty: terminal, command: command, size: size, clients: map[*terminalClient]struct{}{}, done: make(chan struct{}), startedAt: time.Now()}
	process.statePath, process.leftoverAt = statePath, leftover.at
	s.terminals[key] = process
	go s.pumpTerminal(process)
	return process, true, nil
}

func terminalCommand(session *Session, id string, shell bool) *exec.Cmd {
	return terminalCommandWithPrompt(session, id, shell, "", claudeChoice{})
}

func terminalCommandWithPrompt(session *Session, id string, shell bool, prompt string, choice claudeChoice) *exec.Cmd {
	agent := session.Agent
	if agent == "" {
		agent = "opencode"
	}
	kind := "agent"
	if shell {
		kind = "shell"
	}
	startCommand := terminalStartCommand(session, agent, shell, choice)
	if !shell && strings.TrimSpace(prompt) != "" {
		instructionsPath := filepath.Join(session.WorkspacePath, ".git", workspace.AgentInstructionsFilename)
		switch agent {
		case "claude":
			startCommand = claudeStartCommandWithPrompt(instructionsPath, prompt, claudeRemoteName(session, nil), choice.model, choice.effort)
		case "codex":
			startCommand = codexStartCommandWithPrompt(instructionsPath, prompt)
		}
	}
	launch := startCommand
	if scriptPath, confPath, err := writeTerminalFiles(session.WorkspacePath, kind, startCommand); err == nil {
		launch = terminalLaunchCommand(kind, scriptPath, confPath)
	}
	command := exec.Command("sbx", terminalExecArgs(session, id, agent, launch)...)
	command.Env = os.Environ()
	if agent == "opencode" {
		if apiKey := sandbox.ConfiguredOpenAIAPIKey(); apiKey != "" {
			command.Env = sandbox.WithEnv(command.Env, "OPENAI_API_KEY", apiKey)
		}
	}
	return command
}

// terminalTmuxConfig keeps tmux out of the way: no status bar, no Escape delay
// (Claude Code and OpenCode use Escape), and output goes to the browser
// terminal's normal screen so its scrollback keeps working.
const terminalTmuxConfig = `set -g status off
set -sg escape-time 0
set -g history-limit 50000
set -g mouse off
set -g default-terminal "screen-256color"
set -ga terminal-overrides ",*:smcup@:rmcup@"
set -ga terminal-overrides ",xterm-256color:Tc"
`

// writeTerminalFiles stores the start script and tmux config in the
// workspace's .git directory, which the sandbox shares, so the launch command
// does not need nested shell quoting.
func writeTerminalFiles(workspacePath string, kind string, startCommand string) (string, string, error) {
	dir := filepath.Join(workspacePath, ".git", "anvil-terminal")
	if err := safefs.MkdirGitAll(dir, 0o755); err != nil {
		return "", "", err
	}
	scriptPath := filepath.Join(dir, kind+".sh")
	setup := ""
	if strings.HasPrefix(kind, "agent") {
		var err error
		if setup, err = writeAgentStateFiles(workspacePath, kind); err != nil {
			return "", "", err
		}
		// The agent takes over this script's process (see stopAgentScript).
		setup += "echo $$ >" + terminalShellQuote(agentPIDPath(workspacePath, kind)) + "\n"
	}
	script := setup + "cd " + terminalShellQuote(workspacePath) + " || exit 1\n" + startCommand + "\n"
	if err := safefs.WriteGitFile(scriptPath, []byte(script), 0o644); err != nil {
		return "", "", err
	}
	confPath := filepath.Join(dir, "tmux.conf")
	if err := safefs.WriteGitFile(confPath, []byte(terminalTmuxConfig), 0o644); err != nil {
		return "", "", err
	}
	return scriptPath, confPath, nil
}

// terminalLaunchCommand runs the terminal inside a tmux session in the
// sandbox. A new connection (after a browser refresh, an Anvil restart, or a
// dropped connection) attaches to the session that is already running instead
// of starting a second agent. Without tmux it starts the agent directly, first
// stopping the one a previous connection left behind, so agents never pile up.
func terminalLaunchCommand(kind string, scriptPath string, confPath string) string {
	script := terminalShellQuote(scriptPath)
	pidFile := terminalShellQuote("/tmp/anvil-terminal-" + kind + ".pid")
	return `case "${TERM:-}" in ""|dumb) TERM=xterm-256color;; esac; export TERM COLORTERM=truecolor; ` +
		`if command -v tmux >/dev/null 2>&1; then ` +
		`if tmux -L anvil has-session -t ` + tmuxSession(kind) + ` 2>/dev/null; then : >` + terminalShellQuote(attachedPath(filepath.Dir(scriptPath), kind)) + `; fi; ` +
		`tmux -L anvil -f ` + terminalShellQuote(confPath) + ` new-session -A -s ` + kind + ` "sh ` + script + `" && exit 0; ` +
		`fi; ` +
		`if [ -f ` + pidFile + ` ]; then anvil_old_pid=$(cat ` + pidFile + `); [ -n "$anvil_old_pid" ] && kill "$anvil_old_pid" 2>/dev/null; fi; ` +
		`echo $$ > ` + pidFile + `; exec sh ` + script
}

// attachedPath is the file the launch command leaves when it connects to an
// agent that was already running instead of starting one.
func attachedPath(dir, kind string) string { return filepath.Join(dir, kind+".attached") }

// earlierReport is the time of the report an earlier agent left, or zero when
// there was none or this terminal connected to the agent that wrote it.
func (p *terminalProcess) earlierReport() time.Time {
	if p.leftoverAt.IsZero() {
		return time.Time{}
	}
	kind := strings.TrimSuffix(filepath.Base(p.statePath), ".state")
	if _, err := safefs.ReadGitFile(attachedPath(filepath.Dir(p.statePath), kind), 16); err == nil {
		return time.Time{}
	}
	return p.leftoverAt
}

// tmuxSession and tmuxPane name exactly that terminal. Without the "=", tmux
// takes a session that only starts with the name, so "agent" would reach
// "agent-fix-ui" while Main isn't running.
func tmuxSession(kind string) string { return terminalShellQuote("=" + kind) }

func tmuxPane(kind string) string { return terminalShellQuote("=" + kind + ":") }

// claudeChoice is the model and effort a Claude Code agent starts with.
type claudeChoice struct{ model, effort string }

func (s *Server) claudeChoiceFor(session *Session) claudeChoice {
	model, effort := s.claudeModelFor(session)
	return claudeChoice{model, effort}
}

func terminalStartCommand(session *Session, agent string, shell bool, choice claudeChoice) string {
	if shell {
		startCommand := "if command -v bash >/dev/null 2>&1; then exec bash -l; else exec sh -l; fi"
		if agent == "opencode" {
			startCommand = sandbox.OpenCodeStorageSetup() + " && " + startCommand
		}
		return startCommand
	}
	instructionsPath := filepath.Join(session.WorkspacePath, ".git", workspace.AgentInstructionsFilename)
	switch agent {
	case "opencode":
		return sandbox.OpenCodeStorageSetup() + " && " + openCodeStateSetup(session.WorkspacePath) + " && exec opencode"
	case "claude":
		return claudeStartCommand(instructionsPath, claudeRemoteName(session, nil), choice.model, choice.effort)
	case "codex":
		return codexStartCommand(instructionsPath)
	}
	return "exec " + terminalShellQuote(agent)
}

// claudeStartCommand starts Claude Code with Anvil's sandbox instructions in its
// system prompt (they live in .git so they never land in the repository). If
// Claude Code already has a conversation for this workspace, for example after
// the sandbox restarted, it continues that conversation. Remote Control is
// started with the session so it can be continued from the Claude app. The
// session runs in auto permission mode, overriding the bypassPermissions
// default that the sandbox template's settings.json sets. Older Claude Code
// versions without these flags would refuse to start, so each is only passed
// when supported. The Remote Control session is named after the Anvil
// workspace (and session), so it is easy to find in the Claude app; versions
// too old to take a name get an unnamed one.
func claudeStartCommand(instructionsPath, remoteName, model, effort string) string {
	return claudeStartCommandWithPrompt(instructionsPath, "", remoteName, model, effort)
}

// claudeStartCommandWithPrompt is claudeStartCommand that gives a new
// conversation its first instruction (sessions started with a task).
// model and effort are passed at every start, as Claude Code keeps neither
// when it continues a conversation; effort only to versions that take it.
func claudeStartCommandWithPrompt(instructionsPath, prompt, remoteName, model, effort string) string {
	choice := ""
	if model != "" {
		choice += `set -- "$@" --model ` + terminalShellQuote(model) + `; `
	}
	if effort != "" {
		choice += `if printf '%s' "$anvil_claude_help" | grep -q -- --effort; then set -- "$@" --effort ` + terminalShellQuote(effort) + `; fi; `
	}
	first := "set --"
	if strings.TrimSpace(prompt) != "" {
		first = "set -- " + terminalShellQuote(prompt)
	}
	return `anvil_rc_name=` + terminalShellQuote(remoteName) + `; ` +
		`anvil_claude_projects="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/$(pwd | sed 's/[^A-Za-z0-9]/-/g')"; ` +
		claudeKeepConversations(filepath.Join(filepath.Dir(instructionsPath), "anvil-claude", "projects")) +
		`if ls "$anvil_claude_projects"/*.jsonl >/dev/null 2>&1; then set -- --continue; else ` + first + `; fi; ` +
		`anvil_claude_help="$(claude --help 2>/dev/null)"; ` +
		`if printf '%s' "$anvil_claude_help" | grep -q -- --remote-control; then ` +
		`if [ -n "$anvil_rc_name" ] && printf '%s' "$anvil_claude_help" | grep -q -- --remote-control-session-name-prefix; then set -- "$@" --remote-control "$anvil_rc_name"; else set -- "$@" --remote-control; fi; fi; ` +
		`if printf '%s' "$anvil_claude_help" | grep -q '"auto"'; then set -- "$@" --permission-mode auto; fi; ` +
		choice +
		claudeStateSetup +
		`exec claude "$@" --append-system-prompt "$(cat ` + terminalShellQuote(instructionsPath) + ` 2>/dev/null)"`
}

// claudeKeepConversations keeps Claude Code's conversations for the directory
// it starts in, in keep: a folder of the workspace's .git on the host. The
// sandbox's own ~/.claude/projects is a volume of the sandbox, which goes when
// the sandbox is removed, as it is when the workspace sleeps; the next start
// then found no conversation to continue and began a new one. The folder for
// this directory becomes a link to keep, after anything already in it has been
// copied there; a file keep already has is only replaced by a newer one (or,
// where cp can't compare, never). When that fails, Claude Code keeps it in the
// sandbox as before.
func claudeKeepConversations(keep string) string {
	return `anvil_claude_keep=` + terminalShellQuote(keep) + `"/$(basename "$anvil_claude_projects")"; ` +
		`if mkdir -p "$anvil_claude_keep" "$(dirname "$anvil_claude_projects")" 2>/dev/null; then ` +
		`if [ -d "$anvil_claude_projects" ] && [ ! -L "$anvil_claude_projects" ]; then ` +
		`{ cp -au "$anvil_claude_projects"/. "$anvil_claude_keep"/ 2>/dev/null || cp -an "$anvil_claude_projects"/. "$anvil_claude_keep"/ 2>/dev/null; } && rm -rf "$anvil_claude_projects"; fi; ` +
		`if [ ! -e "$anvil_claude_projects" ] || [ -L "$anvil_claude_projects" ]; then ln -sfn "$anvil_claude_keep" "$anvil_claude_projects" 2>/dev/null; fi; fi; `
}

// codexStartCommand starts Codex with Anvil's sandbox instructions as developer
// instructions. If Codex already has a conversation for this directory, for
// example after the sandbox restarted, it resumes the latest one. Remote control
// is started in the background so the ChatGPT app can pair with the sandbox
// (see pairCodexRemote); it needs a ChatGPT sign-in and fails quietly without
// one. Older Codex versions without these commands start normally.
func codexStartCommand(instructionsPath string) string {
	return codexStartCommandWithPrompt(instructionsPath, "")
}

// codexStartCommandWithPrompt is codexStartCommand that gives a new
// conversation its first instruction (sessions started with a task).
func codexStartCommandWithPrompt(instructionsPath string, prompt string) string {
	first := "set --"
	if strings.TrimSpace(prompt) != "" {
		first = "set -- " + terminalShellQuote(prompt)
	}
	instructions := ""
	if data, err := safefs.ReadGitFile(instructionsPath, 1<<20); err == nil && len(bytes.TrimSpace(data)) > 0 {
		// A JSON string is a valid TOML basic string, which -c parses.
		if encoded, err := json.Marshal(string(data)); err == nil {
			instructions = " -c " + terminalShellQuote("developer_instructions="+string(encoded))
		}
	}
	return codexRemoteControlStart + " " +
		`anvil_codex_sessions="${CODEX_HOME:-$HOME/.codex}/sessions"; ` +
		`if codex resume --help >/dev/null 2>&1 && grep -rqsF "\"cwd\":\"$(pwd)\"" "$anvil_codex_sessions"; then set -- resume --last; else ` + first + `; fi; ` +
		codexStateSetup +
		`exec codex` + instructions + ` "$@"`
}

// codexRemoteControlStart turns on Codex remote control in the sandbox's Codex
// app-server daemon without blocking the terminal.
const codexRemoteControlStart = `if codex remote-control --help >/dev/null 2>&1; then ` +
	`(codex app-server daemon enable-remote-control >/dev/null 2>&1; codex remote-control start >/dev/null 2>&1) </dev/null & fi;`

func (s *Server) pumpTerminal(process *terminalProcess) {
	buffer := make([]byte, 32*1024)
	var noise sbxNoiseFilter
	for {
		n, err := process.pty.Read(buffer)
		if n > 0 {
			if data := noise.filter(string(buffer[:n])); data != "" {
				process.broadcast(data)
				// Output means the agent or a command is working.
				s.touchSession(strings.SplitN(process.key, ":", 2)[0])
			}
		}
		if err != nil {
			break
		}
	}
	_ = process.command.Wait()
	_ = process.pty.Close()
	process.finish("\r\n\x1b[90m[process exited — reopen the terminal tab to start a new one]\x1b[0m\r\n" + terminalExitedMarker)
	s.terminalsMu.Lock()
	if s.terminals[process.key] == process {
		delete(s.terminals, process.key)
	}
	s.terminalsMu.Unlock()
}

func (p *terminalProcess) attach() (*terminalClient, string) {
	return p.addClient(false)
}

// watch attaches a client that only looks. Its replay starts with the
// terminal's size.
func (p *terminalProcess) watch() (*terminalClient, string) {
	return p.addClient(true)
}

func (p *terminalProcess) addClient(watching bool) (*terminalClient, string) {
	client := &terminalClient{output: make(chan string, 1024), watching: watching}
	p.mu.Lock()
	defer p.mu.Unlock()
	replay := string(p.scrollback)
	if watching {
		replay = terminalSizeMarker(p.size) + replay
	}
	if p.exited {
		client.close()
		return client, replay
	}
	p.clients[client] = struct{}{}
	return client, replay
}

func (p *terminalProcess) detach(client *terminalClient) {
	p.mu.Lock()
	delete(p.clients, client)
	p.mu.Unlock()
	client.close()
}

// resize changes the terminal's size and tells the clients watching it.
func (p *terminalProcess) resize(size pty.Winsize) {
	_ = pty.Setsize(p.pty, &size)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.size == size {
		return
	}
	p.size = size
	for client := range p.clients {
		if client.watching {
			client.send(terminalSizeMarker(size))
		}
	}
}

func (p *terminalProcess) broadcast(data string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scrollback = appendScrollback(p.scrollback, data)
	now := time.Now()
	if p.workingSince.IsZero() || now.Sub(p.lastOutput) >= terminalWorkingWindow {
		p.workingSince = now
	}
	// Adding len/τ to an exponential average with time constant τ keeps its
	// steady value equal to the bytes per second.
	tau := terminalActivityHalfLife.Seconds() / math.Ln2
	p.activity = p.outputRate(now) + float64(len(data))/tau
	p.activityAt = now
	p.lastOutput = now
	p.noteOutput(data, now)
	for client := range p.clients {
		if !client.send(data) {
			// A client that cannot keep up is dropped; it reconnects and replays.
			delete(p.clients, client)
			client.close()
		}
	}
}

func (p *terminalProcess) finish(message string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exited {
		return
	}
	p.exited = true
	p.scrollback = appendScrollback(p.scrollback, message)
	for client := range p.clients {
		client.send(message)
		client.close()
	}
	p.clients = map[*terminalClient]struct{}{}
	close(p.done)
}

// cursorLinePattern moves the cursor to another line.
var cursorLinePattern = regexp.MustCompile(`\x1b\[[0-9;]*[ABEFHf]`)

// recentScreen approximates the bottom of the screen from the latest output,
// for a sandbox without tmux to ask: escape sequences are dropped and a line
// keeps what was written after its last carriage return. Full-screen redraws
// repeat earlier frames above the last one, which promptFromScreen's last 24
// lines leave out.
func (p *terminalProcess) recentScreen() string {
	p.mu.Lock()
	tail := p.scrollback
	if len(tail) > 16*1024 {
		tail = tail[len(tail)-16*1024:]
	}
	text := string(tail)
	p.mu.Unlock()
	// Moving the cursor to another line starts a new one.
	text = cursorLinePattern.ReplaceAllString(text, "\n")
	text = stripANSI(strings.ReplaceAll(text, "\r\n", "\n"))
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if cut := strings.LastIndexByte(line, '\r'); cut >= 0 {
			lines[i] = line[cut+1:]
		}
	}
	return strings.Join(lines, "\n")
}

func (p *terminalProcess) hasExited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exited
}

func (p *terminalProcess) kill() {
	if p.command.Process != nil {
		_ = p.command.Process.Kill()
	}
	_ = p.pty.Close()
}

// sbxRefreshLockWarning is printed by every sbx command that times out waiting
// for the sbx daemon's Docker Hub refresh lock. It is harmless (the command
// still runs), but sbx exec writes it into the terminal, where it looks like
// output from the user's shell.
const sbxRefreshLockWarning = "WARN: docker hub refresh lock held by another process: context deadline exceeded"

var (
	sbxRefreshLockPattern = regexp.MustCompile(`(?:\x1b\[[0-9;]*m)*WARN(?:\x1b\[[0-9;]*m)*:? *docker hub refresh lock held by another process: context deadline exceeded(?:\x1b\[[0-9;]*m)*\r?\n?`)
	sgrPattern            = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	partialEscapePattern  = regexp.MustCompile(`\x1b(?:\[[0-9;]*)?$`)
)

func stripSBXTerminalNoise(data string) string {
	if !strings.Contains(data, "docker hub refresh lock") {
		return data
	}
	return sbxRefreshLockPattern.ReplaceAllString(data, "")
}

// sbxNoiseFilter strips the refresh-lock warning even when a pty read splits
// it in two: a tail that could be the start of the warning is held back and
// joined with the next read.
type sbxNoiseFilter struct{ pending string }

func (f *sbxNoiseFilter) filter(chunk string) string {
	data := stripSBXTerminalNoise(f.pending + chunk)
	f.pending = ""
	searchFrom := len(data) - len(sbxRefreshLockWarning) - 32
	if searchFrom < 0 {
		searchFrom = 0
	}
	for i := searchFrom; i < len(data); i++ {
		if data[i] != 'W' && data[i] != 0x1b {
			continue
		}
		tail := data[i:]
		plain := partialEscapePattern.ReplaceAllString(sgrPattern.ReplaceAllString(tail, ""), "")
		colored := len(plain) != len(tail)
		if plain != "" && strings.HasPrefix(sbxRefreshLockWarning, plain) && (len(plain) >= 4 || colored) {
			f.pending = tail
			return data[:i]
		}
	}
	return data
}

// appendScrollback keeps the newest output within the limit, starting the kept
// part at a line break so replay does not begin inside an escape sequence.
func appendScrollback(buffer []byte, data string) []byte {
	buffer = append(buffer, data...)
	if len(buffer) <= terminalScrollbackLimit {
		return buffer
	}
	trimmed := buffer[len(buffer)-terminalScrollbackLimit:]
	if index := bytes.IndexByte(trimmed, '\n'); index >= 0 && index < len(trimmed)-1 {
		trimmed = trimmed[index+1:]
	}
	return append([]byte(nil), trimmed...)
}

// closeSessionTerminals ends a session's terminal processes, for example when
// its sandbox stops, restarts or is deleted.
func (s *Server) closeSessionTerminals(id string) {
	s.cancelCodexLogin(id)
	s.terminalsMu.Lock()
	var processes []*terminalProcess
	for key, process := range s.terminals {
		// The workspace's own terminals and those of its sessions.
		if key == terminalKey(id, false) || key == terminalKey(id, true) || strings.HasPrefix(key, terminalKey(id, false)+":") || strings.HasPrefix(key, terminalKey(id, true)+":") {
			processes = append(processes, process)
			delete(s.terminals, key)
		}
	}
	s.terminalsMu.Unlock()
	for _, process := range processes {
		process.kill()
	}
}

func terminalExecArgs(session *Session, id string, agent string, startCommand string) []string {
	args := []string{"exec"}
	if agent == "opencode" {
		model := strings.TrimSpace(session.Model)
		if model == "" {
			model = firstEnv("ANVIL_MODEL", config.DefaultModel)
		}
		instructionsPath := filepath.Join(session.WorkspacePath, ".git", workspace.AgentInstructionsFilename)
		args = append(args, "--env", "ANVIL_OPENCODE_DATA_HOME="+sandbox.OpenCodeDataHome(session.WorkspacePath))
		args = append(args, "--env", sandbox.OpenCodeConfigEnv(model, "", instructionsPath))
		if apiKey := sandbox.ConfiguredOpenAIAPIKey(); apiKey != "" {
			args = append(args, "--env", "OPENAI_API_KEY")
		}
	}
	if session.DebugEnabled {
		args = append(args, "--env", "ANVIL_JDWP=1")
	}
	args = append(args, "-it", "anvil-"+id, "--", "sh", "-lc", "cd "+terminalShellQuote(session.WorkspacePath)+" && "+startCommand)
	return args
}

func terminalShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
