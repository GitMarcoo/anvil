package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
)

func TestCreateAndGetTask(t *testing.T) {
	runCh := make(chan config.RunConfig, 1)
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
		runCh <- cfg
		return nil
	}, slog.Default())

	body := `{"repo":"https://forgejo.example.com/owner/repo.git","task":"do work","timeout":"1m","validationCommands":["go test ./..."]}`
	req := httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var created Task
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || (created.Status != "queued" && created.Status != "running" && created.Status != "completed") {
		t.Fatalf("created = %+v", created)
	}

	select {
	case cfg := <-runCh:
		if cfg.RepositoryURL != "https://forgejo.example.com/owner/repo.git" || cfg.Task != "do work" || cfg.Timeout != time.Minute {
			t.Fatalf("cfg = %+v", cfg)
		}
	case <-time.After(time.Second):
		t.Fatal("executor was not called")
	}

	req = httptest.NewRequest(http.MethodGet, "/tasks/"+created.ID, nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/tasks", nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), created.ID) {
		t.Fatalf("list status = %d body = %s", w.Code, w.Body.String())
	}
}

func TestConfigAndOpenAPI(t *testing.T) {
	t.Setenv("ANVIL_MODEL", "opencode/gpt-5.6-luna")
	t.Setenv("ANVIL_SMALL_MODEL", "opencode/deepseek-v4-flash-free")
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default())
	if !json.Valid([]byte(openAPISpec)) || !strings.Contains(openAPISpec, "/tasks/{id}/events") || !strings.Contains(openAPISpec, "externalId") {
		t.Fatal("OpenAPI spec is invalid or missing Hermes task contract")
	}
	for _, path := range []string{"/config", "/repositories", "/openapi.json"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s status = %d body = %s", path, w.Code, w.Body.String())
		}
		if path == "/config" && !strings.Contains(w.Body.String(), `"defaultSmallModel":"opencode/deepseek-v4-flash-free"`) {
			t.Fatalf("config missing small model: %s", w.Body.String())
		}
	}
}

func TestRootRedirectsToUI(t *testing.T) {
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default())
	srv.SetUIDir("/tmp/anvil-ui")

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)

	if w.Code != http.StatusFound {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Location"); got != "/ui/" {
		t.Fatalf("Location = %q", got)
	}
}

func TestSessionBranchRoutes(t *testing.T) {
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")

	srv := NewWithSessions(nil, nil, nil, slog.Default())
	srv.SetGitClient(gitpkg.NewClient())
	srv.setSession(&Session{ID: "branch-session", Status: "running", WorkspacePath: repo})
	get := httptest.NewRecorder()
	srv.Handler().ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/sessions/branch-session/branches", nil))
	if get.Code != http.StatusOK {
		t.Fatalf("get branches status = %d body = %s", get.Code, get.Body.String())
	}
	var state gitpkg.BranchState
	if err := json.NewDecoder(get.Body).Decode(&state); err != nil {
		t.Fatal(err)
	}
	if state.Current != "main" {
		t.Fatalf("initial branch state = %+v", state)
	}

	create := httptest.NewRecorder()
	srv.Handler().ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/sessions/branch-session/branches", strings.NewReader(`{"name":"feature/ui"}`)))
	if create.Code != http.StatusOK || !strings.Contains(create.Body.String(), `"current":"feature/ui"`) {
		t.Fatalf("create branch status = %d body = %s", create.Code, create.Body.String())
	}
	switchBranch := httptest.NewRecorder()
	srv.Handler().ServeHTTP(switchBranch, httptest.NewRequest(http.MethodPut, "/sessions/branch-session/branches", strings.NewReader(`{"name":"main"}`)))
	if switchBranch.Code != http.StatusOK || !strings.Contains(switchBranch.Body.String(), `"current":"main"`) {
		t.Fatalf("switch branch status = %d body = %s", switchBranch.Code, switchBranch.Body.String())
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("review me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "notes.txt"), []byte("not staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	review := httptest.NewRecorder()
	srv.Handler().ServeHTTP(review, httptest.NewRequest(http.MethodGet, "/sessions/branch-session/diff", nil))
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), "review me") || !strings.Contains(review.Body.String(), `"addedUntracked":["notes.txt"]`) {
		t.Fatalf("get session diff status = %d body = %s", review.Code, review.Body.String())
	}
}

func TestSessionAgentAPIRequestsManifest(t *testing.T) {
	workspacePath := t.TempDir()
	manifestPath := filepath.Join(workspacePath, ".anvil", "api-requests.json")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	validManifest := `{"version":1,"requests":[{"name":"List items","method":"GET","path":"/api/items","headers":{"Accept":"application/json"}},{"name":"Create item","method":"POST","path":"/api/items","body":{"name":"Example"}}]}`
	if err := os.WriteFile(manifestPath, []byte(validManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := NewWithSessions(nil, nil, nil, slog.Default())
	srv.setSession(&Session{ID: "api-session", Status: "running", WorkspacePath: workspacePath})
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/api-session/api-requests", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("get agent requests status = %d body = %s", response.Code, response.Body.String())
	}
	var collection struct {
		Requests []AgentAPIRequest `json:"requests"`
	}
	if err := json.NewDecoder(response.Body).Decode(&collection); err != nil {
		t.Fatal(err)
	}
	if len(collection.Requests) != 2 || collection.Requests[0].Name != "List items" || collection.Requests[1].Method != http.MethodPost {
		t.Fatalf("agent API requests = %+v", collection.Requests)
	}

	invalidManifest := `{"version":1,"requests":[{"name":"External URL","method":"GET","path":"https://example.com"}]}`
	if err := os.WriteFile(manifestPath, []byte(invalidManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/api-session/api-requests", nil))
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid agent requests status = %d body = %s", response.Code, response.Body.String())
	}
}

// The sandbox can swap the manifest for a link between the checks and the
// read, so the handler must never follow one out of the workspace.
func TestSessionAgentAPIRequestsNeverFollowALinkOutOfTheWorkspace(t *testing.T) {
	workspacePath := t.TempDir()
	hostFile := filepath.Join(t.TempDir(), "host.json")
	if err := os.WriteFile(hostFile, []byte(`{"requests":[{"name":"host-file","method":"GET","path":"/"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(workspacePath, ".anvil", "api-requests.json")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(workspacePath, ".anvil", "regular.json")
	srv := NewWithSessions(nil, nil, nil, slog.Default())
	srv.setSession(&Session{ID: "api-session", Status: "running", WorkspacePath: workspacePath})

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.WriteFile(regular, []byte(`{"requests":[]}`), 0o644)
			_ = os.Rename(regular, manifestPath)
			tmp := manifestPath + ".link"
			_ = os.Symlink(hostFile, tmp)
			_ = os.Rename(tmp, manifestPath)
		}
	}()
	defer func() { close(stop); <-done }()
	for i := 0; i < 1000; i++ {
		response := httptest.NewRecorder()
		srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/sessions/api-session/api-requests", nil))
		if strings.Contains(response.Body.String(), "host-file") {
			t.Fatalf("request %d returned a file outside the workspace: %s", i, response.Body.String())
		}
	}
}

func TestListRepositories(t *testing.T) {
	forgejo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/user/repos" || r.URL.Query().Get("limit") != "100" {
			t.Fatalf("unexpected Forgejo request: %s %s", r.Method, r.URL.String())
		}
		if r.Header.Get("Authorization") != "token secret" {
			t.Fatalf("Authorization = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`[
			{"full_name":"zeta/repo","ssh_url":"ssh://git@example.com/zeta/repo.git","html_url":"https://example.com/zeta/repo"},
			{"full_name":"alpha/repo","clone_url":"https://example.com/alpha/repo.git","html_url":"https://example.com/alpha/repo"}
		]`))
	}))
	defer forgejo.Close()
	t.Setenv("ANVIL_FORGEJO_URL", forgejo.URL)
	t.Setenv("ANVIL_FORGEJO_TOKEN", "secret")

	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default())
	req := httptest.NewRequest(http.MethodGet, "/repositories", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	if got := w.Body.String(); !strings.Contains(got, `"fullName":"alpha/repo"`) || !strings.Contains(got, `"cloneUrl":"https://example.com/alpha/repo.git"`) || !strings.Contains(got, `"fullName":"zeta/repo"`) {
		t.Fatalf("repositories = %s", got)
	}
	if strings.Index(w.Body.String(), "alpha/repo") > strings.Index(w.Body.String(), "zeta/repo") {
		t.Fatalf("repositories are not sorted: %s", w.Body.String())
	}
}

func TestAPIEndpointsDoNotRequireAuthorization(t *testing.T) {
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default())
	for _, path := range []string{"/healthz", "/sessions", "/tasks"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want %d", path, w.Code, http.StatusOK)
		}
	}
}

func TestCreateTaskInvalidTimeout(t *testing.T) {
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default())
	body := []byte(`{"repo":"https://forgejo.example.com/owner/repo.git","task":"do work","timeout":"wat"}`)
	req := httptest.NewRequest(http.MethodPost, "/tasks", bytes.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
}

func TestTaskEventsReplay(t *testing.T) {
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil }, slog.Default())
	srv.setTask(&Task{ID: "task-1", ExternalID: "hermes-1", Status: "queued"})
	srv.emitTaskEvent("task-1", "task.queued", "queued", "queued", "Task accepted", nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/tasks/task-1/events", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "event: task.queued") || !strings.Contains(w.Body.String(), `"externalId":"hermes-1"`) {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
}

func TestCancelTask(t *testing.T) {
	srv := New(func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
		<-ctx.Done()
		return ctx.Err()
	}, slog.Default())
	srv.setTask(&Task{ID: "task-1", Status: "running"})
	ctx, cancel := context.WithCancel(context.Background())
	srv.mu.Lock()
	srv.taskCancels["task-1"] = cancel
	srv.mu.Unlock()

	req := httptest.NewRequest(http.MethodPost, "/tasks/task-1/cancel", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("task context was not cancelled")
	}
	srv.mu.RLock()
	events := append([]TaskEvent(nil), srv.taskEventLog["task-1"]...)
	srv.mu.RUnlock()
	if len(events) != 1 || events[0].Type != "task.cancellation_requested" {
		t.Fatalf("cancellation event log = %+v", events)
	}
}

func TestCancelledQueuedTaskDoesNotWaitForRunner(t *testing.T) {
	executed := false
	srv := New(func(context.Context, config.RunConfig, *slog.Logger) error {
		executed = true
		return nil
	}, slog.Default())
	srv.runs <- struct{}{}
	srv.setTask(&Task{ID: "queued-task", Status: "queued", Phase: "queued"})
	ctx, cancel := context.WithCancel(context.Background())
	srv.mu.Lock()
	srv.taskCancels["queued-task"] = cancel
	srv.mu.Unlock()
	done := make(chan struct{})
	go func() {
		srv.runTask(ctx, "queued-task", config.RunConfig{})
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled queued task waited for the active runner")
	}
	if executed {
		t.Fatal("cancelled queued task still executed")
	}
	if task := srv.taskSnapshot("queued-task"); task.Status != "cancelled" || task.Phase != "cancelled" {
		t.Fatalf("queued task after cancellation = %+v", task)
	}
	if len(srv.runs) != 1 {
		t.Fatalf("active runner slot count = %d, want 1", len(srv.runs))
	}
}

func TestCreateGetAndDeleteSession(t *testing.T) {
	createCh := make(chan string, 1)
	removeCh := make(chan string, 1)
	srv := NewWithSessions(
		func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil },
		func(ctx context.Context, req CreateSessionRequest, id string, logger *slog.Logger) (*Session, error) {
			createCh <- id
			return &Session{ID: id, Status: "running", Mode: "opencode-tui", Model: req.Model, RepositoryURL: req.RepositoryURL, WorkspacePath: "/workspace/repo", Sandbox: sandboxInfo(id, req.PublishPorts)}, nil
		},
		func(ctx context.Context, session *Session, logger *slog.Logger) error {
			removeCh <- session.ID
			return nil
		},
		slog.Default(),
	)

	body := `{"repo":"https://forgejo.example.com/owner/repo.git","mode":"opencode-tui","model":"openai/gpt-5.5","debugEnabled":true,"publishPorts":["4096"]}`
	req := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var created Session
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Title != "" || created.Model != "openai/gpt-5.5" || !created.DebugEnabled || created.Sandbox == nil || created.Sandbox.Name == "" {
		t.Fatalf("created = %+v", created)
	}

	select {
	case <-createCh:
	case <-time.After(time.Second):
		t.Fatal("session creator was not called")
	}

	req = httptest.NewRequest(http.MethodGet, "/sessions/"+created.ID, nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/sessions", nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), created.ID) {
		t.Fatalf("list status = %d body = %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodDelete, "/sessions/"+created.ID, nil)
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	select {
	case got := <-removeCh:
		if got != created.ID {
			t.Fatalf("removed id = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("session remover was not called")
	}
}

func TestMainSandboxIsUniquePerRepository(t *testing.T) {
	srv := NewWithSessions(nil, nil, nil, slog.Default())
	first := &Session{ID: "main-one", Status: "running", RepositoryURL: "ssh://git@example.com/team/repo.git", WorkspacePath: "/work/one", IsMain: true}
	second := &Session{ID: "main-two", Status: "running", RepositoryURL: first.RepositoryURL, WorkspacePath: "/work/two"}
	srv.setSession(first)
	srv.setSession(second)
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/sessions/main-two/main", strings.NewReader(`{"isMain":true}`)))
	if response.Code != http.StatusOK {
		t.Fatalf("set main status = %d body = %s", response.Code, response.Body.String())
	}
	firstMain := srv.sessionSnapshot(first.ID).IsMain
	secondMain := srv.sessionSnapshot(second.ID).IsMain
	if firstMain || !secondMain {
		t.Fatalf("main flags after promotion: first=%v second=%v", firstMain, secondMain)
	}
}

func TestCreatingMainSessionReplacesExistingRepositoryMain(t *testing.T) {
	const repo = "ssh://git@example.com/team/daily-dashboard.git"
	srv := NewWithSessions(
		nil,
		func(_ context.Context, req CreateSessionRequest, id string, _ *slog.Logger) (*Session, error) {
			return &Session{ID: id, Status: "running", RepositoryURL: req.RepositoryURL, IsMain: req.IsMain, WorkspacePath: "/work/" + id}, nil
		},
		nil,
		slog.Default(),
	)
	srv.setSession(&Session{ID: "old-main", Status: "running", RepositoryURL: repo, IsMain: true})
	srv.setSession(&Session{ID: "new-main", Status: "creating", RepositoryURL: repo})

	srv.runSessionCreate("new-main", CreateSessionRequest{RepositoryURL: repo, IsMain: true})

	if old := srv.sessionSnapshot("old-main"); old.IsMain {
		t.Fatal("previous Main session remained pinned after new Main session creation")
	}
	if current := srv.sessionSnapshot("new-main"); !current.IsMain || current.Status != "running" {
		t.Fatalf("new Main session = %+v, want running and pinned", current)
	}
}

func TestCreateSessionPreservesMainChoiceWhenStartupFails(t *testing.T) {
	srv := NewWithSessions(nil,
		func(_ context.Context, _ CreateSessionRequest, id string, _ *slog.Logger) (*Session, error) {
			return &Session{ID: id, WorkspacePath: "/work/" + id}, errors.New("port lookup timed out")
		}, nil, slog.Default())
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(`{"repo":"ssh://git@example.com/team/repo.git","mode":"opencode-web","isMain":true}`)))
	if response.Code != http.StatusAccepted {
		t.Fatalf("create status = %d, body = %s", response.Code, response.Body.String())
	}
	var accepted Session
	if err := json.Unmarshal(response.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	if !accepted.IsMain {
		t.Fatal("accepted session lost requested Main flag")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		current := srv.sessionSnapshot(accepted.ID)
		if current.Status == "failed" {
			if !current.IsMain {
				t.Fatal("failed session lost Main flag needed for restart")
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("session did not finish failing")
}

func TestDeletingWhileSessionCreatesCleansLateWorkspace(t *testing.T) {
	creating := make(chan struct{})
	releaseCreate := make(chan struct{})
	removedWorkspace := make(chan string, 2)
	srv := NewWithSessions(
		nil,
		func(_ context.Context, req CreateSessionRequest, id string, _ *slog.Logger) (*Session, error) {
			close(creating)
			<-releaseCreate
			return &Session{ID: id, Status: "running", Mode: "opencode-web", RepositoryURL: req.RepositoryURL, WorkspacePath: "/workspaces/anvil-" + id + "/repo", Sandbox: sandboxInfo(id, req.PublishPorts)}, nil
		},
		func(_ context.Context, session *Session, _ *slog.Logger) error {
			removedWorkspace <- session.WorkspacePath
			return nil
		},
		slog.Default(),
	)

	createRequest := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(`{"repo":"https://forgejo.example.com/owner/repo.git","mode":"opencode-web"}`))
	createResponse := httptest.NewRecorder()
	srv.Handler().ServeHTTP(createResponse, createRequest)
	if createResponse.Code != http.StatusAccepted {
		t.Fatalf("create status = %d body = %s", createResponse.Code, createResponse.Body.String())
	}
	var created Session
	if err := json.NewDecoder(createResponse.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	select {
	case <-creating:
	case <-time.After(time.Second):
		t.Fatal("session creator did not start")
	}

	deleteRequest := httptest.NewRequest(http.MethodDelete, "/sessions/"+created.ID, nil)
	deleteResponse := httptest.NewRecorder()
	srv.Handler().ServeHTTP(deleteResponse, deleteRequest)
	if deleteResponse.Code != http.StatusOK {
		t.Fatalf("delete status = %d body = %s", deleteResponse.Code, deleteResponse.Body.String())
	}
	close(releaseCreate)

	deadline := time.After(time.Second)
	for {
		select {
		case path := <-removedWorkspace:
			if path != "" {
				if path != "/workspaces/anvil-"+created.ID+"/repo" {
					t.Fatalf("late workspace removed = %q", path)
				}
				for _, session := range srv.SessionsSnapshot() {
					if session.ID == created.ID && session.Status != "deleted" {
						t.Fatalf("deleted session status = %q", session.Status)
					}
				}
				return
			}
		case <-deadline:
			t.Fatal("workspace created after deletion was not cleaned up")
		}
	}
}

func TestRunSessionCreatePreservesWorkspaceOnFailure(t *testing.T) {
	srv := NewWithSessions(
		nil,
		func(_ context.Context, _ CreateSessionRequest, id string, _ *slog.Logger) (*Session, error) {
			return &Session{ID: id, WorkspacePath: "/workspaces/anvil-session-1/repo", Agent: "opencode", Model: "openai/gpt-5.5", Sandbox: &Sandbox{Name: "anvil-session-1", PublishedPorts: []string{"4096"}}}, errors.New("sandbox OAuth refresh timed out")
		},
		nil,
		slog.Default(),
	)
	srv.setSession(&Session{ID: "session-1", Status: "creating", Mode: "opencode-web"})
	srv.runSessionCreate("session-1", CreateSessionRequest{})

	got := srv.SessionsSnapshot()[0]
	if got.Status != "failed" || got.WorkspacePath != "/workspaces/anvil-session-1/repo" || got.Model != "openai/gpt-5.5" || got.Sandbox == nil {
		t.Fatalf("failed session lost partial workspace state: %+v", got)
	}
}

func TestRecoverSessionWorkspaceFromConfiguredRoot(t *testing.T) {
	root := t.TempDir()
	repositoryPath := filepath.Join(root, "anvil-session-1", "repo")
	if err := os.MkdirAll(repositoryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANVIL_WORKSPACE_ROOT", root)
	if got := recoverSessionWorkspace("session-1"); got != repositoryPath {
		t.Fatalf("recovered workspace = %q, want %q", got, repositoryPath)
	}
}

func TestRestartRecoversWorkspaceForLegacyFailedSession(t *testing.T) {
	root := t.TempDir()
	repositoryPath := filepath.Join(root, "anvil-session-1", "repo")
	if err := os.MkdirAll(repositoryPath, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANVIL_WORKSPACE_ROOT", root)

	restarted := make(chan *Session, 1)
	srv := NewWithSessions(nil, nil, nil, slog.Default())
	srv.SetSessionRestarter(func(_ context.Context, session *Session, _ *slog.Logger) { restarted <- session })
	srv.setSession(&Session{ID: "session-1", Status: "failed", Mode: "opencode-web", Sandbox: &Sandbox{Name: "anvil-session-1"}})
	req := httptest.NewRequest(http.MethodPost, "/sessions/session-1/restart", nil)
	response := httptest.NewRecorder()
	srv.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	var accepted Session
	if err := json.NewDecoder(response.Body).Decode(&accepted); err != nil {
		t.Fatal(err)
	}
	if accepted.Status != "restoring" || accepted.WorkspacePath != repositoryPath {
		t.Fatalf("accepted session = %+v", accepted)
	}
	select {
	case got := <-restarted:
		if got.Status != "failed" || got.WorkspacePath != repositoryPath {
			t.Fatalf("restarter session = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("session restarter was not called")
	}
}

func TestPublishSession(t *testing.T) {
	createCh := make(chan string, 1)
	publishCh := make(chan PublishSessionRequest, 1)
	srv := NewWithSessionPublisher(
		func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error { return nil },
		func(ctx context.Context, req CreateSessionRequest, id string, logger *slog.Logger) (*Session, error) {
			createCh <- id
			return &Session{ID: id, Status: "running", Mode: "opencode-web", RepositoryURL: req.RepositoryURL, WorkspacePath: "/workspace/repo", Sandbox: sandboxInfo(id, req.PublishPorts)}, nil
		},
		nil,
		func(ctx context.Context, session *Session, req PublishSessionRequest, logger *slog.Logger) (PublishSessionResponse, error) {
			publishCh <- req
			return PublishSessionResponse{SessionID: session.ID, Status: "published", Branch: "agent/session-" + session.ID, Commit: "abc123", PullRequestURL: "https://forgejo.example.com/pulls/1", ChangedFiles: 1}, nil
		},
		slog.Default(),
	)

	body := `{"repo":"https://forgejo.example.com/owner/repo.git","mode":"opencode-web"}`
	req := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(body))
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	var created Session
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	select {
	case <-createCh:
	case <-time.After(time.Second):
		t.Fatal("session creator was not called")
	}

	req = httptest.NewRequest(http.MethodPost, "/sessions/"+created.ID+"/publish", strings.NewReader(`{"createPR":true,"validationCommands":["go test ./..."]}`))
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", w.Code, w.Body.String())
	}
	select {
	case got := <-publishCh:
		if !got.CreatePR || len(got.ValidationCommands) != 1 || got.ValidationCommands[0] != "go test ./..." {
			t.Fatalf("publish request = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("session publisher was not called")
	}
	if !strings.Contains(w.Body.String(), "https://forgejo.example.com/pulls/1") {
		t.Fatalf("response body = %s", w.Body.String())
	}
}
