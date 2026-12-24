package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"anvil/internal/safefs"
)

// The chat view shows a Claude Code session as a conversation instead of a
// terminal. Claude Code keeps running in its tmux session, so the terminal,
// Remote Control and the Claude app work as before: the chat reads the
// transcript Claude Code writes in the sandbox, and what is typed in the chat
// goes into that same tmux session, as if it was typed in the terminal.

const (
	// chatReadLimit is how much of the transcript one request reads; the
	// dashboard asks again for the rest.
	chatReadLimit = 2 << 20
	// chatTailLimit is how much of the end of a conversation the chat shows
	// first; earlier parts are read when asked for.
	chatTailLimit = 384 << 10
	// chatTextLimit and chatDetailLimit keep large tool output out of the page.
	chatTextLimit   = 20000
	chatDetailLimit = 4000
	chatInputLimit  = 100000
)

// chatItem is one entry of the conversation.
type chatItem struct {
	ID string `json:"id"`
	// Role is user, assistant, tool (a tool call), result (a tool's answer) or
	// system (command output, interruptions).
	Role string `json:"role"`
	Text string `json:"text,omitempty"`
	// Tool, Summary and Detail describe a tool call: its name, a one-line
	// summary such as the command or file, and the full command or change.
	Tool    string `json:"tool,omitempty"`
	Summary string `json:"summary,omitempty"`
	Detail  string `json:"detail,omitempty"`
	// ToolUseID links a tool call and its result.
	ToolUseID string `json:"toolUseId,omitempty"`
	IsError   bool   `json:"isError,omitempty"`
	Time      string `json:"time,omitempty"`
	// Questions are what an AskUserQuestion call asks, so the chat can offer
	// the choices without reading them off the screen.
	Questions []chatQuestion `json:"questions,omitempty"`
}

type chatQuestion struct {
	Question    string               `json:"question"`
	Header      string               `json:"header,omitempty"`
	MultiSelect bool                 `json:"multiSelect,omitempty"`
	Options     []chatQuestionOption `json:"options"`
}

type chatQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// askedQuestions reads the questions of an AskUserQuestion call. Claude Code
// numbers the options from 1 in this order.
func askedQuestions(raw json.RawMessage) []chatQuestion {
	var input struct {
		Questions []chatQuestion `json:"questions"`
	}
	if json.Unmarshal(raw, &input) != nil {
		return nil
	}
	var questions []chatQuestion
	for _, question := range input.Questions {
		if strings.TrimSpace(question.Question) == "" || len(question.Options) == 0 || len(question.Options) > 8 {
			continue
		}
		question.Question = truncateChat(question.Question, chatTextLimit)
		for i := range question.Options {
			question.Options[i].Label = truncateChat(question.Options[i].Label, 200)
			question.Options[i].Description = truncateChat(question.Options[i].Description, 500)
		}
		questions = append(questions, question)
	}
	return questions
}

type chatOption struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

type chatResponse struct {
	// File and Offset are passed back to read on from where this read ended.
	File   string `json:"file,omitempty"`
	Offset int64  `json:"offset"`
	// Reset means the items replace what was read before: Claude Code started
	// a new conversation (/clear) or the transcript was rewritten.
	Reset bool       `json:"reset,omitempty"`
	More  bool       `json:"more,omitempty"`
	Items []chatItem `json:"items"`
	// Start is where in the file the items begin: with reset, the earliest
	// one the chat has. Earlier items are read with before=Start.
	Start int64 `json:"start"`
	// State is working, waiting or idle when the agent reports it.
	State      string `json:"state,omitempty"`
	WaitingFor string `json:"waitingFor,omitempty"`
	// Screen and Options are the bottom of the terminal while the agent waits,
	// with the numbered choices of a permission prompt or question.
	Screen  string       `json:"screen,omitempty"`
	Options []chatOption `json:"options,omitempty"`
}

type chatTarget struct {
	session *Session
	thread  *Thread
	// kind is the tmux session, dir where Claude Code runs.
	kind, dir string
}

// chatTargetFor finds the Claude Code agent a chat request is for.
func (s *Server) chatTargetFor(r *http.Request, threadID string) (*chatTarget, int, string) {
	return s.chatTargetIn(r.PathValue("id"), threadID)
}

func (s *Server) chatTargetIn(sessionID, threadID string) (*chatTarget, int, string) {
	session := s.sessionSnapshot(sessionID)
	if session == nil || session.Status == "deleted" {
		return nil, http.StatusNotFound, "session not found"
	}
	target := &chatTarget{session: session, kind: "agent", dir: session.WorkspacePath}
	agent := session.Agent
	if threadID != "" {
		if validThreadID(threadID) != nil {
			return nil, http.StatusBadRequest, "invalid session"
		}
		_, thread := s.findThread(session.ID, threadID)
		if thread == nil {
			return nil, http.StatusNotFound, "session not found"
		}
		target.thread, target.kind, target.dir = thread, threadAgentKind(thread.ID), thread.Path
		if thread.Agent != "" {
			agent = thread.Agent
		} else if agent == "" {
			agent = "claude"
		}
	} else if session.Mode != "terminal" {
		return nil, http.StatusConflict, errAgentNoTerminal.Error()
	}
	if agent != "claude" {
		return nil, http.StatusConflict, "the chat view is only available for Claude Code"
	}
	if session.Status != "running" || session.Sandbox == nil || session.WorkspacePath == "" || target.dir == "" {
		return nil, http.StatusConflict, errAgentNotRunning.Error()
	}
	return target, 0, ""
}

// agentChatHandler is GET /sessions/{id}/agent/chat?thread=&file=&offset=.
// A first read, or one of another conversation, starts near the end. With
// before=<start>, it reads the part of file just before start instead.
func (s *Server) agentChatHandler(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	target, status, message := s.chatTargetFor(r, query.Get("thread"))
	if target == nil {
		writeError(w, status, message)
		return
	}
	file := query.Get("file")
	if file != "" && !validTranscriptPath(file) {
		file = ""
	}
	offset, _ := strconv.ParseInt(query.Get("offset"), 10, 64)
	before, _ := strconv.ParseInt(query.Get("before"), 10, 64)
	if offset < 0 || file == "" {
		offset = 0
	}
	if before < 0 || file == "" {
		before = 0
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	recorded := readTranscriptRecord(transcriptRecordPath(target.session.WorkspacePath, target.kind))
	output, err := s.codexRunner()(ctx, "exec", sandboxNameFor(target.session), "--", "sh", "-lc", transcriptReadScript(recorded, target.dir, file, offset, chatTailLimit, before))
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not read the conversation: "+err.Error())
		return
	}
	response := transcriptReadResponse(output, file, offset, before, target.dir)
	if before > 0 {
		// Only the earlier items; the chat keeps reading on as before.
		writeJSON(w, http.StatusOK, response)
		return
	}
	report, reported := readAgentReport(agentStatePath(target.session.WorkspacePath, target.kind))
	if process := s.chatProcess(target); process != nil {
		process.mu.Lock()
		if process.startupDialog(report, reported) {
			report, reported = agentReport{state: "waiting", reason: "startup"}, true
		}
		process.mu.Unlock()
	}
	if process := s.chatProcess(target); (process != nil && process.hasExited()) || (process == nil && !reported && agentStartedAt(target.session.WorkspacePath, target.kind).IsZero()) {
		// What it reported last says nothing about an agent that is gone.
		response.State, reported = "not-started", false
	}
	if reported {
		response.State, response.WaitingFor = report.state, report.reason
		if report.state == "waiting" {
			screen, err := s.codexRunner()(ctx, "exec", sandboxNameFor(target.session), "--", "sh", "-c", "tmux -L anvil capture-pane -p -J -t "+tmuxPane(target.kind)+" 2>/dev/null; true")
			text := string(screen)
			if err != nil || strings.TrimSpace(stripSBXTerminalNoise(text)) == "" {
				// No tmux in the sandbox: read the end of the agent's output instead.
				text = ""
				if process := s.chatProcess(target); process != nil {
					text = process.recentScreen()
				}
			}
			response.Screen, response.Options = promptFromScreen(text)
		}
	}
	writeJSON(w, http.StatusOK, response)
}

// transcriptReadResponse turns what transcriptReadScript printed into the
// chat's answer for a read asked from file at offset, or before before.
func transcriptReadResponse(output []byte, file string, offset, before int64, dir string) chatResponse {
	response := chatResponse{Items: []chatItem{}}
	header, body, ok := bytes.Cut(output, []byte("\n"))
	fields := strings.SplitN(string(header), " ", 5)
	if !ok || !bytes.HasPrefix(header, []byte("ANVIL-TRANSCRIPT ")) || len(fields) != 5 {
		response.Reset = file != "" && before == 0
		return response
	}
	size, _ := strconv.ParseInt(fields[1], 10, 64)
	start, _ := strconv.ParseInt(fields[2], 10, 64)
	end, _ := strconv.ParseInt(fields[3], 10, 64)
	response.File = fields[4]
	earlier := before > 0 && response.File == file && end == before
	if before > 0 && !earlier {
		// The conversation changed; the next ordinary read says so.
		response.File = file
		return response
	}
	// A read that does not go on from where the last one ended can start in
	// the middle of a line, which is left out.
	if start > 0 && (earlier || response.File != file || start != offset) {
		if cut := bytes.IndexByte(body, '\n'); cut >= 0 {
			body, start = body[cut+1:], start+int64(cut)+1
		} else if earlier {
			body = nil // inside one long line; the next read goes on before it
		} else {
			body, start = nil, start+int64(len(body))
		}
	}
	response.Start = start
	if dir == "" {
		dir = transcriptCwd(body)
	}
	if earlier {
		response.Offset = offset
		response.Items = parseClaudeTranscript(body, dir)
		return response
	}
	response.Reset = response.File != file || start != offset
	consumed := wholeLines(body)
	response.Offset = start + int64(consumed)
	response.More = response.Offset < size
	response.Items = parseClaudeTranscript(body[:consumed], dir)
	return response
}

// transcriptCwd is the directory Claude Code ran in, from the first
// transcript line that names it.
func transcriptCwd(data []byte) string {
	for _, raw := range bytes.Split(data, []byte("\n")) {
		var line struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal(raw, &line) == nil && line.Cwd != "" {
			return line.Cwd
		}
	}
	return ""
}

// transcriptReadScript prints "ANVIL-TRANSCRIPT <size> <start> <end> <path>"
// and the transcript from start to end. The transcript is the one Claude
// Code's hooks recorded, or else the newest one for the directory it runs in
// (any directory when dir is empty). In the same file, while it has not
// shrunk, it reads on from offset, or with before the part before that; else
// it starts at the last tail bytes (from the start when tail is 0).
func transcriptReadScript(recorded, dir, file string, offset, tail, before int64) string {
	projects := `"$d"/*.jsonl`
	if dir == "" {
		projects = `"${CLAUDE_CONFIG_DIR:-$HOME/.claude}"/projects/*/*.jsonl`
	}
	number := func(n int64) string { return strconv.FormatInt(n, 10) }
	limit := strconv.Itoa(chatReadLimit)
	return `f=` + terminalShellQuote(recorded) + `; ` +
		`if [ -z "$f" ] || [ ! -f "$f" ]; then ` +
		`d="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/$(printf '%s' ` + terminalShellQuote(dir) + ` | sed 's/[^A-Za-z0-9]/-/g')"; ` +
		`f=$(ls -t ` + projects + ` 2>/dev/null | head -n 1); fi; ` +
		`[ -n "$f" ] && [ -f "$f" ] || exit 0; ` +
		`size=$(wc -c <"$f" | tr -d ' '); off=-1; end=$size; ` +
		`if [ "$f" = ` + terminalShellQuote(file) + ` ]; then ` +
		`if [ ` + number(before) + ` -gt 0 ] && [ ` + number(before) + ` -le "$size" ]; then end=` + number(before) + `; off=$((end > ` + limit + ` ? end - ` + limit + ` : 0)); ` +
		`elif [ ` + number(before) + ` -eq 0 ] && [ ` + number(offset) + ` -le "$size" ]; then off=` + number(offset) + `; fi; fi; ` +
		`if [ "$off" -lt 0 ]; then off=0; if [ ` + number(tail) + ` -gt 0 ] && [ "$size" -gt ` + number(tail) + ` ]; then off=$((size - ` + number(tail) + `)); fi; fi; ` +
		`n=$((end - off)); if [ "$n" -gt ` + limit + ` ]; then n=` + limit + `; fi; ` +
		`printf 'ANVIL-TRANSCRIPT %s %s %s %s\n' "$size" "$off" "$end" "$f"; ` +
		`tail -c +$((off + 1)) "$f" | head -c "$n"`
}

func transcriptRecordPath(workspacePath, kind string) string {
	return filepath.Join(workspacePath, ".git", "anvil-terminal", kind+".transcript")
}

// readTranscriptRecord reads the transcript path Claude Code's hooks recorded.
// The sandbox can put anything there, so it has to look like one.
func readTranscriptRecord(path string) string {
	data, err := safefs.ReadGitFile(path, 4096)
	if err != nil {
		return ""
	}
	if recorded := strings.TrimSpace(string(data)); validTranscriptPath(recorded) {
		return recorded
	}
	return ""
}

func validTranscriptPath(path string) bool {
	if len(path) > 1024 || !filepath.IsAbs(path) || filepath.Clean(path) != path || !strings.HasSuffix(path, ".jsonl") || !strings.Contains(path, "/projects/") {
		return false
	}
	return strings.IndexFunc(path, unicode.IsControl) < 0
}

type transcriptLine struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	UUID        string `json:"uuid"`
	Timestamp   string `json:"timestamp"`
	IsMeta      bool   `json:"isMeta"`
	IsSidechain bool   `json:"isSidechain"`
	Message     *struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type transcriptBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// parseClaudeTranscript turns Claude Code's transcript lines into chat items.
// Lines it doesn't know (summaries, file snapshots, newer kinds) are skipped,
// and so are subagents' own conversations and Claude Code's hidden messages.
func parseClaudeTranscript(data []byte, dir string) []chatItem {
	items := []chatItem{}
	for _, raw := range bytes.Split(data, []byte("\n")) {
		var line transcriptLine
		if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &line) != nil || line.IsMeta || line.IsSidechain {
			continue
		}
		base := chatItem{Time: line.Timestamp}
		add := func(index int, item chatItem) {
			item.ID = fmt.Sprintf("%s:%d", line.UUID, index)
			if item.Time == "" {
				item.Time = base.Time
			}
			items = append(items, item)
		}
		if line.Type == "system" && line.Subtype == "compact_boundary" {
			add(0, chatItem{Role: "system", Text: "Conversation compacted"})
			continue
		}
		if (line.Type != "user" && line.Type != "assistant") || line.Message == nil {
			continue
		}
		var text string
		if json.Unmarshal(line.Message.Content, &text) == nil {
			if item, ok := userTextItem(text); ok && line.Type == "user" {
				add(0, item)
			} else if line.Type == "assistant" && strings.TrimSpace(text) != "" {
				add(0, chatItem{Role: "assistant", Text: truncateChat(text, chatTextLimit)})
			}
			continue
		}
		var blocks []transcriptBlock
		if json.Unmarshal(line.Message.Content, &blocks) != nil {
			continue
		}
		for index, block := range blocks {
			switch block.Type {
			case "text":
				if line.Type == "assistant" {
					if strings.TrimSpace(block.Text) != "" {
						add(index, chatItem{Role: "assistant", Text: truncateChat(block.Text, chatTextLimit)})
					}
				} else if item, ok := userTextItem(block.Text); ok {
					add(index, item)
				}
			case "image":
				if line.Type == "user" {
					add(index, chatItem{Role: "user", Text: "[image]"})
				}
			case "tool_use":
				summary, detail := describeToolUse(block.Name, block.Input, dir)
				item := chatItem{Role: "tool", Tool: block.Name, Summary: summary, Detail: detail, ToolUseID: block.ID}
				if block.Name == "AskUserQuestion" {
					item.Questions = askedQuestions(block.Input)
				}
				add(index, item)
			case "tool_result":
				add(index, chatItem{Role: "result", ToolUseID: block.ToolUseID, Text: truncateChat(toolResultText(block.Content), chatDetailLimit), IsError: block.IsError})
			}
		}
	}
	return items
}

var (
	commandNamePattern = regexp.MustCompile(`(?s)<command-name>(.*?)</command-name>`)
	commandArgsPattern = regexp.MustCompile(`(?s)<command-args>(.*?)</command-args>`)
	taggedTextPattern  = regexp.MustCompile(`(?s)^<(local-command-stdout|local-command-stderr|bash-input|bash-stdout|bash-stderr)>(.*?)</(?:local-command-stdout|local-command-stderr|bash-input|bash-stdout|bash-stderr)>`)
)

// userTextItem is what someone typed, or what Claude Code shows for a slash
// command or a ! shell command; false for text nobody needs to see.
func userTextItem(text string) (chatItem, bool) {
	text = strings.TrimSpace(text)
	switch {
	case text == "", strings.HasPrefix(text, "<local-command-caveat>"), strings.HasPrefix(text, "<system-reminder>"):
		return chatItem{}, false
	case strings.HasPrefix(text, "[Request interrupted by user"):
		return chatItem{Role: "system", Text: "Interrupted"}, true
	}
	if name := commandNamePattern.FindStringSubmatch(text); name != nil {
		command := strings.TrimSpace(name[1])
		if args := commandArgsPattern.FindStringSubmatch(text); args != nil && strings.TrimSpace(args[1]) != "" {
			command += " " + strings.TrimSpace(args[1])
		}
		return chatItem{Role: "user", Text: command}, true
	}
	if tagged := taggedTextPattern.FindStringSubmatch(text); tagged != nil {
		body := strings.TrimSpace(tagged[2])
		if tagged[1] == "bash-input" {
			return chatItem{Role: "user", Text: "! " + body}, true
		}
		if body == "" {
			return chatItem{}, false
		}
		return chatItem{Role: "system", Text: truncateChat(stripANSI(body), chatDetailLimit)}, true
	}
	return chatItem{Role: "user", Text: truncateChat(text, chatTextLimit)}, true
}

// describeToolUse gives a tool call a one-line summary and, where it helps, the
// full command or change.
func describeToolUse(name string, raw json.RawMessage, dir string) (string, string) {
	var input map[string]any
	_ = json.Unmarshal(raw, &input)
	str := func(key string) string { value, _ := input[key].(string); return value }
	path := func() string {
		file := str("file_path")
		if file == "" {
			file = str("notebook_path")
		}
		if relative, err := filepath.Rel(dir, file); err == nil && dir != "" && !strings.HasPrefix(relative, "..") {
			return relative
		}
		return file
	}
	switch name {
	case "Bash":
		command := str("command")
		summary := str("description")
		if summary == "" {
			summary = firstLine(command, 200)
		}
		return summary, truncateChat(command, chatDetailLimit)
	case "Read":
		return path(), ""
	case "Write":
		return path(), truncateChat(str("content"), chatDetailLimit)
	case "Edit":
		return path(), truncateChat(editDiff(str("old_string"), str("new_string")), chatDetailLimit)
	case "MultiEdit":
		var diff strings.Builder
		edits, _ := input["edits"].([]any)
		for _, edit := range edits {
			if fields, ok := edit.(map[string]any); ok {
				old, _ := fields["old_string"].(string)
				replacement, _ := fields["new_string"].(string)
				diff.WriteString(editDiff(old, replacement) + "\n")
			}
		}
		return path(), truncateChat(strings.TrimSpace(diff.String()), chatDetailLimit)
	case "NotebookEdit":
		return path(), truncateChat(str("new_source"), chatDetailLimit)
	case "Grep", "Glob":
		summary := str("pattern")
		if where := str("path"); where != "" {
			summary += " in " + where
		}
		return summary, ""
	case "WebFetch":
		return str("url"), ""
	case "WebSearch":
		return str("query"), ""
	case "Task", "Agent":
		return str("description"), truncateChat(str("prompt"), chatDetailLimit)
	case "TodoWrite":
		var list strings.Builder
		todos, _ := input["todos"].([]any)
		for _, todo := range todos {
			fields, _ := todo.(map[string]any)
			content, _ := fields["content"].(string)
			status, _ := fields["status"].(string)
			mark := "☐"
			switch status {
			case "completed":
				mark = "☑"
			case "in_progress":
				mark = "◐"
			}
			list.WriteString(mark + " " + content + "\n")
		}
		return fmt.Sprintf("%d tasks", len(todos)), strings.TrimSpace(list.String())
	case "AskUserQuestion":
		var asked []string
		questions, _ := input["questions"].([]any)
		for _, question := range questions {
			if fields, ok := question.(map[string]any); ok {
				if text, _ := fields["question"].(string); text != "" {
					asked = append(asked, text)
				}
			}
		}
		return strings.Join(asked, " · "), ""
	case "ExitPlanMode":
		return "Plan ready", truncateChat(str("plan"), chatTextLimit)
	}
	if len(raw) == 0 || string(raw) == "{}" || string(raw) == "null" {
		return "", ""
	}
	return truncateChat(string(raw), 200), ""
}

func editDiff(old, replacement string) string {
	var diff strings.Builder
	for _, line := range strings.Split(old, "\n") {
		diff.WriteString("- " + line + "\n")
	}
	for _, line := range strings.Split(replacement, "\n") {
		diff.WriteString("+ " + line + "\n")
	}
	return strings.TrimRight(diff.String(), "\n")
}

// toolResultText is a tool result's text: a string, or text blocks.
func toolResultText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return stripANSI(text)
	}
	var blocks []transcriptBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, block := range blocks {
		switch block.Type {
		case "text":
			parts = append(parts, block.Text)
		case "image":
			parts = append(parts, "[image]")
		}
	}
	return stripANSI(strings.Join(parts, "\n"))
}

func stripANSI(text string) string {
	return ansiPattern.ReplaceAllString(text, "")
}

func truncateChat(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8Start(text[cut]) {
		cut--
	}
	return text[:cut] + "\n… (" + strconv.Itoa(len(text)-cut) + " more characters)"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// promptOptionPattern matches a numbered choice in Claude Code's permission
// prompts and questions, such as "❯ 1. Yes".
var promptOptionPattern = regexp.MustCompile(`^[\s│┃|]*(?:[❯›>]\s*)?([1-9])\.\s+(.+?)[\s│┃|]*$`)

// promptFromScreen returns the bottom of the agent's screen and the numbered
// choices on it, when they count up from 1.
func promptFromScreen(screen string) (string, []chatOption) {
	var lines []string
	for _, line := range strings.Split(stripANSI(screen), "\n") {
		if strings.TrimSpace(strings.Trim(line, " │┃|╭╮╰╯─━")) != "" {
			lines = append(lines, strings.TrimRight(line, " "))
		}
	}
	if len(lines) > 24 {
		lines = lines[len(lines)-24:]
	}
	labels := map[int]string{}
	for _, line := range lines {
		if match := promptOptionPattern.FindStringSubmatch(line); match != nil {
			number, _ := strconv.Atoi(match[1])
			labels[number] = strings.TrimSpace(match[2])
		}
	}
	var options []chatOption
	for number := 1; labels[number] != ""; number++ {
		options = append(options, chatOption{Key: strconv.Itoa(number), Label: labels[number]})
	}
	return strings.Join(lines, "\n"), options
}

// chatKeys are the keys the chat can press in the agent's terminal.
var chatKeys = map[string]string{
	"escape": "Escape", "enter": "Enter", "shift-tab": "BTab", "up": "Up", "down": "Down",
	"1": "1", "2": "2", "3": "3", "4": "4", "5": "5", "6": "6", "7": "7", "8": "8", "9": "9",
}

// agentInputHandler is POST /sessions/{id}/agent/input with {"thread", "text"}
// to send a message, or {"thread", "key"} to press a key such as a prompt's
// choice or Escape.
func (s *Server) agentInputHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Thread string `json:"thread"`
		Text   string `json:"text"`
		Key    string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*chatInputLimit)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	target, status, message := s.chatTargetFor(r, strings.TrimSpace(req.Thread))
	if target == nil {
		writeError(w, status, message)
		return
	}
	if req.Key != "" {
		if _, ok := chatKeys[req.Key]; !ok {
			writeError(w, http.StatusBadRequest, "unknown key")
			return
		}
	} else if strings.TrimSpace(req.Text) == "" {
		writeError(w, http.StatusBadRequest, "nothing to send")
		return
	} else if len(req.Text) > chatInputLimit {
		writeError(w, http.StatusRequestEntityTooLarge, "the message is too long")
		return
	}
	if status, err := s.sendToAgent(r.Context(), target, req.Text, req.Key); err != nil {
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "sent"})
}

// sendToAgent types a message, or presses a key when key is set, in an
// agent's terminal. On an error it returns the HTTP status for it.
func (s *Server) sendToAgent(ctx context.Context, target *chatTarget, text, key string) (int, error) {
	if key == "" {
		if text = pasteText(text); strings.TrimSpace(text) == "" {
			return http.StatusBadRequest, errors.New("nothing to send")
		}
	}
	// One at a time: two messages typed together would become one prompt.
	unlock, err := s.agentLocks.lock(ctx, "type:"+target.session.ID+":"+target.kind)
	if err != nil {
		return http.StatusBadGateway, errors.New("could not reach the agent: something else is being typed to it")
	}
	defer unlock()
	// The terminal Anvil started the agent in takes input at once, with or
	// without tmux in the sandbox; sbx exec is slower and needs tmux.
	if process := s.chatProcess(target); process != nil && !process.hasExited() {
		// Before typing it, as what it redraws can come right away.
		if key != "" {
			s.noteChatKey(target, key)
		}
		if err := typeIntoTerminal(process, text, key); err != nil {
			return http.StatusBadGateway, errors.New("could not reach the agent: " + err.Error())
		}
		s.touchSession(target.session.ID)
		return http.StatusOK, nil
	}
	tmux := "tmux -L anvil "
	pane := tmuxPane(target.kind)
	var script string
	switch {
	case key != "":
		script = tmux + "send-keys -t " + pane + " " + chatKeys[key]
	default:
		// A bracketed paste keeps line breaks in the message instead of sending
		// each line on its own; Enter then sends it.
		encoded := base64.StdEncoding.EncodeToString([]byte(text))
		// A buffer per agent, as agents of one sandbox share the tmux server.
		buffer := terminalShellQuote("anvil-chat-" + target.kind)
		script = "printf '%s' " + terminalShellQuote(encoded) + " | base64 -d | " + tmux + "load-buffer -b " + buffer + " - && " +
			tmux + "paste-buffer -p -d -b " + buffer + " -t " + pane + " && sleep 0.3 && " + tmux + "send-keys -t " + pane + " Enter"
	}
	script = tmux + "has-session -t " + pane + " 2>/dev/null || { echo ANVIL-NO-AGENT; exit 0; }; " + script
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	output, err := s.codexRunner()(ctx, "exec", sandboxNameFor(target.session), "--", "sh", "-c", script)
	if err != nil {
		return http.StatusBadGateway, errors.New("could not reach the agent: " + strings.TrimSpace(string(output)+" "+err.Error()))
	}
	if strings.Contains(string(output), "ANVIL-NO-AGENT") {
		return http.StatusConflict, errors.New("the agent is not running yet; start it and try again")
	}
	if key != "" {
		s.noteChatKey(target, key)
	}
	s.touchSession(target.session.ID)
	return http.StatusOK, nil
}

// chatKeyBytes are what the chat's keys send when typed into the terminal.
var chatKeyBytes = map[string]string{"escape": "\x1b", "enter": "\r", "shift-tab": "\x1b[Z", "up": "\x1b[A", "down": "\x1b[B"}

// chatPasteDelay is the pause between pasting a message and pressing Enter, so
// the agent takes the paste as text before the Enter that sends it.
var chatPasteDelay = 300 * time.Millisecond

// pasteText is a message without control characters other than line breaks and
// tabs. Messages can hold text from a web page (notes), and an escape sequence
// in one could end the paste early and press keys in the agent's terminal.
func pasteText(text string) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	return strings.TrimRight(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text), "\n")
}

// typeIntoTerminal sends a key, or a message from pasteText as a bracketed paste and then
// Enter, through the terminal the agent runs in.
func typeIntoTerminal(process *terminalProcess, text, key string) error {
	if key != "" {
		data, ok := chatKeyBytes[key]
		if !ok {
			data = key
		}
		_, err := io.WriteString(process.pty, data)
		return err
	}
	if _, err := io.WriteString(process.pty, "\x1b[200~"+text+"\x1b[201~"); err != nil {
		return err
	}
	time.Sleep(chatPasteDelay)
	_, err := io.WriteString(process.pty, "\r")
	return err
}

// noteChatKey tells the agent's terminal that a prompt was answered from the
// chat, as it does for keys typed in the terminal (see noteInput).
func (s *Server) noteChatKey(target *chatTarget, key string) {
	process := s.chatProcess(target)
	if process == nil {
		return
	}
	data, ok := map[string]string{"escape": "\x1b", "up": "\x1b[A", "down": "\x1b[B", "shift-tab": "\x1b[Z"}[key]
	if !ok {
		data = key
	}
	process.noteInput(data)
}

// chatProcess is the terminal the chat's agent runs in, if Anvil started it.
func (s *Server) chatProcess(target *chatTarget) *terminalProcess {
	terminalKeyName := terminalKey(target.session.ID, false)
	if target.thread != nil {
		terminalKeyName = threadTerminalKey(target.session.ID, false, target.thread.ID)
	}
	s.terminalsMu.Lock()
	defer s.terminalsMu.Unlock()
	return s.terminals[terminalKeyName]
}
