package server

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

func (s *Server) terminal(ws *websocket.Conn) {
	id := strings.TrimPrefix(ws.Request().URL.Path, "/terminal/")
	session := s.sessionSnapshot(id)
	if session == nil || session.Sandbox == nil || session.WorkspacePath == "" {
		_ = websocket.Message.Send(ws, "terminal session not found")
		return
	}
	agent := session.Agent
	if agent == "" {
		agent = "opencode"
	}
	startCommand := "exec " + terminalShellQuote(agent)
	shellMode := ws.Request().URL.Query().Get("shell") == "true"
	if shellMode {
		startCommand = "if command -v bash >/dev/null 2>&1; then exec bash -l; else exec sh -l; fi"
	}
	if agent == "opencode" {
		startCommand = sandbox.OpenCodeStorageSetup() + " && " + startCommand
	}
	command := exec.Command("sbx", terminalExecArgs(session, id, agent, startCommand)...)
	command.Env = os.Environ()
	if agent == "opencode" {
		if apiKey := sandbox.ConfiguredOpenAIAPIKey(); apiKey != "" {
			command.Env = sandbox.WithEnv(command.Env, "OPENAI_API_KEY", apiKey)
		}
	}
	terminal, err := pty.Start(command)
	if err != nil {
		_ = websocket.Message.Send(ws, "start terminal: "+err.Error())
		return
	}
	defer func() {
		_ = terminal.Close()
		if command.Process != nil {
			_ = command.Process.Kill()
		}
	}()

	go func() {
		buffer := make([]byte, 32*1024)
		for {
			n, readErr := terminal.Read(buffer)
			if n > 0 {
				_ = websocket.Message.Send(ws, string(buffer[:n]))
			}
			if readErr != nil {
				return
			}
		}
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
				_, _ = io.WriteString(terminal, message.Data)
			case "resize":
				if message.Cols > 0 && message.Rows > 0 {
					_ = pty.Setsize(terminal, &pty.Winsize{Cols: message.Cols, Rows: message.Rows})
				}
			}
			continue
		}
		_, _ = io.WriteString(terminal, string(raw))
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
