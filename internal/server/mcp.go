package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpPath serves Anvil's tools to MCP clients such as Claude Code. It is not
// "/mcp", which the OpenCode proxy owns.
const mcpPath = "/anvil/mcp"

// mcpEndpoint authenticates MCP requests when ANVIL_MCP_TOKEN is set and then
// hands them to the streamable HTTP handler.
func (s *Server) mcpEndpoint(w http.ResponseWriter, r *http.Request) {
	// With accounts on, the request was already authenticated as a user (an
	// access token, or the legacy shared token as the first admin).
	if token := strings.TrimSpace(os.Getenv("ANVIL_MCP_TOKEN")); token != "" && !s.authEnabled() {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="anvil"`)
			writeError(w, http.StatusUnauthorized, "missing or invalid MCP token")
			return
		}
	}
	s.mcpHandler.ServeHTTP(w, r)
}

const mcpInstructions = "Anvil runs coding agents in isolated sandboxes against Git repositories. Sessions are interactive workspaces (OpenCode chat or a Claude Code terminal); tasks are autonomous runs that validate changes and can open a pull request; schedules run tasks on a cron schedule. Repository URLs come from list_repositories."

func (s *Server) newMCPHandler(api http.Handler) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "anvil", Title: "Anvil", Version: "1"}, &mcp.ServerOptions{Instructions: mcpInstructions})
	tools := &mcpTools{api: api}
	tools.register(server)
	if !s.authEnabled() {
		return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	}
	// Each account gets its own MCP server whose tools act as that account.
	// Tool handlers may run outside the HTTP request, so the user is bound
	// into the tools rather than read from the request context.
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		user := UserFrom(r.Context())
		if user == nil {
			return nil
		}
		if existing, ok := s.mcpServers.Load(user.ID); ok {
			return existing.(*mcp.Server)
		}
		userServer := mcp.NewServer(&mcp.Implementation{Name: "anvil", Title: "Anvil", Version: "1"}, &mcp.ServerOptions{Instructions: mcpInstructions})
		userTools := &mcpTools{api: api, user: user}
		userTools.register(userServer)
		actual, _ := s.mcpServers.LoadOrStore(user.ID, userServer)
		return actual.(*mcp.Server)
	}, nil)
}

type mcpTools struct {
	api  http.Handler
	user *User
}

// call runs a request against Anvil's own HTTP API, so tools share its validation.
func (t *mcpTools) call(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var reader *bytes.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}
	if t.user != nil {
		ctx = withUser(ctx, t.user)
	}
	req := httptest.NewRequestWithContext(ctx, method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	t.api.ServeHTTP(recorder, req)
	return recorder.Code, recorder.Body.Bytes(), nil
}

// result turns an API response into tool output; non-2xx responses become tool errors.
func (t *mcpTools) result(ctx context.Context, method, path string, body any, shape func([]byte) any) (*mcp.CallToolResult, any, error) {
	status, data, err := t.call(ctx, method, path, body)
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}
	if status < 200 || status > 299 {
		message := strings.TrimSpace(string(data))
		var decoded struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &decoded) == nil && decoded.Error != "" {
			message = decoded.Error
		}
		return errorResult(fmt.Sprintf("Anvil returned %d: %s", status, message)), nil, nil
	}
	if len(data) == 0 {
		return textResult("ok"), nil, nil
	}
	if shape != nil {
		return jsonResult(shape(data)), nil, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil, nil
}

func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func errorResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

func jsonResult(value any) *mcp.CallToolResult {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return errorResult(err.Error())
	}
	return textResult(string(encoded))
}

type idInput struct {
	ID string `json:"id" jsonschema:"the session, task or schedule id"`
}

type createSessionInput struct {
	Repo       string `json:"repo" jsonschema:"repository clone URL, from list_repositories"`
	BaseBranch string `json:"baseBranch,omitempty" jsonschema:"branch to start from; defaults to the repository default branch"`
	Agent      string `json:"agent,omitempty" jsonschema:"opencode (chat, default) or claude (Claude Code terminal)"`
	Model      string `json:"model,omitempty" jsonschema:"provider/model for OpenCode sessions"`
	IsMain     bool   `json:"isMain,omitempty" jsonschema:"keep as the repository's Main sandbox"`
}

type sendMessageInput struct {
	SessionID string `json:"sessionId" jsonschema:"Anvil session id of a running OpenCode chat session"`
	Text      string `json:"text" jsonschema:"message for the agent"`
	Model     string `json:"model,omitempty" jsonschema:"provider/model; defaults to the session model"`
}

type getMessagesInput struct {
	SessionID string `json:"sessionId" jsonschema:"Anvil session id"`
	Limit     int    `json:"limit,omitempty" jsonschema:"number of most recent messages, default 10"`
}

type createTaskInput struct {
	Repo               string   `json:"repo" jsonschema:"repository clone URL, from list_repositories"`
	Task               string   `json:"task" jsonschema:"what the agent should do"`
	BaseBranch         string   `json:"baseBranch,omitempty" jsonschema:"branch to start from"`
	Model              string   `json:"model,omitempty" jsonschema:"provider/model"`
	ValidationCommands []string `json:"validationCommands,omitempty" jsonschema:"commands that must pass before publishing, e.g. go test ./..."`
	CreatePR           bool     `json:"createPR,omitempty" jsonschema:"open a pull request when changes pass validation"`
	Timeout            string   `json:"timeout,omitempty" jsonschema:"maximum duration such as 30m"`
}

type createScheduleInput struct {
	createTaskInput
	Name     string `json:"name,omitempty" jsonschema:"display name"`
	Cron     string `json:"cron" jsonschema:"5-field cron expression or @daily/@hourly/@weekly"`
	Timezone string `json:"timezone,omitempty" jsonschema:"IANA time zone such as Europe/Amsterdam; default UTC"`
}

type setEnabledInput struct {
	ID      string `json:"id" jsonschema:"schedule id"`
	Enabled bool   `json:"enabled" jsonschema:"true to resume, false to pause"`
}

func (in createTaskInput) request() CreateTaskRequest {
	return CreateTaskRequest{
		RepositoryURL:      in.Repo,
		Task:               in.Task,
		BaseBranch:         in.BaseBranch,
		Model:              in.Model,
		ValidationCommands: in.ValidationCommands,
		CreatePR:           in.CreatePR,
		Timeout:            in.Timeout,
		WorkspaceRoot:      os.Getenv("ANVIL_WORKSPACE_ROOT"),
	}
}

func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true}
}

func mutating(title string, destructive bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, DestructiveHint: &destructive}
}

func (t *mcpTools) register(server *mcp.Server) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_repositories", Description: "List repositories Anvil can clone (from Forgejo).", Annotations: readOnly("List repositories")},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodGet, "/repositories", nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "list_sessions", Description: "List Anvil sessions with status, agent and repository.", Annotations: readOnly("List sessions")},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodGet, "/sessions", nil, summarizeSessions)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_session", Description: "Get one session, including connection commands and usage.", Annotations: readOnly("Get session")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodGet, "/sessions/"+url.PathEscape(in.ID), nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "create_session", Description: "Start a session: clones the repository into a new sandbox. Takes about 30 seconds; poll get_session until status is running.", Annotations: mutating("Create session", false)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in createSessionInput) (*mcp.CallToolResult, any, error) {
			body := CreateSessionRequest{RepositoryURL: in.Repo, BaseBranch: in.BaseBranch, Model: in.Model, IsMain: in.IsMain, KeepWorkspace: true, WorkspaceRoot: os.Getenv("ANVIL_WORKSPACE_ROOT"), Mode: "opencode-web"}
			if in.Agent == "claude" {
				body.Mode, body.Agent = "terminal", "claude"
			}
			return t.result(ctx, http.MethodPost, "/sessions", body, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "stop_session", Description: "Stop a running session's sandbox. Files stay; restart_session resumes it.", Annotations: mutating("Stop session", false)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodPost, "/sessions/"+url.PathEscape(in.ID)+"/stop", nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "restart_session", Description: "Restart a stopped session.", Annotations: mutating("Restart session", false)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodPost, "/sessions/"+url.PathEscape(in.ID)+"/restart", nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "delete_session", Description: "Delete a session and its workspace files. Unpushed work is lost.", Annotations: mutating("Delete session", true)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(in.ID), nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_session_changes", Description: "Show uncommitted changes in a session's workspace (git status and diff).", Annotations: readOnly("Get session changes")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodGet, "/sessions/"+url.PathEscape(in.ID)+"/diff", nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "send_message", Description: "Send a message to the agent in a running OpenCode chat session, using its most recent conversation (or a new one). Returns immediately; use get_messages to read the reply.", Annotations: mutating("Send message", false)},
		t.sendMessage)
	mcp.AddTool(server, &mcp.Tool{Name: "get_messages", Description: "Read the most recent messages of a session's latest OpenCode conversation as text.", Annotations: readOnly("Get messages")},
		t.getMessages)
	mcp.AddTool(server, &mcp.Tool{Name: "list_tasks", Description: "List autonomous task runs with status, repository and pull request.", Annotations: readOnly("List tasks")},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodGet, "/tasks", nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_task", Description: "Get one task's status and result.", Annotations: readOnly("Get task")},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodGet, "/tasks/"+url.PathEscape(in.ID), nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "create_task", Description: "Run an autonomous task: the agent works without asking, then validation runs and, with createPR, a pull request opens.", Annotations: mutating("Create task", false)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in createTaskInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodPost, "/tasks", in.request(), nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "cancel_task", Description: "Cancel a queued or running task.", Annotations: mutating("Cancel task", true)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodPost, "/tasks/"+url.PathEscape(in.ID)+"/cancel", nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "list_schedules", Description: "List recurring task schedules with next and last run.", Annotations: readOnly("List schedules")},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodGet, "/schedules", nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "create_schedule", Description: "Create a recurring task on a cron schedule.", Annotations: mutating("Create schedule", false)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in createScheduleInput) (*mcp.CallToolResult, any, error) {
			body := scheduleRequest{Name: in.Name, Cron: in.Cron, Timezone: in.Timezone, Task: in.createTaskInput.request()}
			return t.result(ctx, http.MethodPost, "/schedules", body, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "set_schedule_enabled", Description: "Pause or resume a schedule.", Annotations: mutating("Pause or resume schedule", false)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in setEnabledInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodPut, "/schedules/"+url.PathEscape(in.ID), map[string]bool{"enabled": in.Enabled}, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "run_schedule", Description: "Run a schedule's task now, without changing its timetable.", Annotations: mutating("Run schedule now", false)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodPost, "/schedules/"+url.PathEscape(in.ID)+"/run", nil, nil)
		})
	mcp.AddTool(server, &mcp.Tool{Name: "delete_schedule", Description: "Delete a schedule. Past task runs are kept.", Annotations: mutating("Delete schedule", true)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in idInput) (*mcp.CallToolResult, any, error) {
			return t.result(ctx, http.MethodDelete, "/schedules/"+url.PathEscape(in.ID), nil, nil)
		})
}

func summarizeSessions(data []byte) any {
	var payload struct {
		Sessions []Session `json:"sessions"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return json.RawMessage(data)
	}
	type summary struct {
		ID        string `json:"id"`
		Status    string `json:"status"`
		Mode      string `json:"mode"`
		Agent     string `json:"agent,omitempty"`
		Repo      string `json:"repo,omitempty"`
		Title     string `json:"title,omitempty"`
		Model     string `json:"model,omitempty"`
		IsMain    bool   `json:"isMain,omitempty"`
		Error     string `json:"error,omitempty"`
		CreatedAt string `json:"createdAt"`
	}
	sort.Slice(payload.Sessions, func(i, j int) bool { return payload.Sessions[i].CreatedAt.After(payload.Sessions[j].CreatedAt) })
	out := make([]summary, 0, len(payload.Sessions))
	for _, s := range payload.Sessions {
		out = append(out, summary{s.ID, s.Status, s.Mode, s.Agent, s.RepositoryURL, s.Title, s.Model, s.IsMain, s.Error, s.CreatedAt.Format("2006-01-02T15:04:05Z07:00")})
	}
	return out
}

type openCodeConversation struct {
	ID        string `json:"id"`
	Directory string `json:"directory"`
	Time      struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
	} `json:"time"`
}

// conversation returns the session's latest OpenCode conversation, creating one when allowed.
func (t *mcpTools) conversation(ctx context.Context, sessionID string, create bool) (base, directory, conversationID string, model string, err error) {
	status, data, _ := t.call(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID), nil)
	if status != http.StatusOK {
		return "", "", "", "", fmt.Errorf("session %s not found", sessionID)
	}
	var session Session
	if err := json.Unmarshal(data, &session); err != nil {
		return "", "", "", "", err
	}
	if session.Mode != "opencode-web" || session.Status != "running" || session.Sandbox == nil || session.Sandbox.WebURL == "" {
		return "", "", "", "", fmt.Errorf("session %s is not a running OpenCode chat session (status %s, mode %s)", sessionID, session.Status, session.Mode)
	}
	base = "/opencode/" + url.PathEscape(sessionID)
	directory = session.WorkspacePath
	query := "?directory=" + url.QueryEscape(directory)
	status, data, _ = t.call(ctx, http.MethodGet, base+"/session"+query, nil)
	if status != http.StatusOK {
		return "", "", "", "", fmt.Errorf("list conversations: status %d", status)
	}
	var conversations []openCodeConversation
	_ = json.Unmarshal(data, &conversations)
	var latest *openCodeConversation
	for i := range conversations {
		c := &conversations[i]
		if c.Directory != directory {
			continue
		}
		if latest == nil || max(c.Time.Updated, c.Time.Created) > max(latest.Time.Updated, latest.Time.Created) {
			latest = c
		}
	}
	if latest != nil {
		return base, directory, latest.ID, session.Model, nil
	}
	if !create {
		return "", "", "", "", fmt.Errorf("session %s has no conversation yet", sessionID)
	}
	status, data, _ = t.call(ctx, http.MethodPost, base+"/session"+query, map[string]any{})
	var created openCodeConversation
	if status < 200 || status > 299 || json.Unmarshal(data, &created) != nil || created.ID == "" {
		return "", "", "", "", fmt.Errorf("create conversation: status %d", status)
	}
	return base, directory, created.ID, session.Model, nil
}

func (t *mcpTools) sendMessage(ctx context.Context, _ *mcp.CallToolRequest, in sendMessageInput) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Text) == "" {
		return errorResult("text is required"), nil, nil
	}
	base, directory, conversationID, sessionModel, err := t.conversation(ctx, in.SessionID, true)
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}
	model := strings.TrimSpace(in.Model)
	if model == "" {
		model = sessionModel
	}
	body := map[string]any{"parts": []map[string]string{{"type": "text", "text": in.Text}}}
	if provider, id, ok := strings.Cut(model, "/"); ok && provider != "" && id != "" {
		body["model"] = map[string]string{"providerID": provider, "modelID": id}
	}
	status, data, _ := t.call(ctx, http.MethodPost, base+"/session/"+url.PathEscape(conversationID)+"/prompt_async?directory="+url.QueryEscape(directory), body)
	if status < 200 || status > 299 {
		return errorResult(fmt.Sprintf("send message: status %d: %s", status, strings.TrimSpace(string(data)))), nil, nil
	}
	return textResult(fmt.Sprintf("Sent to conversation %s. Use get_messages with sessionId %s to read the reply.", conversationID, in.SessionID)), nil, nil
}

func (t *mcpTools) getMessages(ctx context.Context, _ *mcp.CallToolRequest, in getMessagesInput) (*mcp.CallToolResult, any, error) {
	base, directory, conversationID, _, err := t.conversation(ctx, in.SessionID, false)
	if err != nil {
		return errorResult(err.Error()), nil, nil
	}
	status, data, _ := t.call(ctx, http.MethodGet, base+"/session/"+url.PathEscape(conversationID)+"/message?directory="+url.QueryEscape(directory), nil)
	if status != http.StatusOK {
		return errorResult(fmt.Sprintf("read messages: status %d", status)), nil, nil
	}
	var messages []struct {
		Info struct {
			Role string `json:"role"`
		} `json:"info"`
		Parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Tool string `json:"tool"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(data, &messages); err != nil {
		return errorResult("decode messages: " + err.Error()), nil, nil
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 10
	}
	if len(messages) > limit {
		messages = messages[len(messages)-limit:]
	}
	var out strings.Builder
	for _, message := range messages {
		var texts []string
		for _, part := range message.Parts {
			switch {
			case part.Type == "text" && strings.TrimSpace(part.Text) != "":
				texts = append(texts, strings.TrimSpace(part.Text))
			case part.Type == "tool" && part.Tool != "":
				texts = append(texts, "[tool: "+part.Tool+"]")
			}
		}
		if len(texts) > 0 {
			fmt.Fprintf(&out, "## %s\n%s\n\n", message.Info.Role, strings.Join(texts, "\n"))
		}
	}
	if out.Len() == 0 {
		return textResult("No messages yet."), nil, nil
	}
	return textResult(strings.TrimSpace(out.String())), nil, nil
}
