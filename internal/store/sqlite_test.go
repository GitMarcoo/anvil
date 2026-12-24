package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anvil/internal/server"
)

func TestSQLiteSessionRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anvil.db")
	store, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	createdAt := time.Date(2026, 8, 10, 21, 0, 0, 0, time.UTC)
	session := &server.Session{
		ID:            "session-1",
		Status:        "running",
		Mode:          "opencode-web",
		Title:         "Fix flaky tests",
		Model:         "openai/gpt-5.5",
		Template:      "docker.io/owner/anvil-slides:v1",
		DebugEnabled:  true,
		IDEAccessUser: "marco",
		IsMain:        true,
		AutoStart:     true,
		RepositoryURL: "ssh://git@example.com/owner/repo.git",
		WorkspacePath: "/var/lib/anvil/workspaces/anvil-session-1/repo",
		Sandbox: &server.Sandbox{
			Name:              "anvil-session-1",
			SSHHost:           "anvil-session-1.sbx",
			AttachCommand:     "sbx run --name anvil-session-1",
			ShellCommand:      "sbx exec -it anvil-session-1 bash",
			WebURL:            "http://localhost:32768",
			OpenCodeSessionID: "ses_123",
			PublishedPorts:    []string{"4096"},
		},
		PublishBranch:       "agent/session-session-1",
		PullRequestURL:      "https://forgejo.example.com/pulls/1",
		PullRequestURLs:     []string{"https://forgejo.example.com/pulls/0", "https://forgejo.example.com/pulls/1"},
		LastPublishedCommit: "abc123",
		CreatedAt:           createdAt,
	}
	if err := store.SaveSession(context.Background(), session); err != nil {
		t.Fatal(err)
	}

	loaded, err := store.LoadSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 {
		t.Fatalf("loaded sessions = %d, want 1", len(loaded))
	}
	got := loaded[0]
	if got.ID != session.ID || got.Status != session.Status || got.Title != session.Title || got.Model != session.Model || got.Template != session.Template || got.WorkspacePath != session.WorkspacePath || got.DebugEnabled != session.DebugEnabled || got.IDEAccessUser != session.IDEAccessUser || got.IsMain != session.IsMain || got.AutoStart != session.AutoStart {
		t.Fatalf("loaded session = %+v", got)
	}
	if got.Sandbox == nil || got.Sandbox.WebURL != session.Sandbox.WebURL || got.Sandbox.OpenCodeSessionID != session.Sandbox.OpenCodeSessionID || len(got.Sandbox.PublishedPorts) != 1 {
		t.Fatalf("loaded sandbox = %+v", got.Sandbox)
	}
	if got.PublishBranch != session.PublishBranch || got.PullRequestURL != session.PullRequestURL || strings.Join(got.PullRequestURLs, " ") != strings.Join(session.PullRequestURLs, " ") || got.LastPublishedCommit != session.LastPublishedCommit {
		t.Fatalf("loaded publish metadata = %+v", got)
	}
}

func TestSQLiteTaskRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anvil.db")
	store, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	task := &server.Task{
		ID:         "task-1",
		ExternalID: "hermes-42",
		Status:     "completed",
		Phase:      "completed",
		Message:    "Task completed",
		Mode:       "run",
		Sandbox:    &server.Sandbox{Name: "anvil-task-1"},
		CreatedAt:  time.Date(2026, 8, 10, 21, 0, 0, 0, time.UTC),
		StartedAt:  time.Date(2026, 8, 10, 21, 1, 0, 0, time.UTC),
		EndedAt:    time.Date(2026, 8, 10, 21, 5, 0, 0, time.UTC),
	}
	if err := store.SaveTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadTasks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 1 || loaded[0].ExternalID != task.ExternalID || loaded[0].Status != task.Status || loaded[0].Sandbox == nil || loaded[0].Sandbox.Name != task.Sandbox.Name {
		t.Fatalf("loaded tasks = %+v", loaded)
	}
}

func TestSchedulesAndTaskDetailsRoundTrip(t *testing.T) {
	store, err := OpenSQLite(filepath.Join(t.TempDir(), "anvil.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	schedule := &server.Schedule{ID: "sched-1", Name: "Nightly", Cron: "@daily", Enabled: true, CreatedAt: time.Now().UTC(), Task: server.CreateTaskRequest{RepositoryURL: "https://git.example.com/o/r.git", Task: "x"}}
	if err := store.SaveSchedule(ctx, schedule); err != nil {
		t.Fatal(err)
	}
	schedule.Enabled = false
	if err := store.SaveSchedule(ctx, schedule); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadSchedules(ctx)
	if err != nil || len(loaded) != 1 || loaded[0].Enabled || loaded[0].Task.Task != "x" {
		t.Fatalf("schedules = %+v, err = %v", loaded, err)
	}
	if err := store.DeleteSchedule(ctx, "sched-1"); err != nil {
		t.Fatal(err)
	}
	task := &server.Task{ID: "t1", Status: "completed", CreatedAt: time.Now().UTC(), TaskDetails: server.TaskDetails{Repo: "r", PullRequestURL: "https://pr", ScheduleID: "sched-1"}}
	if err := store.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	tasks, err := store.LoadTasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].PullRequestURL != "https://pr" || tasks[0].ScheduleID != "sched-1" {
		t.Fatalf("tasks = %+v, err = %v", tasks, err)
	}
}

func TestWorkspaceTemplatesRoundTrip(t *testing.T) {
	store, err := OpenSQLite(filepath.Join(t.TempDir(), "anvil.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	template := &server.WorkspaceTemplate{ID: "tmpl-1", Name: "Slides", Image: "docker.io/owner/anvil-slides:v1", Mode: "terminal", Agent: "claude", CreatedAt: time.Now().UTC()}
	if err := store.SaveWorkspaceTemplate(ctx, template); err != nil {
		t.Fatal(err)
	}
	template.Description = "Marp and python-pptx"
	if err := store.SaveWorkspaceTemplate(ctx, template); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.LoadWorkspaceTemplates(ctx)
	if err != nil || len(loaded) != 1 || loaded[0].Description != template.Description || loaded[0].Image != template.Image {
		t.Fatalf("loaded = %+v err = %v", loaded, err)
	}
	if err := store.DeleteWorkspaceTemplate(ctx, "tmpl-1"); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := store.LoadWorkspaceTemplates(ctx); len(loaded) != 0 {
		t.Fatalf("templates after delete = %+v", loaded)
	}
}

func TestAutoStartMigrationEnablesExistingMainSandboxes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anvil.db")
	store, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, session := range []*server.Session{
		{ID: "main", Status: "stopped", Mode: "terminal", IsMain: true, CreatedAt: time.Now().UTC()},
		{ID: "plain", Status: "stopped", Mode: "terminal", CreatedAt: time.Now().UTC()},
	} {
		if err := store.SaveSession(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a database from before auto-start existed.
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE sessions DROP COLUMN auto_start`); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store, err = OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	loaded, err := store.LoadSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, session := range loaded {
		got[session.ID] = session.AutoStart
	}
	if !got["main"] || got["plain"] {
		t.Fatalf("auto-start after migration = %v", got)
	}
}

func TestBrain2SettingsRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anvil.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, owner := range []string{"", "u1"} {
		settings := &server.Brain2Settings{OwnerID: owner, URL: "https://brain2.example.test/ingest", Token: "v1:sealed", LeaveOut: []string{"https://git.example.test/o/app.git"}, Forgotten: []string{"sess-1"}, CreatedAt: time.Now().UTC()}
		if err := db.SaveBrain2Settings(ctx, settings); err != nil {
			t.Fatal(err)
		}
	}
	// Saving again replaces the row.
	if err := db.SaveBrain2Settings(ctx, &server.Brain2Settings{OwnerID: "u1", URL: "https://other.example.test", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = OpenSQLite(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	loaded, err := db.LoadBrain2Settings(ctx)
	if err != nil || len(loaded) != 2 {
		t.Fatalf("loaded %d, %v", len(loaded), err)
	}
	byOwner := map[string]*server.Brain2Settings{}
	for _, settings := range loaded {
		byOwner[settings.OwnerID] = settings
	}
	if first := byOwner[""]; first == nil || first.Token != "v1:sealed" || first.Forgotten[0] != "sess-1" || byOwner["u1"].URL != "https://other.example.test" {
		t.Fatalf("loaded = %+v %+v", byOwner[""], byOwner["u1"])
	}
}

func TestNotesRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anvil.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	note := &server.Note{ID: "note-1", OwnerID: "u1", Source: "preview", Comment: "Button cut off", Element: &server.NoteElement{Selector: "button.checkout"}, Screenshot: true, Status: "open", CreatedAt: time.Now().UTC()}
	if err := db.SaveNote(ctx, note); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveNote(ctx, &server.Note{ID: "note-2", OwnerID: "u1", Comment: "gone", Status: "done", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteNote(ctx, "note-2"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = OpenSQLite(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	loaded, err := db.LoadNotes(ctx)
	if err != nil || len(loaded) != 1 || loaded[0].OwnerID != "u1" || loaded[0].Element.Selector != "button.checkout" || !loaded[0].Screenshot {
		t.Fatalf("loaded = %+v, %v", loaded, err)
	}
}

func TestUserPreferencesRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "anvil.db")
	db, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	model, effort := "claude-opus-5-6", ""
	if err := db.SaveUserPreferences(ctx, &server.UserPreferences{OwnerID: "u1", ClaudeModel: &model, ClaudeEffort: &effort, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if db, err = OpenSQLite(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	loaded, err := db.LoadUserPreferences(ctx)
	if err != nil || len(loaded) != 1 || *loaded[0].ClaudeModel != model || loaded[0].ClaudeEffort == nil || *loaded[0].ClaudeEffort != "" {
		t.Fatalf("loaded = %+v, %v", loaded, err)
	}
}
