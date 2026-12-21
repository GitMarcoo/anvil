package server

import "net/http"

func (s *Server) openapi(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(openAPISpec))
}

// openAPISpec is intentionally self-contained so Hermes can generate an integration skill
// from GET /openapi.json without needing Anvil-specific documentation.
const openAPISpec = `{
  "openapi": "3.1.0",
  "info": {
    "title": "Anvil API",
    "version": "0.2.0",
    "description": "Anvil runs autonomous coding tasks and interactive coding sessions in isolated sandboxes. Tasks never wait for permission or clarification; use sessions for interactive work."
  },
  "servers": [{"url": "/"}],
  "security": [{"accessToken": []}, {"browserSession": []}],
  "tags": [
    {"name": "Hermes", "description": "Recommended autonomous task workflow for Hermes and other orchestrators."},
    {"name": "Tasks", "description": "Non-interactive coding jobs."},
    {"name": "Sessions", "description": "Interactive coding workspaces."},
    {"name": "Repositories", "description": "Repositories available to the authenticated Forgejo account."},
    {"name": "System", "description": "Host health, sandbox inventory and on-demand diagnostics."},
    {"name": "Accounts", "description": "Sign-in, your account, access tokens and (for administrators) users and invites. Every session, task, schedule and template belongs to one account and is invisible to others."}
  ],
  "x-hermes": {
    "autonomousTaskRule": "Use POST /tasks when the request is sufficiently specified. Tasks run without asking questions or permission.",
    "interactiveSessionRule": "Use POST /sessions when human or Hermes clarification is expected.",
    "completionRule": "For tasks, consume GET /tasks/{id}/events until task.completed, task.failed, or task.cancelled. GET /tasks/{id} is the polling fallback.",
    "correlationField": "externalId",
    "webhookRule": "If configured by the Anvil operator, terminal task events are POSTed as JSON and signed with X-Anvil-Signature using HMAC-SHA256. Treat X-Anvil-Delivery as an idempotency key."
  },
  "components": {
    "securitySchemes": {
      "accessToken": {"type": "http", "scheme": "bearer", "description": "Personal access token (anv_...) created under Settings → Your account."},
      "browserSession": {"type": "apiKey", "in": "cookie", "name": "anvil_session", "description": "Set by POST /auth/login. Cross-site requests are refused."}
    },
    "parameters": {
      "TaskID": {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}},
      "SessionID": {"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}
    },
    "schemas": {
      "Error": {
        "type": "object",
        "required": ["error"],
        "properties": {"error": {"type": "string"}}
      },
      "Task": {
        "type": "object",
        "required": ["id", "status", "createdAt"],
        "properties": {
          "id": {"type": "string", "description": "Anvil-generated task ID."},
          "externalId": {"type": "string", "description": "Hermes correlation ID, echoed in task events."},
          "status": {"type": "string", "enum": ["queued", "running", "completed", "failed", "cancelled"]},
          "phase": {"type": "string", "enum": ["queued", "agent", "cancelling", "cancelled", "failed", "completed"]},
          "message": {"type": "string"},
          "error": {"type": "string"},
          "mode": {"type": "string", "enum": ["run", "session"]},
          "sandbox": {"$ref": "#/components/schemas/Sandbox"},
          "createdAt": {"type": "string", "format": "date-time"},
          "startedAt": {"type": "string", "format": "date-time"},
          "endedAt": {"type": "string", "format": "date-time"},
          "agent": {"type": "string", "enum": ["opencode", "claude"]},
          "scheduleId": {"type": "string"},
          "scheduleName": {"type": "string", "description": "Name of the schedule that started the run."}
        }
      },
      "TaskEvent": {
        "type": "object",
        "required": ["type", "taskId", "status", "timestamp"],
        "properties": {
          "type": {"type": "string", "enum": ["task.queued", "task.started", "task.cancellation_requested", "task.completed", "task.failed", "task.cancelled"]},
          "taskId": {"type": "string"},
          "externalId": {"type": "string"},
          "status": {"type": "string"},
          "phase": {"type": "string"},
          "message": {"type": "string"},
          "error": {"type": "string"},
          "timestamp": {"type": "string", "format": "date-time"}
        }
      },
      "Sandbox": {
        "type": "object",
        "required": ["name", "sshHost", "attachCommand", "shellCommand"],
        "properties": {
          "name": {"type": "string"},
          "sshHost": {"type": "string"},
          "attachCommand": {"type": "string"},
          "shellCommand": {"type": "string"},
          "webURL": {"type": "string", "format": "uri"},
          "openCodeSessionId": {"type": "string"},
          "publishedPorts": {"type": "array", "items": {"type": "string"}}
        }
      },
      "CreateTaskRequest": {
        "type": "object",
        "required": ["repo", "task"],
        "properties": {
          "externalId": {"type": "string", "description": "Hermes job ID or other caller-defined correlation ID."},
          "repo": {"type": "string", "format": "uri", "description": "HTTPS or SSH repository URL."},
          "task": {"type": "string", "description": "Complete autonomous coding instruction. Do not rely on follow-up questions."},
          "baseBranch": {"type": "string"},
          "agent": {"type": "string", "enum": ["opencode", "claude"], "default": "opencode", "description": "Coding agent. claude runs Claude Code headless in a Claude Code sandbox."},
          "template": {"type": "string", "description": "Sandbox template. Defaults to the agent's template."},
          "model": {"type": "string", "description": "provider/model for opencode; for claude a Claude Code model such as sonnet or opus (provider/model values are ignored)."},
          "executionMode": {"type": "string", "enum": ["run", "session"], "default": "run"},
          "timeout": {"type": "string", "example": "30m"},
          "workspaceRoot": {"type": "string"},
          "keepWorkspace": {"type": "boolean", "default": false},
          "keepSandbox": {"type": "boolean", "default": false},
          "publishPorts": {"type": "array", "items": {"type": "string"}},
          "validationCommands": {"type": "array", "items": {"type": "string"}},
          "commitMessage": {"type": "string"},
          "createPR": {"type": "boolean", "default": false},
          "forgeProvider": {"type": "string", "enum": ["forgejo"]},
          "forgejoURL": {"type": "string", "format": "uri"},
          "forgejoToken": {"type": "string", "writeOnly": true},
          "prReviewers": {"type": "array", "items": {"type": "string"}},
          "authorName": {"type": "string"},
          "authorEmail": {"type": "string", "format": "email"}
        }
      },
      "CreateSessionRequest": {
        "type": "object",
        "required": ["repo"],
        "properties": {
          "repo": {"type": "string", "format": "uri"},
          "baseBranch": {"type": "string"},
          "template": {"type": "string"},
          "model": {"type": "string"},
          "debugEnabled": {"type": "boolean", "default": false, "description": "Expose ANVIL_JDWP=1 to session processes. Does not publish a debug port."},
          "isMain": {"type": "boolean", "default": false, "description": "Pin this session as the main workspace for its repository."},
          "mode": {"type": "string", "enum": ["opencode-tui", "opencode-web", "terminal", "shell"], "default": "opencode-tui"},
          "agent": {"type": "string", "enum": ["opencode", "claude", "gemini", "codex", "shell"]},
          "workspaceRoot": {"type": "string"},
          "publishPorts": {"type": "array", "items": {"type": "string"}},
          "keepWorkspace": {"type": "boolean", "default": false},
          "startAgent": {"type": "boolean", "default": false, "description": "Terminal workspaces: start the agent as soon as the sandbox is ready, without waiting for its terminal to be opened, so it can be followed from the Claude or ChatGPT app."},
          "instruction": {"type": "string", "description": "With startAgent: the agent's first message (Claude Code and Codex)."}
        }
      },
      "Repository": {
        "type": "object",
        "required": ["fullName", "cloneUrl"],
        "properties": {
          "fullName": {"type": "string"},
          "cloneUrl": {"type": "string", "format": "uri"},
          "htmlUrl": {"type": "string", "format": "uri"},
          "source": {"type": "string", "description": "Host the repository was listed from, such as gitlab.com"},
          "provider": {"type": "string", "enum": ["forgejo", "gitea", "github", "gitlab"]}
        }
      },
      "PublicConfig": {
        "type": "object",
        "properties": {
          "defaultModel": {"type": "string"},
          "defaultSmallModel": {"type": "string"},
          "defaultTemplate": {"type": "string"},
          "defaultWorkspaceRoot": {"type": "string"},
          "ideAccessUser": {"type": "string", "description": "Host user allowed to access an explicitly shared session workspace."},
          "ideAccessEnabled": {"type": "boolean", "description": "Whether authenticated per-session IDE access grants are configured."},
          "forgejoConfigured": {"type": "boolean"},
          "forgejoUrl": {"type": "string", "description": "The server's Forgejo address, suggested when people connect their git host."}
        }
      }
    }
  },
  "paths": {
    "/system": {"get": {"tags": ["System"], "summary": "Get host resource usage and sandbox inventory", "description": "Read-only snapshot shared for 15 seconds. CPU, memory, swap and workspace disk describe the Anvil host, not individual sandbox VMs. Sandbox inventory failures retain the last successful inventory with its timestamp and sandboxError. Ownership is matched against Anvil sessions and tasks. Optional grafanaUrl comes from ANVIL_GRAFANA_URL.", "responses": {"200": {"description": "Host metrics, inventory, collection timestamps and partial-failure details", "content": {"application/json": {"schema": {"type": "object", "required": ["collectedAt", "host", "sandboxes"], "properties": {"collectedAt": {"type": "string", "format": "date-time"}, "inventoryCollectedAt": {"type": "string", "format": "date-time"}, "version": {"type": "string"}, "sandboxError": {"type": "string"}, "grafanaUrl": {"type": "string", "format": "uri"}, "host": {"type": "object", "description": "OS, logical CPU count, optional CPU percentage, memory/swap/disk byte counts and errors."}, "sandboxes": {"type": "array", "items": {"type": "object", "properties": {"name": {"type": "string"}, "agent": {"type": "string"}, "status": {"type": "string"}, "workspaces": {"type": "array", "items": {"type": "string"}}, "ports": {"type": "array", "items": {"type": "string"}}, "sessionId": {"type": "string"}, "taskId": {"type": "string"}}}}}}}}}}}},
    "/system/update": {"get": {"tags": ["System"], "summary": "Check for Anvil updates (administrators)", "description": "Returns the running version, the latest release from ANVIL_UPDATE_REPO (checked at most every 6 hours; refresh=1 checks now), whether automatic updates are on and the updater's last status.", "parameters": [{"name": "refresh", "in": "query", "schema": {"type": "string", "enum": ["1"]}}], "responses": {"200": {"description": "Update information"}, "403": {"description": "Not an administrator"}}}, "post": {"tags": ["System"], "summary": "Install an update or switch automatic updates (administrators)", "description": "Hands the request to the root-owned anvil-update helper, which downloads the release, checks its SHA256 checksum and runs its install.sh. Anvil restarts during the update.", "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "properties": {"action": {"type": "string", "enum": ["update", "auto-on", "auto-off"]}, "version": {"type": "string", "description": "Release tag, or latest (default)"}}}}}}, "responses": {"202": {"description": "Request handed to the updater"}, "400": {"description": "Invalid action or version"}, "409": {"description": "Not installed from a release bundle"}}}},
    "/system/diagnose": {"post": {"tags": ["System"], "summary": "Run a local sandbox diagnostic check", "description": "Runs sbx diagnose --output json with a 30-second timeout, bounded output and a 15-second cooldown. Never uploads diagnostics. Returns only completion and counts of recognized status fields; never raw logs, environment or free-text diagnostic details. Command completion is not a guarantee that every check passed.", "responses": {"200": {"description": "Sanitized diagnostic summary", "content": {"application/json": {"schema": {"type": "object", "properties": {"completed": {"type": "boolean"}, "statuses": {"type": "object", "additionalProperties": {"type": "integer"}}, "message": {"type": "string"}}}}}}, "429": {"description": "Diagnostic already running or cooldown active"}, "502": {"description": "CLI unavailable, timed out, failed or returned unsupported JSON"}}}},
    "/healthz": {"get": {"tags": ["Hermes"], "summary": "Health check", "security": [], "responses": {"200": {"description": "Healthy"}}}},
    "/auth/status": {"get": {"tags": ["Accounts"], "summary": "Whether setup is needed and who is signed in", "security": [], "responses": {"200": {"description": "Status", "content": {"application/json": {"schema": {"type": "object", "properties": {"authEnabled": {"type": "boolean"}, "setupRequired": {"type": "boolean"}, "user": {"type": "object"}}}}}}}}},
    "/auth/setup": {"post": {"tags": ["Accounts"], "summary": "Create the first administrator", "description": "Only works while there are no accounts. Needs the setup code printed in the server log.", "security": [], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["setupCode", "email", "password"], "properties": {"setupCode": {"type": "string"}, "name": {"type": "string"}, "email": {"type": "string"}, "password": {"type": "string", "minLength": 10}}}}}}, "responses": {"201": {"description": "Created and signed in"}, "403": {"description": "Wrong setup code"}, "409": {"description": "Already set up"}}}},
    "/auth/login": {"post": {"tags": ["Accounts"], "summary": "Sign in with email and password", "security": [], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["email", "password"], "properties": {"email": {"type": "string"}, "password": {"type": "string"}}}}}}, "responses": {"200": {"description": "Signed in; sets the anvil_session cookie"}, "401": {"description": "Wrong email or password"}, "429": {"description": "Too many attempts"}}}},
    "/auth/logout": {"post": {"tags": ["Accounts"], "summary": "Sign out this browser", "security": [], "responses": {"204": {"description": "Signed out"}}}},
    "/auth/invites/{token}": {"get": {"tags": ["Accounts"], "summary": "Check an invite link", "security": [], "parameters": [{"name": "token", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Valid invite"}, "404": {"description": "Invalid, used or expired"}}}},
    "/auth/signup": {"post": {"tags": ["Accounts"], "summary": "Create an account from an invite", "security": [], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["invite", "email", "password"], "properties": {"invite": {"type": "string"}, "name": {"type": "string"}, "email": {"type": "string"}, "password": {"type": "string", "minLength": 10}}}}}}, "responses": {"201": {"description": "Created and signed in"}, "403": {"description": "Invalid or used invite"}}}},
    "/me": {"get": {"tags": ["Accounts"], "summary": "Your account", "responses": {"200": {"description": "Account"}}}, "patch": {"tags": ["Accounts"], "summary": "Change your display name", "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "properties": {"name": {"type": "string"}}}}}}, "responses": {"200": {"description": "Updated"}}}},
    "/me/password": {"put": {"tags": ["Accounts"], "summary": "Change your password and sign out other browsers", "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["currentPassword", "newPassword"], "properties": {"currentPassword": {"type": "string"}, "newPassword": {"type": "string", "minLength": 10}}}}}}, "responses": {"204": {"description": "Changed"}, "403": {"description": "Current password is wrong"}}}},
    "/me/tokens": {"get": {"tags": ["Accounts"], "summary": "List your access tokens", "responses": {"200": {"description": "Tokens (never the secret)"}}}, "post": {"tags": ["Accounts"], "summary": "Create an access token", "description": "Needs your current password. The token is returned once.", "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["name", "password"], "properties": {"name": {"type": "string"}, "expiresInDays": {"type": "integer", "description": "0 means no expiry"}, "password": {"type": "string"}}}}}}, "responses": {"201": {"description": "Created; token holds the secret"}}}},
    "/me/tokens/{id}": {"delete": {"tags": ["Accounts"], "summary": "Revoke an access token", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"204": {"description": "Revoked"}}}},
    "/admin/users": {"get": {"tags": ["Accounts"], "summary": "List users with workspace counts (administrators)", "responses": {"200": {"description": "Users"}, "403": {"description": "Not an administrator"}}}},
    "/admin/users/{id}": {"patch": {"tags": ["Accounts"], "summary": "Change a user's role or disable them (administrators)", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "properties": {"role": {"type": "string", "enum": ["admin", "member"]}, "disabled": {"type": "boolean"}}}}}}, "responses": {"200": {"description": "Updated"}}}},
    "/admin/invites": {"get": {"tags": ["Accounts"], "summary": "List open invites (administrators)", "responses": {"200": {"description": "Invites"}}}, "post": {"tags": ["Accounts"], "summary": "Create an invite link (administrators)", "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "properties": {"email": {"type": "string", "description": "Optional; only this address can use the invite"}, "role": {"type": "string", "enum": ["admin", "member"]}}}}}}, "responses": {"201": {"description": "Created; path is the link to share"}}}},
    "/sessions/{id}/keep-awake": {"post": {"tags": ["Sessions"], "summary": "Keep a workspace's sandbox awake", "description": "Sandboxes sleep after ANVIL_IDLE_TIMEOUT without use. hours 0–12; 0 clears it.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "properties": {"hours": {"type": "number"}}}}}}, "responses": {"200": {"description": "Session with keepAwakeUntil and sleepsAt"}}}},
    "/sessions/{id}/codex/pair": {"post": {"tags": ["Sessions"], "summary": "Pair the ChatGPT app with Codex in a workspace", "description": "Starts Codex remote control in the running sandbox and returns a short-lived pairing code to enter in the ChatGPT app (Remote → Enter code manually). Needs Codex signed in with ChatGPT, not an API key.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "code (when it could be read) and the command output"}, "409": {"description": "The sandbox is not running"}, "502": {"description": "Codex could not start remote control"}}}},
    "/sessions/{id}/codex/login": {"get": {"tags": ["Sessions"], "summary": "How Codex in a workspace is signed in", "description": "state is chatgpt, api-key, signed-out, pending (a device-code sign-in is waiting; url and code are included) or unknown. An API key is never returned.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "state, url, code, detail"}}}, "post": {"tags": ["Sessions"], "summary": "Sign Codex in with ChatGPT", "description": "Runs codex login --device-auth in the running sandbox and returns the link and one-time code to enter. The sign-in finishes in the background; poll GET until state is chatgpt.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "state pending with url and code, or chatgpt"}, "409": {"description": "The sandbox is not running"}, "502": {"description": "Codex could not start the sign-in"}}}},
    "/sessions/{id}/codex/restart": {"post": {"tags": ["Sessions"], "summary": "Restart Codex in a workspace terminal", "description": "Ends the agent terminal (or a session's, with ?thread=) so the next connection starts Codex again, for example to use a new sign-in. Codex continues its last conversation.", "parameters": [{"$ref": "#/components/parameters/SessionID"}, {"name": "thread", "in": "query", "schema": {"type": "string"}}], "responses": {"204": {"description": "Restarted"}, "409": {"description": "The sandbox is not running"}}}},
    "/sessions/{id}/sleep": {"post": {"tags": ["Sessions"], "summary": "Put a workspace to sleep now", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Stopped with sleepReason idle"}}}},
    "/sessions/{id}/threads": {"get": {"tags": ["Sessions"], "summary": "Sessions inside a workspace", "description": "Each has its own git worktree and branch in the workspace's sandbox. state is working, waiting, idle or not-started; waitingFor says why it waits (permission, question or error). stateReported is true when the agent itself reported the state; otherwise it is a guess from its output in the last 90 seconds.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "sessions and limit"}}}, "post": {"tags": ["Sessions"], "summary": "Start a session in a workspace", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "properties": {"name": {"type": "string"}, "baseBranch": {"type": "string"}, "agent": {"type": "string", "enum": ["claude", "opencode", "gemini", "codex"]}, "instruction": {"type": "string"}, "start": {"type": "boolean", "description": "Start the session's agent right away instead of when its terminal is first opened."}}}}}}, "responses": {"201": {"description": "Created; open its terminal with /terminal/{id}?thread=<session id>"}}}},
    "/auth/app-session": {"post": {"tags": ["Accounts"], "summary": "Sign a web view in with an access token", "description": "For an app that shows the dashboard in a web view: with a personal access token in the Authorization header, starts an ordinary dashboard sign-in and sets its cookie, so the web view needs no second sign-in. A cookie alone is refused.", "responses": {"200": {"description": "The signed-in user; the response sets the sign-in cookie"}, "401": {"description": "No access token, or it was not accepted"}}}},
    "/sessions/{id}/agent/start": {"post": {"tags": ["Sessions"], "summary": "Start a workspace's agent without opening its terminal", "description": "Starts the agent of a running terminal workspace, or of one of its sessions with {\"thread\": \"<session id>\"}, on the server. It keeps running when nobody has the terminal open and can be followed from the Claude or ChatGPT app. Starting an agent that already runs does nothing.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "requestBody": {"required": false, "content": {"application/json": {"schema": {"type": "object", "properties": {"thread": {"type": "string"}}}}}}, "responses": {"202": {"description": "Started, or already running"}, "404": {"description": "No such workspace or session"}, "409": {"description": "The workspace is not running, or has no agent terminal"}}}},
    "/sessions/{id}/agent/link": {"get": {"tags": ["Sessions"], "summary": "Where to continue a workspace's agent: the Claude app or the ChatGPT app", "description": "For Claude Code, name is the Remote Control session's title in the Claude app, url opens that session once Remote Control has connected, and listUrl opens the app's session list. For Codex only agent is returned: pair the ChatGPT app with POST /sessions/{id}/codex/pair. ?thread=<session id> asks about one of the workspace's sessions.", "parameters": [{"$ref": "#/components/parameters/SessionID"}, {"name": "thread", "in": "query", "schema": {"type": "string"}}], "responses": {"200": {"description": "agent, name, url, listUrl", "content": {"application/json": {"schema": {"type": "object", "properties": {"agent": {"type": "string"}, "name": {"type": "string"}, "url": {"type": "string"}, "listUrl": {"type": "string"}}}}}}, "404": {"description": "No such workspace or session"}, "409": {"description": "The agent has no app to continue in"}}}},
    "/sessions/{id}/agent/chat": {"get": {"tags": ["Sessions"], "summary": "A Claude Code agent's conversation, for the chat view", "description": "Reads the transcript Claude Code writes in the sandbox and returns it as items (user, assistant, tool, result, system). Pass file and offset from the previous answer to get only what is new; reset means the items replace what you have (the conversation was cleared). While the agent waits, screen and options give the bottom of its terminal and the numbered choices of its prompt. ?thread=<session id> reads one of the workspace's sessions.", "parameters": [{"$ref": "#/components/parameters/SessionID"}, {"name": "thread", "in": "query", "schema": {"type": "string"}}, {"name": "file", "in": "query", "schema": {"type": "string"}}, {"name": "offset", "in": "query", "schema": {"type": "integer"}}], "responses": {"200": {"description": "file, offset, reset, more, items, state, waitingFor, screen, options"}, "404": {"description": "No such workspace or session"}, "409": {"description": "Not a running Claude Code agent"}}}},
    "/sessions/{id}/agent/input": {"post": {"tags": ["Sessions"], "summary": "Type into a Claude Code agent from the chat view", "description": "{\"text\": \"...\"} sends a message to the running agent, as if it was typed in its terminal; {\"key\": \"1\"} presses a key: 1 to 9 for a prompt's choices, escape, enter, shift-tab, up or down. Add \"thread\" for one of the workspace's sessions.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "requestBody": {"content": {"application/json": {"schema": {"type": "object", "properties": {"thread": {"type": "string"}, "text": {"type": "string"}, "key": {"type": "string"}}}}}}, "responses": {"200": {"description": "Sent"}, "400": {"description": "Nothing to send, or an unknown key"}, "409": {"description": "The agent is not running"}}}},
    "/sessions/{id}/agent/commands": {"get": {"tags": ["Sessions"], "summary": "Custom slash commands and skills of a Claude Code agent", "description": "Lists the Markdown commands and skills in the project's .claude folder and in Claude Code's settings inside the sandbox, with their descriptions, for the chat's suggestions. A name both define is listed once, as the project's. ?thread=<session id> lists them for one of the workspace's sessions.", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}, {"name": "thread", "in": "query", "schema": {"type": "string"}}], "responses": {"200": {"description": "commands: name, description, source (project or user) and kind (command or skill)"}, "404": {"description": "No such session"}, "409": {"description": "Not a running Claude Code agent"}, "502": {"description": "The sandbox could not be reached"}}}},
    "/sessions/{id}/threads/{thread}/merge": {"post": {"tags": ["Sessions"], "summary": "Merge a session's branch into the workspace's Main checkout", "parameters": [{"$ref": "#/components/parameters/SessionID"}, {"name": "thread", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Merged"}, "409": {"description": "Uncommitted changes or a conflict; nothing merged"}}}},
    "/sessions/{id}/threads/{thread}/publish": {"post": {"tags": ["Sessions"], "summary": "Push a session's branch and open or update its pull request", "parameters": [{"$ref": "#/components/parameters/SessionID"}, {"name": "thread", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Publish result"}}}},
    "/sessions/{id}/environment-capture": {"post": {"tags": ["Sessions"], "summary": "List packages installed in a running workspace, to save it as an environment", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "captured apt, npm and pip packages"}}}},
    "/environments/catalog": {"get": {"tags": ["Sessions"], "summary": "Tools the environment builder offers", "responses": {"200": {"description": "tools, base images, whether builds are available"}}}},
    "/environments/preview": {"post": {"tags": ["Sessions"], "summary": "Generate the Dockerfile and a draft agent guide for a recipe", "responses": {"200": {"description": "dockerfile and guide"}}}},
    "/workspace-templates/{id}/build": {"post": {"tags": ["Sessions"], "summary": "Build an environment's next version", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"202": {"description": "Build started"}}}, "get": {"tags": ["Sessions"], "summary": "Build status and log", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "status, log, error"}}}},
    "/me/connections": {"get": {"tags": ["Accounts"], "summary": "List your keys and connections (never the secrets)", "responses": {"200": {"description": "Connections, plus whether storing keys is available"}}}, "post": {"tags": ["Accounts"], "summary": "Add a connection", "description": "kind is git (baseUrl + token; the token is tested), model (provider + token), mcp (name + baseUrl + optional token) or env (name + envName + token). Git connections take permissions: push, mergeRequests, comments, merge, tags and protectedBranches.", "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["kind"], "properties": {"kind": {"type": "string", "enum": ["git", "model", "mcp", "env"]}, "provider": {"type": "string"}, "name": {"type": "string"}, "baseUrl": {"type": "string"}, "token": {"type": "string"}, "envName": {"type": "string"}, "scope": {"type": "array", "items": {"type": "string"}, "description": "Session ids; empty means all your workspaces"}, "permissions": {"type": "object"}}}}}}, "responses": {"201": {"description": "Created"}, "400": {"description": "Invalid, or the token did not work"}, "503": {"description": "No master key"}}}},
    "/me/connections/discover": {"post": {"tags": ["Accounts"], "summary": "Recognise a git host (Forgejo, Gitea, GitHub, GitLab)", "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "properties": {"url": {"type": "string"}}}}}}, "responses": {"200": {"description": "Provider, version, where to create a token and which scopes"}}}},
    "/me/connections/{id}": {"patch": {"tags": ["Accounts"], "summary": "Change a connection's name, token, scope or permissions", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "Updated"}}}, "delete": {"tags": ["Accounts"], "summary": "Remove a connection", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"204": {"description": "Removed"}}}},
    "/me/connections/{id}/test": {"post": {"tags": ["Accounts"], "summary": "Check that a connection works", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"200": {"description": "ok and a message"}}}},
    "/me/activity": {"get": {"tags": ["Accounts"], "summary": "Your activity log: pushes, refused pushes, merge requests, connection changes", "parameters": [{"name": "connection", "in": "query", "schema": {"type": "string"}}], "responses": {"200": {"description": "Newest first, up to 50"}}}},
    "/me/pull-requests": {"get": {"tags": ["Accounts"], "summary": "Whether your workspaces' pull requests are open, merged or closed", "description": "Keyed by pull request URL. Forgejo and Gitea only; pull requests that can't be read are left out. Cached for 5 minutes.", "responses": {"200": {"description": "pullRequests: URL to open, merged or closed"}}}},
    "/me/identities": {"get": {"tags": ["Accounts"], "summary": "Your linked sign-ins", "responses": {"200": {"description": "Linked providers"}}}},
    "/auth/oauth/{id}/start": {"get": {"tags": ["Accounts"], "summary": "Start signing in with a provider", "description": "?invite= joins with an invite; ?link=1 links the provider to the signed-in account.", "security": [], "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"302": {"description": "Redirect to the provider"}}}},
    "/admin/sign-in-providers": {"get": {"tags": ["Accounts"], "summary": "Sign-in providers with their callback URLs (administrators)", "responses": {"200": {"description": "Providers"}}}, "post": {"tags": ["Accounts"], "summary": "Add a sign-in provider (administrators)", "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "properties": {"type": {"type": "string", "enum": ["forgejo", "gitea", "github", "gitlab", "oidc"]}, "name": {"type": "string"}, "baseUrl": {"type": "string"}, "clientId": {"type": "string"}, "clientSecret": {"type": "string"}, "scopes": {"type": "string"}, "connectGit": {"type": "boolean"}}}}}}, "responses": {"200": {"description": "Saved; includes the callback URL"}}}},
    "/admin/invites/{id}": {"delete": {"tags": ["Accounts"], "summary": "Cancel an invite (administrators)", "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}], "responses": {"204": {"description": "Cancelled"}}}},
    "/config": {"get": {"tags": ["Hermes"], "summary": "Get safe server defaults", "responses": {"200": {"description": "Configuration", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/PublicConfig"}}}}}}},
    "/repositories": {"get": {"tags": ["Repositories", "Hermes"], "summary": "List repositories available for task or session creation", "responses": {"200": {"description": "Repositories", "content": {"application/json": {"schema": {"type": "object", "required": ["repositories"], "properties": {"repositories": {"type": "array", "items": {"$ref": "#/components/schemas/Repository"}}, "warnings": {"type": "array", "description": "Connections whose repositories could not be listed, and why", "items": {"type": "object", "properties": {"source": {"type": "string"}, "message": {"type": "string"}}}}}}}}}, "500": {"description": "Forgejo lookup failed", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Error"}}}}}}},
    "/tasks": {
      "get": {"tags": ["Tasks", "Hermes"], "summary": "List in-memory tasks", "responses": {"200": {"description": "Tasks", "content": {"application/json": {"schema": {"type": "object", "properties": {"tasks": {"type": "array", "items": {"$ref": "#/components/schemas/Task"}}}}}}}}},
      "post": {"tags": ["Tasks", "Hermes"], "summary": "Start an autonomous coding task", "description": "The task runs OpenCode with automatic approvals. It does not ask questions or wait for permission. Supply a complete instruction; use a session for interactive clarification.", "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/CreateTaskRequest"}, "example": {"externalId": "hermes-job-42", "repo": "ssh://git@example.com/owner/repo.git", "task": "Add a health endpoint and tests", "baseBranch": "main", "validationCommands": ["go test ./..."], "createPR": true}}}}, "responses": {"202": {"description": "Task accepted", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Task"}}}}, "400": {"description": "Invalid task request", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Error"}}}}}}
    },
    "/tasks/{id}": {"get": {"tags": ["Tasks", "Hermes"], "summary": "Get task status", "parameters": [{"$ref": "#/components/parameters/TaskID"}], "responses": {"200": {"description": "Task", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Task"}}}}, "404": {"description": "Not found"}}}},
    "/tasks/{id}/events": {"get": {"tags": ["Tasks", "Hermes"], "summary": "Stream task lifecycle events", "description": "Server-sent events. The stream replays known events, then stays open until the task reaches a terminal state.", "parameters": [{"$ref": "#/components/parameters/TaskID"}], "responses": {"200": {"description": "SSE task events", "content": {"text/event-stream": {"schema": {"type": "string", "description": "Each event is event: <type> followed by data: <TaskEvent JSON> and a blank line."}}}}, "404": {"description": "Not found"}}}},
    "/schedules": {"get": {"tags": ["Schedules"], "summary": "List recurring task schedules", "responses": {"200": {"description": "Schedules with next and last run"}}}, "post": {"tags": ["Schedules"], "summary": "Create a recurring task schedule", "description": "Body: name (optional), cron (5-field expression or @hourly/@daily/@weekly), timezone (IANA, default UTC), enabled (default true) and task (a task request). Tokens are not stored with a schedule; runs use the server configuration. Missed runs while Anvil is down are skipped, and a run is skipped while the previous run of the same schedule is still active.", "responses": {"201": {"description": "Schedule created"}, "400": {"description": "Invalid cron expression, time zone or task"}}}},
    "/schedules/{id}": {"get": {"tags": ["Schedules"], "summary": "Get a schedule", "responses": {"200": {"description": "Schedule"}, "404": {"description": "Not found"}}}, "put": {"tags": ["Schedules"], "summary": "Update a schedule", "description": "Any of name, cron, timezone, enabled and task.", "responses": {"200": {"description": "Updated schedule"}, "400": {"description": "Invalid change"}, "404": {"description": "Not found"}}}, "delete": {"tags": ["Schedules"], "summary": "Delete a schedule", "description": "Past task runs are kept.", "responses": {"204": {"description": "Deleted"}, "404": {"description": "Not found"}}}},
    "/schedules/{id}/run": {"post": {"tags": ["Schedules"], "summary": "Run a schedule's task now", "responses": {"202": {"description": "Task queued"}, "404": {"description": "Not found"}, "409": {"description": "Previous run still active"}}}},
    "/workspace-templates": {"get": {"tags": ["Workspace templates"], "summary": "List workspace templates", "responses": {"200": {"description": "Templates, sorted by name"}}}, "post": {"tags": ["Workspace templates"], "summary": "Create a workspace template", "description": "Body: name, image (a Docker Sandboxes template image that extends the agent's template), mode (opencode-web or terminal, default opencode-web), agent (opencode, claude or gemini; agent chat always runs opencode) and optional description, repo and baseBranch. The dashboard offers templates when creating a workspace and passes the image as the session template.", "responses": {"201": {"description": "Template created"}, "400": {"description": "Invalid template"}}}},
    "/workspace-templates/{id}": {"put": {"tags": ["Workspace templates"], "summary": "Replace a workspace template", "description": "Same body as creating one.", "responses": {"200": {"description": "Updated template"}, "400": {"description": "Invalid template"}, "404": {"description": "Not found"}}}, "delete": {"tags": ["Workspace templates"], "summary": "Delete a workspace template", "description": "Workspaces created from it keep their image.", "responses": {"204": {"description": "Deleted"}, "404": {"description": "Not found"}}}},
    "/settings": {"get": {"tags": ["Settings"], "summary": "Read API key status and sandbox settings", "description": "Reports which provider keys are stored in the Docker Sandboxes secret store or come from the environment, never their values, plus the Claude Code Remote Control setting and the MCP endpoint path. Cached for a minute; pass refresh=true to re-read.", "responses": {"200": {"description": "Settings"}}}},
    "/settings/secrets/{service}": {"put": {"tags": ["Settings"], "summary": "Store a provider API key", "description": "Body {\"value\": \"...\"}. Stored with sbx secret set; the sandbox proxy injects it so agents never see it.", "responses": {"204": {"description": "Stored"}, "400": {"description": "Unsupported service or invalid value"}}}, "delete": {"tags": ["Settings"], "summary": "Remove a stored provider API key", "responses": {"204": {"description": "Removed"}}}},
    "/settings/sandbox": {"put": {"tags": ["Settings"], "summary": "Change sandbox settings", "description": "Body {\"claudeRemoteControl\": true|false} toggles the sbx claude.remoteControl setting.", "responses": {"204": {"description": "Changed"}}}},
    "/anvil/mcp": {"post": {"tags": ["MCP"], "summary": "MCP endpoint (streamable HTTP)", "description": "Exposes sessions, tasks, schedules and repositories as MCP tools for Claude Code: claude mcp add --transport http anvil http://HOST:8080/anvil/mcp. Requires Authorization: Bearer <token> when ANVIL_MCP_TOKEN is set.", "responses": {"200": {"description": "MCP response"}, "401": {"description": "Missing or invalid MCP token"}}}},
    "/tasks/{id}/cancel": {"post": {"tags": ["Tasks", "Hermes"], "summary": "Cancel an autonomous task", "description": "Requests cancellation of a queued or running task. The terminal event is task.cancelled.", "parameters": [{"$ref": "#/components/parameters/TaskID"}], "responses": {"202": {"description": "Cancellation requested", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Task"}}}}, "404": {"description": "Not found"}, "409": {"description": "Task is already finished"}}}},
    "/sessions": {
      "get": {"tags": ["Sessions"], "summary": "List interactive sessions", "responses": {"200": {"description": "Sessions"}}},
      "post": {"tags": ["Sessions"], "summary": "Create an interactive session", "description": "Use sessions when clarification, inspection, or iterative human guidance is expected.", "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/CreateSessionRequest"}}}}, "responses": {"202": {"description": "Session accepted"}, "400": {"description": "Invalid session request"}}}
    },
    "/sessions/{id}": {"get": {"tags": ["Sessions"], "summary": "Get session", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Session"}, "404": {"description": "Not found"}}}, "delete": {"tags": ["Sessions"], "summary": "Delete session", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Deleted"}}}},
    "/sessions/{id}/auto-start": {"put": {"tags": ["Sessions"], "summary": "Set whether a session starts with Anvil", "description": "Body {\"autoStart\": true|false}. When Anvil starts and a session with auto-start was running but its sandbox is gone, Anvil restarts it as Restart would, two at a time. Sessions that were stopped are left stopped. New Main sandboxes, and sessions pinned as Main, have auto-start on; pass autoStart when creating a session to choose.", "responses": {"200": {"description": "Updated session"}, "400": {"description": "autoStart missing"}, "404": {"description": "Not found"}}}},
    "/sessions/{id}/main": {"put": {"tags": ["Sessions"], "summary": "Set or unset a repository main sandbox", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["isMain"], "properties": {"isMain": {"type": "boolean"}}}}}}, "responses": {"200": {"description": "Updated session main status"}, "409": {"description": "Session workspace is not available"}}}},
    "/sessions/{id}/ide-access": {"post": {"tags": ["Sessions"], "summary": "Grant the configured IDE user access to one session workspace", "description": "Requires ANVIL_IDE_USER. Access is limited to the requested session workspace and inherited by new agent-created files.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "IDE access granted"}, "409": {"description": "Session workspace is unavailable or already shared with a different user"}, "503": {"description": "IDE access is not configured"}}}, "delete": {"tags": ["Sessions"], "summary": "Revoke IDE access from one session workspace", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "IDE access revoked"}}}},
    "/sessions/{id}/branches": {"get": {"tags": ["Sessions"], "summary": "List local and remote branches", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Branch state"}}}, "post": {"tags": ["Sessions"], "summary": "Create and switch to a branch", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["name"], "properties": {"name": {"type": "string"}}}}}}, "responses": {"200": {"description": "Created branch"}, "409": {"description": "Branch could not be created"}}}, "put": {"tags": ["Sessions"], "summary": "Switch the workspace branch", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["name"], "properties": {"name": {"type": "string"}}}}}}, "responses": {"200": {"description": "Switched branch"}, "409": {"description": "Branch could not be checked out"}}}},
    "/sessions/{id}/pull-main": {"post": {"tags": ["Sessions"], "summary": "Pull the remote default branch into the current branch", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Default branch merged"}, "409": {"description": "Pull failed or conflicted"}}}},
    "/sessions/{id}/commit-push": {"post": {"tags": ["Sessions"], "summary": "Commit all workspace changes and push the current branch", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "requestBody": {"required": true, "content": {"application/json": {"schema": {"type": "object", "required": ["message"], "properties": {"message": {"type": "string"}}}}}}, "responses": {"200": {"description": "Committed and pushed"}, "409": {"description": "Commit or push failed"}}}},
    "/sessions/{id}/api-requests": {"get": {"tags": ["Sessions"], "summary": "Read API requests authored by the workspace agent", "description": "Loads version 1 of .anvil/api-requests.json from the session workspace.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Agent-authored API requests"}, "422": {"description": "The workspace request manifest is invalid"}}}},
    "/sessions/{id}/editor": {"get": {"tags": ["Sessions"], "summary": "Start or retrieve the session VS Code web editor", "description": "Starts code-server on demand and returns its Anvil proxy URL.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Editor proxy URL"}, "409": {"description": "Session workspace is not running"}, "502": {"description": "Editor could not start"}}}},
    "/sessions/{id}/editor/open": {"get": {"tags": ["Sessions"], "summary": "Open the VS Code web editor", "description": "Shows a startup page and opens code-server in the Anvil proxy when it is ready.", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Editor startup page"}}}},
    "/sessions/{id}/stop": {"post": {"tags": ["Sessions"], "summary": "Stop session sandbox", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Stopped"}}}},
    "/sessions/{id}/restart": {"post": {"tags": ["Sessions"], "summary": "Restart session sandbox", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"202": {"description": "Restart accepted"}}}},
    "/sessions/{id}/publish": {"post": {"tags": ["Sessions"], "summary": "Publish session changes as a pull request", "parameters": [{"$ref": "#/components/parameters/SessionID"}], "responses": {"200": {"description": "Published"}}}}
  }
}`
