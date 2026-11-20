package server

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"anvil/internal/config"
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
	done       chan struct{}
}

type terminalClient struct {
	output chan string
	once   sync.Once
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
	if session == nil || session.Sandbox == nil || session.WorkspacePath == "" {
		_ = websocket.Message.Send(ws, "terminal session not found")
		return
	}
	shell := ws.Request().URL.Query().Get("shell") == "true"
	process, err := s.attachTerminalProcess(session, id, shell)
	if err != nil {
		_ = websocket.Message.Send(ws, "start terminal: "+err.Error())
		return
	}
	client, replay := process.attach()
	defer process.detach(client)

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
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
	}()

	for {
		var raw []byte
		if err := websocket.Message.Receive(ws, &raw); err != nil {
			return
		}
		var message terminalMessage
		if json.Unmarshal(raw, &message) == nil && message.Type != "" {
			switch message.Type {
			case "input":
				_, _ = io.WriteString(process.pty, message.Data)
			case "resize":
				if message.Cols > 0 && message.Rows > 0 {
					_ = pty.Setsize(process.pty, &pty.Winsize{Cols: message.Cols, Rows: message.Rows})
				}
			}
			continue
		}
		_, _ = io.WriteString(process.pty, string(raw))
	}
}

// attachTerminalProcess returns the session's running terminal, starting it
// if there is none or the previous one has exited.
func (s *Server) attachTerminalProcess(session *Session, id string, shell bool) (*terminalProcess, error) {
	key := terminalKey(id, shell)
	s.terminalsMu.Lock()
	defer s.terminalsMu.Unlock()
	if s.terminals == nil {
		s.terminals = map[string]*terminalProcess{}
	}
	if existing := s.terminals[key]; existing != nil && !existing.hasExited() {
		return existing, nil
	}
	command := terminalCommand(session, id, shell)
	terminal, err := pty.StartWithSize(command, &pty.Winsize{Cols: 120, Rows: 32})
	if err != nil {
		return nil, err
	}
	process := &terminalProcess{key: key, pty: terminal, command: command, clients: map[*terminalClient]struct{}{}, done: make(chan struct{})}
	s.terminals[key] = process
	go s.pumpTerminal(process)
	return process, nil
}

func terminalCommand(session *Session, id string, shell bool) *exec.Cmd {
	agent := session.Agent
	if agent == "" {
		agent = "opencode"
	}
	startCommand := terminalStartCommand(session, agent, shell)
	command := exec.Command("sbx", terminalExecArgs(session, id, agent, startCommand)...)
	command.Env = os.Environ()
	if agent == "opencode" {
		if apiKey := sandbox.ConfiguredOpenAIAPIKey(); apiKey != "" {
			command.Env = sandbox.WithEnv(command.Env, "OPENAI_API_KEY", apiKey)
		}
	}
	return command
}

func terminalStartCommand(session *Session, agent string, shell bool) string {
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
		return sandbox.OpenCodeStorageSetup() + " && exec opencode"
	case "claude":
		return claudeStartCommand(instructionsPath)
	}
	return "exec " + terminalShellQuote(agent)
}

// claudeStartCommand starts Claude Code with Anvil's sandbox instructions in its
// system prompt (they live in .git so they never land in the repository). If
// Claude Code already has a conversation for this workspace, for example after
// the sandbox restarted, it continues that conversation.
func claudeStartCommand(instructionsPath string) string {
	return `anvil_claude_projects="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/$(pwd | sed 's/[^A-Za-z0-9]/-/g')"; ` +
		`if ls "$anvil_claude_projects"/*.jsonl >/dev/null 2>&1; then set -- --continue; else set --; fi; ` +
		`exec claude "$@" --append-system-prompt "$(cat ` + terminalShellQuote(instructionsPath) + ` 2>/dev/null)"`
}

func (s *Server) pumpTerminal(process *terminalProcess) {
	buffer := make([]byte, 32*1024)
	for {
		n, err := process.pty.Read(buffer)
		if n > 0 {
			process.broadcast(string(buffer[:n]))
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
	client := &terminalClient{output: make(chan string, 1024)}
	p.mu.Lock()
	defer p.mu.Unlock()
	replay := string(p.scrollback)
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

func (p *terminalProcess) broadcast(data string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scrollback = appendScrollback(p.scrollback, data)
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
	s.terminalsMu.Lock()
	var processes []*terminalProcess
	for _, key := range []string{terminalKey(id, false), terminalKey(id, true)} {
		if process := s.terminals[key]; process != nil {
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
