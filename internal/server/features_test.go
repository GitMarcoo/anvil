package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"anvil/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func doJSON(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestNextScheduleRunUsesTimeZone(t *testing.T) {
	after := time.Date(2026, 11, 19, 6, 30, 0, 0, time.UTC) // 07:30 in Amsterdam (CET)
	next, err := nextScheduleRun("0 8 * * *", "Europe/Amsterdam", after)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 19, 7, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Fatalf("next = %s, want %s", next, want)
	}
	if _, err := nextScheduleRun("not cron", "", after); err == nil {
		t.Fatal("expected invalid cron error")
	}
	if _, err := nextScheduleRun("@daily", "Mars/Base", after); err == nil {
		t.Fatal("expected unknown time zone error")
	}
}

func TestScheduleLifecycleAndOverlapProtection(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var runs []config.RunConfig
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
		mu.Lock()
		runs = append(runs, cfg)
		mu.Unlock()
		<-release
		return nil
	}, slog.Default())
	handler := srv.Handler()

	if rec := doJSON(t, handler, http.MethodPost, "/schedules", `{"cron":"every day","task":{"repo":"https://git.example.com/o/r.git","task":"x"}}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid cron status = %d", rec.Code)
	}
	rec := doJSON(t, handler, http.MethodPost, "/schedules", `{"cron":"@hourly","timezone":"Europe/Amsterdam","task":{"repo":"https://git.example.com/o/r.git","task":"Update dependencies\nand run tests","forgejoToken":"secret","timeout":"5m"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body = %s", rec.Code, rec.Body.String())
	}
	var schedule Schedule
	if err := json.NewDecoder(rec.Body).Decode(&schedule); err != nil {
		t.Fatal(err)
	}
	if !schedule.Enabled || schedule.Name != "Update dependencies" || schedule.Task.ForgejoToken != "" || schedule.NextRunAt.IsZero() {
		t.Fatalf("schedule = %+v", schedule)
	}

	rec = doJSON(t, handler, http.MethodPost, "/schedules/"+schedule.ID+"/run", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("run status = %d body = %s", rec.Code, rec.Body.String())
	}
	var task Task
	_ = json.NewDecoder(rec.Body).Decode(&task)
	if task.ScheduleID != schedule.ID || task.Repo != "https://git.example.com/o/r.git" {
		t.Fatalf("task = %+v", task)
	}
	// A second run while the first is still active is refused.
	deadline := time.Now().Add(2 * time.Second)
	for srv.taskSnapshot(task.ID).Status == "queued" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if rec := doJSON(t, handler, http.MethodPost, "/schedules/"+schedule.ID+"/run", ""); rec.Code != http.StatusConflict {
		t.Fatalf("overlapping run status = %d", rec.Code)
	}
	close(release)

	if rec := doJSON(t, handler, http.MethodPut, "/schedules/"+schedule.ID, `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("pause status = %d", rec.Code)
	}
	srv.runDueSchedules(time.Now().Add(48 * time.Hour))
	mu.Lock()
	count := len(runs)
	mu.Unlock()
	if count != 1 {
		t.Fatalf("paused schedule ran: %d runs", count)
	}
	if rec := doJSON(t, handler, http.MethodDelete, "/schedules/"+schedule.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d", rec.Code)
	}
}

func TestTaskResultIsRecorded(t *testing.T) {
	done := make(chan struct{})
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
		ReportTaskResult(ctx, TaskResult{Status: "pull_request_created", Branch: "agent/x", PullRequestURL: "https://git.example.com/o/r/pulls/1", ChangedFiles: 2})
		close(done)
		return nil
	}, slog.Default())
	task, _, err := srv.submitTask(CreateTaskRequest{RepositoryURL: "https://git.example.com/o/r.git", Task: "x", Timeout: "1m"}, "")
	if err != nil {
		t.Fatal(err)
	}
	<-done
	deadline := time.Now().Add(2 * time.Second)
	for srv.taskSnapshot(task.ID).Status != "completed" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := srv.taskSnapshot(task.ID)
	if got.PullRequestURL == "" || got.Branch != "agent/x" || got.ChangedFiles != 2 || got.Prompt != "x" {
		t.Fatalf("task = %+v", got)
	}
}

type fakeSecrets struct {
	mu       sync.Mutex
	stored   map[string]string
	settings map[string]string
	calls    int
}

func (f *fakeSecrets) ListSecretServices(context.Context) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	out := map[string]bool{}
	for k := range f.stored {
		out[k] = true
	}
	return out, nil
}
func (f *fakeSecrets) SetSecret(_ context.Context, service, value string) error {
	if service == "bogus" {
		return errors.New("unsupported secret service")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stored[service] = value
	return nil
}
func (f *fakeSecrets) RemoveSecret(_ context.Context, service string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.stored, service)
	return nil
}
func (f *fakeSecrets) GetSetting(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.settings[key], nil
}
func (f *fakeSecrets) SetSetting(_ context.Context, key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settings[key] = value
	return nil
}

func TestSettingsNeverReturnSecretValues(t *testing.T) {
	t.Setenv("ANVIL_OPENAI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	secrets := &fakeSecrets{stored: map[string]string{}, settings: map[string]string{}}
	srv := New(nil, slog.Default())
	srv.SetSecretManager(secrets)
	handler := srv.Handler()

	if rec := doJSON(t, handler, http.MethodPut, "/settings/secrets/anthropic", `{"value":"sk-ant-very-secret"}`); rec.Code != http.StatusNoContent {
		t.Fatalf("set status = %d body = %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, handler, http.MethodPut, "/settings/secrets/bogus", `{"value":"x"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bogus status = %d", rec.Code)
	}
	if rec := doJSON(t, handler, http.MethodPut, "/settings/sandbox", `{"claudeRemoteControl":true}`); rec.Code != http.StatusNoContent {
		t.Fatalf("sandbox setting status = %d", rec.Code)
	}
	rec := doJSON(t, handler, http.MethodGet, "/settings", "")
	if strings.Contains(rec.Body.String(), "very-secret") {
		t.Fatal("settings response leaked a secret value")
	}
	var settings settingsResponse
	_ = json.NewDecoder(rec.Body).Decode(&settings)
	if !settings.ClaudeRemoteControl || settings.MCPPath != mcpPath {
		t.Fatalf("settings = %+v", settings)
	}
	found := false
	for _, status := range settings.Secrets {
		if status.Service == "anthropic" {
			found = status.Configured && status.Source == "sandbox"
		}
	}
	if !found {
		t.Fatalf("anthropic not reported as configured: %+v", settings.Secrets)
	}
	doJSON(t, handler, http.MethodGet, "/settings", "")
	if secrets.calls != 1 {
		t.Fatalf("settings were not cached: %d list calls", secrets.calls)
	}
}

func TestMCPToolsDriveTheAPI(t *testing.T) {
	ran := make(chan string, 1)
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
		ran <- cfg.Task
		return nil
	}, slog.Default())
	httpServer := httptest.NewServer(srv.Handler())
	defer httpServer.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: httpServer.URL + mcpPath}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"list_sessions", "create_session", "send_message", "create_task", "create_schedule"} {
		if !names[want] {
			t.Fatalf("missing tool %s in %v", want, names)
		}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "create_task", Arguments: map[string]any{"repo": "https://git.example.com/o/r.git", "task": "from claude", "timeout": "1m"}})
	if err != nil || result.IsError {
		t.Fatalf("create_task: err=%v result=%+v", err, result)
	}
	select {
	case task := <-ran:
		if task != "from claude" {
			t.Fatalf("task = %q", task)
		}
	case <-ctx.Done():
		t.Fatal("task did not run")
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"sessionId": "missing", "text": "hi"}})
	if err != nil || !result.IsError {
		t.Fatalf("send_message to a missing session should be a tool error: err=%v result=%+v", err, result)
	}
}

func TestMCPTokenIsEnforcedWhenConfigured(t *testing.T) {
	t.Setenv("ANVIL_MCP_TOKEN", "letmein")
	handler := New(nil, slog.Default()).Handler()
	if rec := doJSON(t, handler, http.MethodPost, mcpPath, `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("status without token = %d", rec.Code)
	}
}

func TestCookieDoesNotHijackAnvilRoutes(t *testing.T) {
	handler := New(nil, slog.Default()).Handler()
	for _, path := range []string{"/schedules", "/settings", "/pr-reviews", "/notes", "/brain2", "/webhooks/git/x", "/environments/none"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: "anvil_opencode_session", Value: "some-session"})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusFound || strings.Contains(rec.Body.String(), "opencode") {
			t.Fatalf("%s was routed to OpenCode: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestPlaceholderTitlesFallBackToFirstMessage(t *testing.T) {
	if !shouldRefreshOpenCodeTitle("Anvil session") || !shouldRefreshOpenCodeTitle("New session - 2026-11-19") || shouldRefreshOpenCodeTitle("Fix login redirect") {
		t.Fatal("unexpected placeholder detection")
	}
	opencode := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/session":
			_, _ = w.Write([]byte(`[{"id":"c1","title":"Anvil session","directory":"/repo","time":{"created":1,"updated":2}}]`))
		case "/session/c1/message":
			_, _ = w.Write([]byte(`[{"info":{"role":"user"},"parts":[{"type":"text","text":"Read the attached file","synthetic":true},{"type":"text","text":"Add dark   mode to the\nsettings page please"}]}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer opencode.Close()
	title, err := openCodeSessionTitle(context.Background(), opencode.URL, "/repo")
	if err != nil || title != "Add dark mode to the settings page please" {
		t.Fatalf("title = %q, err = %v", title, err)
	}
}

func TestRenameSession(t *testing.T) {
	srv := New(nil, slog.Default())
	srv.setSession(&Session{ID: "s1", Status: "running", Title: "Anvil session"})
	handler := srv.Handler()
	rec := doJSON(t, handler, http.MethodPatch, "/sessions/s1", `{"title":"  Checkout   flow  "}`)
	var session Session
	_ = json.NewDecoder(rec.Body).Decode(&session)
	if rec.Code != http.StatusOK || session.Title != "Checkout flow" {
		t.Fatalf("rename = %d %+v", rec.Code, session)
	}
	if shouldRefreshOpenCodeTitle(session.Title) {
		t.Fatal("a user-chosen title must not be replaced automatically")
	}
	if rec := doJSON(t, handler, http.MethodPatch, "/sessions/missing", `{"title":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing session status = %d", rec.Code)
	}
	if rec := doJSON(t, handler, http.MethodPatch, "/sessions/s1", `{"title":""}`); rec.Code != http.StatusOK || srv.sessionSnapshot("s1").Title != "" {
		t.Fatalf("reset to automatic naming failed: %d", rec.Code)
	}
}

func TestWorkspaceTemplateLifecycle(t *testing.T) {
	handler := New(nil, slog.Default()).Handler()
	for _, body := range []string{
		`{"image":"docker.io/owner/slides:v1"}`,
		`{"name":"Slides","image":"bad image"}`,
		`{"name":"Slides","image":"docker.io/owner/slides:v1","mode":"terminal","agent":"bash"}`,
	} {
		if rec := doJSON(t, handler, http.MethodPost, "/workspace-templates", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %s status = %d", body, rec.Code)
		}
	}
	rec := doJSON(t, handler, http.MethodPost, "/workspace-templates", `{"name":" Slides ","image":"docker.io/owner/slides:v1","mode":"opencode-web","agent":"claude"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body = %s", rec.Code, rec.Body.String())
	}
	var created WorkspaceTemplate
	_ = json.NewDecoder(rec.Body).Decode(&created)
	// Agent chat always runs OpenCode.
	if created.Name != "Slides" || created.Agent != "opencode" || !strings.HasPrefix(created.ID, "tmpl-") {
		t.Fatalf("created = %+v", created)
	}
	rec = doJSON(t, handler, http.MethodPut, "/workspace-templates/"+created.ID, `{"name":"Slides","image":"docker.io/owner/slides:v2","mode":"terminal","agent":"claude"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d body = %s", rec.Code, rec.Body.String())
	}
	var listed struct {
		Templates []WorkspaceTemplate `json:"templates"`
	}
	_ = json.NewDecoder(doJSON(t, handler, http.MethodGet, "/workspace-templates", "").Body).Decode(&listed)
	if len(listed.Templates) != 1 || listed.Templates[0].Image != "docker.io/owner/slides:v2" || listed.Templates[0].Agent != "claude" {
		t.Fatalf("listed = %+v", listed.Templates)
	}
	if rec := doJSON(t, handler, http.MethodDelete, "/workspace-templates/"+created.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d", rec.Code)
	}
	if rec := doJSON(t, handler, http.MethodDelete, "/workspace-templates/"+created.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete status = %d", rec.Code)
	}
}

func TestSettingsServeCacheAndApplyChangesWithoutRereading(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	secrets := &fakeSecrets{stored: map[string]string{}, settings: map[string]string{}}
	srv := New(nil, slog.Default())
	srv.SetSecretManager(secrets)
	handler := srv.Handler()
	read := func() settingsResponse {
		var settings settingsResponse
		_ = json.NewDecoder(doJSON(t, handler, http.MethodGet, "/settings", "").Body).Decode(&settings)
		return settings
	}
	calls := func() int {
		secrets.mu.Lock()
		defer secrets.mu.Unlock()
		return secrets.calls
	}

	if read().ClaudeRemoteControl || calls() != 1 {
		t.Fatalf("first read calls = %d", calls())
	}
	doJSON(t, handler, http.MethodPut, "/settings/sandbox", `{"claudeRemoteControl":true}`)
	doJSON(t, handler, http.MethodPut, "/settings/secrets/anthropic", `{"value":"sk-ant-x"}`)
	settings := read()
	anthropic := false
	for _, secret := range settings.Secrets {
		anthropic = anthropic || (secret.Service == "anthropic" && secret.Configured && secret.Source == "sandbox")
	}
	if !settings.ClaudeRemoteControl || !anthropic || calls() != 1 {
		t.Fatalf("after changes settings = %+v calls = %d", settings, calls())
	}

	// A stale cache is still answered at once and refreshed in the background.
	srv.settings.mu.Lock()
	srv.settings.loadedAt = time.Now().Add(-2 * settingsCacheTTL)
	srv.settings.mu.Unlock()
	if !read().ClaudeRemoteControl {
		t.Fatal("stale read lost cached value")
	}
	deadline := time.Now().Add(2 * time.Second)
	for calls() != 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if calls() != 2 {
		t.Fatalf("background refresh calls = %d", calls())
	}
}

func TestAutoStartDefaultsAndToggle(t *testing.T) {
	srv := New(nil, slog.Default())
	srv.setSession(&Session{ID: "a", Status: "running", Mode: "terminal", RepositoryURL: "r", WorkspacePath: t.TempDir()})
	handler := srv.Handler()
	if rec := doJSON(t, handler, http.MethodPut, "/sessions/a/auto-start", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing value status = %d", rec.Code)
	}
	if rec := doJSON(t, handler, http.MethodPut, "/sessions/missing/auto-start", `{"autoStart":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("missing session status = %d", rec.Code)
	}
	if rec := doJSON(t, handler, http.MethodPut, "/sessions/a/auto-start", `{"autoStart":true}`); rec.Code != http.StatusOK || !srv.sessionSnapshot("a").AutoStart {
		t.Fatalf("enable status = %d", rec.Code)
	}
	doJSON(t, handler, http.MethodPut, "/sessions/a/auto-start", `{"autoStart":false}`)
	if srv.sessionSnapshot("a").AutoStart {
		t.Fatal("auto-start still on")
	}
	// Pinning as Main turns auto-start on, like creating a Main sandbox.
	if updated := srv.setSessionMain("a", true); updated == nil || !updated.AutoStart {
		t.Fatalf("pinned = %+v", updated)
	}
}

func TestScheduledRunRecordsAgentAndScheduleName(t *testing.T) {
	ran := make(chan config.RunConfig, 1)
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
		ran <- cfg
		return nil
	}, slog.Default())
	handler := srv.Handler()
	rec := doJSON(t, handler, http.MethodPost, "/schedules", `{"name":"Nightly audit","cron":"@daily","task":{"repo":"https://git.example.com/o/r.git","task":"audit","agent":"claude","model":"opus"}}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body = %s", rec.Code, rec.Body.String())
	}
	var schedule Schedule
	_ = json.NewDecoder(rec.Body).Decode(&schedule)
	if schedule.Task.Agent != "claude" {
		t.Fatalf("schedule agent = %q", schedule.Task.Agent)
	}
	rec = doJSON(t, handler, http.MethodPost, "/schedules/"+schedule.ID+"/run", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("run status = %d body = %s", rec.Code, rec.Body.String())
	}
	var task Task
	_ = json.NewDecoder(rec.Body).Decode(&task)
	if task.Agent != "claude" || task.ScheduleName != "Nightly audit" {
		t.Fatalf("task agent %q, schedule name %q", task.Agent, task.ScheduleName)
	}
	select {
	case cfg := <-ran:
		if cfg.Agent != "claude" || cfg.Model != "opus" || cfg.Template != "docker/sandbox-templates:claude-code" {
			t.Fatalf("run config agent %q model %q template %q", cfg.Agent, cfg.Model, cfg.Template)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the run never started")
	}
	if stored := srv.taskSnapshot(task.ID); stored.ScheduleName != "Nightly audit" || stored.Agent != "claude" {
		t.Fatalf("stored task = %+v", stored.TaskDetails)
	}

	// An agent Anvil can't run is refused when the run is asked for.
	if rec := doJSON(t, handler, http.MethodPost, "/tasks", `{"repo":"https://git.example.com/o/r.git","task":"x","agent":"gemini"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown agent status = %d body = %s", rec.Code, rec.Body.String())
	}
}
