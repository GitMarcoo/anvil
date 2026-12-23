package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"anvil/internal/server"

	_ "modernc.org/sqlite"
)

type SQLite struct {
	db *sql.DB
}

func OpenSQLite(path string) (*SQLite, error) {
	if path == "" {
		return nil, fmt.Errorf("sqlite path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	// WAL lets reads continue while something writes, and the busy timeout
	// makes concurrent writers wait instead of failing with SQLITE_BUSY.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	s := &SQLite{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	// The database holds password hashes and sealed secrets: owner-only.
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(file, 0o600); err != nil && !os.IsNotExist(err) {
			_ = db.Close()
			return nil, fmt.Errorf("restrict database permissions: %w", err)
		}
	}
	return s, nil
}

func (s *SQLite) Close() error {
	return s.db.Close()
}

func (s *SQLite) migrate(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS sessions (
		id TEXT PRIMARY KEY,
		status TEXT NOT NULL,
		error TEXT NOT NULL DEFAULT '',
		mode TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL DEFAULT '',
		debug_enabled INTEGER NOT NULL DEFAULT 0,
		ide_access_user TEXT NOT NULL DEFAULT '',
		is_main INTEGER NOT NULL DEFAULT 0,
		repo TEXT NOT NULL DEFAULT '',
		workspace_path TEXT NOT NULL DEFAULT '',
		sandbox_name TEXT NOT NULL DEFAULT '',
		ssh_host TEXT NOT NULL DEFAULT '',
		attach_command TEXT NOT NULL DEFAULT '',
		shell_command TEXT NOT NULL DEFAULT '',
		web_url TEXT NOT NULL DEFAULT '',
		open_code_session_id TEXT NOT NULL DEFAULT '',
		published_ports TEXT NOT NULL DEFAULT '[]',
		created_at TEXT NOT NULL,
		ended_at TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		return fmt.Errorf("migrate sessions: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS tasks (
		id TEXT PRIMARY KEY,
		external_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL,
		phase TEXT NOT NULL DEFAULT '',
		message TEXT NOT NULL DEFAULT '',
		error TEXT NOT NULL DEFAULT '',
		mode TEXT NOT NULL DEFAULT '',
		sandbox_json TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		started_at TEXT NOT NULL DEFAULT '',
		ended_at TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return fmt.Errorf("migrate tasks: %w", err)
	}
	for _, column := range []struct {
		name string
		def  string
	}{
		{name: "title", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "model", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "debug_enabled", def: "INTEGER NOT NULL DEFAULT 0"},
		{name: "ide_access_user", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "is_main", def: "INTEGER NOT NULL DEFAULT 0"},
		{name: "agent", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "publish_branch", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "pull_request_url", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "last_published_commit", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "template", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "owner_id", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "sleep_reason", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "keep_awake_until", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "threads_json", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "labels_json", def: "TEXT NOT NULL DEFAULT ''"},
		{name: "pull_request_urls_json", def: "TEXT NOT NULL DEFAULT ''"},
	} {
		if _, err := s.addColumnIfMissing(ctx, "sessions", column.name, column.def); err != nil {
			return err
		}
	}
	added, err := s.addColumnIfMissing(ctx, "sessions", "auto_start", "INTEGER NOT NULL DEFAULT 0")
	if err != nil {
		return err
	}
	if added {
		// Main sandboxes start automatically by default, including existing ones.
		if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET auto_start = is_main`); err != nil {
			return fmt.Errorf("default auto_start: %w", err)
		}
	}
	if _, err := s.addColumnIfMissing(ctx, "tasks", "details_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if _, err := s.addColumnIfMissing(ctx, "tasks", "owner_id", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.migrateAuth(ctx); err != nil {
		return err
	}
	if err := s.migrateConnections(ctx); err != nil {
		return err
	}
	if err := s.migrateIntegrations(ctx); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schedules (
		id TEXT PRIMARY KEY,
		schedule_json TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrate schedules: %w", err)
	}
	for _, table := range []string{"review_repos", "review_loops", "brain2_settings", "notes", "user_preferences"} {
		if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (
			id TEXT PRIMARY KEY,
			item_json TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`); err != nil {
			return fmt.Errorf("migrate %s: %w", table, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS workspace_templates (
		id TEXT PRIMARY KEY,
		template_json TEXT NOT NULL,
		created_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("migrate workspace templates: %w", err)
	}
	return nil
}

func (s *SQLite) LoadTasks(ctx context.Context) ([]*server.Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, owner_id, external_id, status, phase, message, error, mode, sandbox_json, created_at, started_at, ended_at, details_json FROM tasks ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []*server.Task
	for rows.Next() {
		var task server.Task
		var sandboxJSON, createdAt, startedAt, endedAt, detailsJSON string
		if err := rows.Scan(&task.ID, &task.OwnerID, &task.ExternalID, &task.Status, &task.Phase, &task.Message, &task.Error, &task.Mode, &sandboxJSON, &createdAt, &startedAt, &endedAt, &detailsJSON); err != nil {
			return nil, err
		}
		if detailsJSON != "" {
			if err := json.Unmarshal([]byte(detailsJSON), &task.TaskDetails); err != nil {
				return nil, fmt.Errorf("decode details for task %s: %w", task.ID, err)
			}
		}
		if sandboxJSON != "" {
			if err := json.Unmarshal([]byte(sandboxJSON), &task.Sandbox); err != nil {
				return nil, fmt.Errorf("decode sandbox for task %s: %w", task.ID, err)
			}
		}
		var err error
		if task.CreatedAt, err = parseTime(createdAt); err != nil {
			return nil, fmt.Errorf("parse created_at for task %s: %w", task.ID, err)
		}
		if startedAt != "" {
			if task.StartedAt, err = parseTime(startedAt); err != nil {
				return nil, fmt.Errorf("parse started_at for task %s: %w", task.ID, err)
			}
		}
		if endedAt != "" {
			if task.EndedAt, err = parseTime(endedAt); err != nil {
				return nil, fmt.Errorf("parse ended_at for task %s: %w", task.ID, err)
			}
		}
		tasks = append(tasks, &task)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tasks, nil
}

func (s *SQLite) SaveTask(ctx context.Context, task *server.Task) error {
	if task == nil {
		return fmt.Errorf("task is required")
	}
	sandboxJSON := ""
	if task.Sandbox != nil {
		encoded, err := json.Marshal(task.Sandbox)
		if err != nil {
			return err
		}
		sandboxJSON = string(encoded)
	}
	details, err := json.Marshal(task.TaskDetails)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO tasks (id, owner_id, external_id, status, phase, message, error, mode, sandbox_json, created_at, started_at, ended_at, details_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET owner_id=excluded.owner_id, external_id=excluded.external_id, status=excluded.status, phase=excluded.phase, message=excluded.message, error=excluded.error, mode=excluded.mode, sandbox_json=excluded.sandbox_json, created_at=excluded.created_at, started_at=excluded.started_at, ended_at=excluded.ended_at, details_json=excluded.details_json`,
		task.ID, task.OwnerID, task.ExternalID, task.Status, task.Phase, task.Message, task.Error, task.Mode, sandboxJSON, formatTime(task.CreatedAt), formatTime(task.StartedAt), formatTime(task.EndedAt), string(details))
	if err != nil {
		return fmt.Errorf("save task %s: %w", task.ID, err)
	}
	return nil
}

// addColumnIfMissing adds a column and reports whether it had to.
func (s *SQLite) addColumnIfMissing(ctx context.Context, table string, name string, def string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var columnName string
		var columnType string
		var notNull int
		var defaultValue any
		var pk int
		if err := rows.Scan(&cid, &columnName, &columnType, &notNull, &defaultValue, &pk); err != nil {
			return false, err
		}
		if columnName == name {
			return false, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if _, err := s.db.ExecContext(ctx, "ALTER TABLE "+table+" ADD COLUMN "+name+" "+def); err != nil {
		return false, fmt.Errorf("add column %s.%s: %w", table, name, err)
	}
	return true, nil
}

func (s *SQLite) LoadSessions(ctx context.Context) ([]*server.Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, owner_id, sleep_reason, keep_awake_until, threads_json, labels_json, pull_request_urls_json, status, error, mode, agent, title, model, template, debug_enabled, ide_access_user, is_main, auto_start, repo, workspace_path, sandbox_name, ssh_host, attach_command, shell_command, web_url, open_code_session_id, published_ports, publish_branch, pull_request_url, last_published_commit, created_at, ended_at FROM sessions WHERE status != 'deleted' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []*server.Session
	for rows.Next() {
		var session server.Session
		var sandbox server.Sandbox
		var portsJSON string
		var debugEnabled int
		var isMain int
		var autoStart int
		var createdAt string
		var endedAt string
		var keepAwake, threadsJSON, labelsJSON, pullRequestsJSON string
		if err := rows.Scan(&session.ID, &session.OwnerID, &session.SleepReason, &keepAwake, &threadsJSON, &labelsJSON, &pullRequestsJSON, &session.Status, &session.Error, &session.Mode, &session.Agent, &session.Title, &session.Model, &session.Template, &debugEnabled, &session.IDEAccessUser, &isMain, &autoStart, &session.RepositoryURL, &session.WorkspacePath, &sandbox.Name, &sandbox.SSHHost, &sandbox.AttachCommand, &sandbox.ShellCommand, &sandbox.WebURL, &sandbox.OpenCodeSessionID, &portsJSON, &session.PublishBranch, &session.PullRequestURL, &session.LastPublishedCommit, &createdAt, &endedAt); err != nil {
			return nil, err
		}
		if threadsJSON != "" {
			if err := json.Unmarshal([]byte(threadsJSON), &session.Threads); err != nil {
				return nil, fmt.Errorf("decode sessions of workspace %s: %w", session.ID, err)
			}
		}
		if labelsJSON != "" {
			if err := json.Unmarshal([]byte(labelsJSON), &session.Labels); err != nil {
				return nil, fmt.Errorf("decode labels of session %s: %w", session.ID, err)
			}
		}
		if pullRequestsJSON != "" {
			if err := json.Unmarshal([]byte(pullRequestsJSON), &session.PullRequestURLs); err != nil {
				return nil, fmt.Errorf("decode pull requests of session %s: %w", session.ID, err)
			}
		}
		if keepAwake != "" {
			if parsed, err := parseTime(keepAwake); err == nil {
				session.KeepAwakeUntil = parsed
			}
		}
		session.DebugEnabled = debugEnabled != 0
		session.IsMain = isMain != 0
		session.AutoStart = autoStart != 0
		if err := json.Unmarshal([]byte(portsJSON), &sandbox.PublishedPorts); err != nil {
			return nil, fmt.Errorf("decode published ports for session %s: %w", session.ID, err)
		}
		parsed, err := parseTime(createdAt)
		if err != nil {
			return nil, fmt.Errorf("parse created_at for session %s: %w", session.ID, err)
		}
		session.CreatedAt = parsed
		if endedAt != "" {
			parsed, err := parseTime(endedAt)
			if err != nil {
				return nil, fmt.Errorf("parse ended_at for session %s: %w", session.ID, err)
			}
			session.EndedAt = parsed
		}
		if sandbox.Name != "" {
			session.Sandbox = &sandbox
		}
		sessions = append(sessions, &session)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sessions, nil
}

func (s *SQLite) LoadSchedules(ctx context.Context) ([]*server.Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT schedule_json FROM schedules ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var schedules []*server.Schedule
	for rows.Next() {
		var encoded string
		if err := rows.Scan(&encoded); err != nil {
			return nil, err
		}
		var schedule server.Schedule
		if err := json.Unmarshal([]byte(encoded), &schedule); err != nil {
			return nil, fmt.Errorf("decode schedule: %w", err)
		}
		schedules = append(schedules, &schedule)
	}
	return schedules, rows.Err()
}

func (s *SQLite) SaveSchedule(ctx context.Context, schedule *server.Schedule) error {
	encoded, err := json.Marshal(schedule)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO schedules (id, schedule_json, created_at) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET schedule_json=excluded.schedule_json`, schedule.ID, string(encoded), formatTime(schedule.CreatedAt))
	if err != nil {
		return fmt.Errorf("save schedule %s: %w", schedule.ID, err)
	}
	return nil
}

func (s *SQLite) DeleteSchedule(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM schedules WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete schedule %s: %w", id, err)
	}
	return nil
}

func (s *SQLite) LoadWorkspaceTemplates(ctx context.Context) ([]*server.WorkspaceTemplate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT template_json FROM workspace_templates ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var templates []*server.WorkspaceTemplate
	for rows.Next() {
		var encoded string
		if err := rows.Scan(&encoded); err != nil {
			return nil, err
		}
		var template server.WorkspaceTemplate
		if err := json.Unmarshal([]byte(encoded), &template); err != nil {
			return nil, fmt.Errorf("decode workspace template: %w", err)
		}
		templates = append(templates, &template)
	}
	return templates, rows.Err()
}

func (s *SQLite) SaveWorkspaceTemplate(ctx context.Context, template *server.WorkspaceTemplate) error {
	encoded, err := json.Marshal(template)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO workspace_templates (id, template_json, created_at) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET template_json=excluded.template_json`, template.ID, string(encoded), formatTime(template.CreatedAt))
	if err != nil {
		return fmt.Errorf("save workspace template %s: %w", template.ID, err)
	}
	return nil
}

func (s *SQLite) DeleteWorkspaceTemplate(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM workspace_templates WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete workspace template %s: %w", id, err)
	}
	return nil
}

// DeletedSessionWorkspaces returns deleted sessions that still record a
// workspace, so cleanups interrupted by a crash or restart can be finished.
func (s *SQLite) DeletedSessionWorkspaces(ctx context.Context) ([]*server.Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, workspace_path, sandbox_name FROM sessions WHERE status = 'deleted' AND workspace_path != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []*server.Session
	for rows.Next() {
		session := &server.Session{Status: "deleted", Sandbox: &server.Sandbox{}}
		if err := rows.Scan(&session.ID, &session.WorkspacePath, &session.Sandbox.Name); err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

func (s *SQLite) SaveSession(ctx context.Context, session *server.Session) error {
	ports := []string(nil)
	sandbox := server.Sandbox{}
	if session.Sandbox != nil {
		sandbox = *session.Sandbox
		ports = sandbox.PublishedPorts
	}
	portsJSON, err := json.Marshal(ports)
	if err != nil {
		return err
	}
	debugEnabled := 0
	if session.DebugEnabled {
		debugEnabled = 1
	}
	isMain := 0
	if session.IsMain {
		isMain = 1
	}
	autoStart := 0
	if session.AutoStart {
		autoStart = 1
	}
	threadsJSON := ""
	if len(session.Threads) > 0 {
		encoded, err := json.Marshal(session.Threads)
		if err != nil {
			return err
		}
		threadsJSON = string(encoded)
	}
	labelsJSON := ""
	if len(session.Labels) > 0 {
		encoded, err := json.Marshal(session.Labels)
		if err != nil {
			return err
		}
		labelsJSON = string(encoded)
	}
	pullRequestsJSON := ""
	if len(session.PullRequestURLs) > 0 {
		encoded, err := json.Marshal(session.PullRequestURLs)
		if err != nil {
			return err
		}
		pullRequestsJSON = string(encoded)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO sessions (id, owner_id, sleep_reason, keep_awake_until, threads_json, labels_json, pull_request_urls_json, status, error, mode, agent, title, model, template, debug_enabled, ide_access_user, is_main, auto_start, repo, workspace_path, sandbox_name, ssh_host, attach_command, shell_command, web_url, open_code_session_id, published_ports, publish_branch, pull_request_url, last_published_commit, created_at, ended_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET owner_id=excluded.owner_id, sleep_reason=excluded.sleep_reason, keep_awake_until=excluded.keep_awake_until, threads_json=excluded.threads_json, labels_json=excluded.labels_json, pull_request_urls_json=excluded.pull_request_urls_json, status=excluded.status, error=excluded.error, mode=excluded.mode, agent=excluded.agent, title=excluded.title, model=excluded.model, template=excluded.template, debug_enabled=excluded.debug_enabled, ide_access_user=excluded.ide_access_user, is_main=excluded.is_main, auto_start=excluded.auto_start, repo=excluded.repo, workspace_path=excluded.workspace_path, sandbox_name=excluded.sandbox_name, ssh_host=excluded.ssh_host, attach_command=excluded.attach_command, shell_command=excluded.shell_command, web_url=excluded.web_url, open_code_session_id=excluded.open_code_session_id, published_ports=excluded.published_ports, publish_branch=excluded.publish_branch, pull_request_url=excluded.pull_request_url, last_published_commit=excluded.last_published_commit, created_at=excluded.created_at, ended_at=excluded.ended_at`,
		session.ID, session.OwnerID, session.SleepReason, formatTime(session.KeepAwakeUntil), threadsJSON, labelsJSON, pullRequestsJSON, session.Status, session.Error, session.Mode, session.Agent, session.Title, session.Model, session.Template, debugEnabled, session.IDEAccessUser, isMain, autoStart, session.RepositoryURL, session.WorkspacePath, sandbox.Name, sandbox.SSHHost, sandbox.AttachCommand, sandbox.ShellCommand, sandbox.WebURL, sandbox.OpenCodeSessionID, string(portsJSON), session.PublishBranch, session.PullRequestURL, session.LastPublishedCommit, formatTime(session.CreatedAt), formatTime(session.EndedAt))
	if err != nil {
		return fmt.Errorf("save session %s: %w", session.ID, err)
	}
	return nil
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, value)
}

func loadJSONRows[T any](ctx context.Context, s *SQLite, table string) ([]*T, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT item_json FROM `+table+` ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []*T
	for rows.Next() {
		var encoded string
		if err := rows.Scan(&encoded); err != nil {
			return nil, err
		}
		var item T
		if err := json.Unmarshal([]byte(encoded), &item); err != nil {
			return nil, fmt.Errorf("decode %s: %w", table, err)
		}
		items = append(items, &item)
	}
	return items, rows.Err()
}

func (s *SQLite) saveJSONRow(ctx context.Context, table, id string, createdAt time.Time, item any) error {
	encoded, err := json.Marshal(item)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO `+table+` (id, item_json, created_at) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET item_json=excluded.item_json`, id, string(encoded), formatTime(createdAt))
	if err != nil {
		return fmt.Errorf("save %s %s: %w", table, id, err)
	}
	return nil
}

func (s *SQLite) LoadReviewRepos(ctx context.Context) ([]*server.ReviewRepo, error) {
	return loadJSONRows[server.ReviewRepo](ctx, s, "review_repos")
}

func (s *SQLite) SaveReviewRepo(ctx context.Context, repo *server.ReviewRepo) error {
	return s.saveJSONRow(ctx, "review_repos", repo.ID, repo.CreatedAt, repo)
}

func (s *SQLite) DeleteReviewRepo(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM review_repos WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete review repository %s: %w", id, err)
	}
	return nil
}

func (s *SQLite) LoadBrain2Settings(ctx context.Context) ([]*server.Brain2Settings, error) {
	return loadJSONRows[server.Brain2Settings](ctx, s, "brain2_settings")
}

func (s *SQLite) SaveBrain2Settings(ctx context.Context, settings *server.Brain2Settings) error {
	return s.saveJSONRow(ctx, "brain2_settings", "owner:"+settings.OwnerID, settings.CreatedAt, settings)
}

func (s *SQLite) LoadUserPreferences(ctx context.Context) ([]*server.UserPreferences, error) {
	return loadJSONRows[server.UserPreferences](ctx, s, "user_preferences")
}

func (s *SQLite) SaveUserPreferences(ctx context.Context, preferences *server.UserPreferences) error {
	return s.saveJSONRow(ctx, "user_preferences", "owner:"+preferences.OwnerID, preferences.CreatedAt, preferences)
}

func (s *SQLite) LoadNotes(ctx context.Context) ([]*server.Note, error) {
	return loadJSONRows[server.Note](ctx, s, "notes")
}

func (s *SQLite) SaveNote(ctx context.Context, note *server.Note) error {
	return s.saveJSONRow(ctx, "notes", note.ID, note.CreatedAt, note)
}

func (s *SQLite) DeleteNote(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM notes WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete note %s: %w", id, err)
	}
	return nil
}

func (s *SQLite) LoadReviewLoops(ctx context.Context) ([]*server.ReviewLoop, error) {
	return loadJSONRows[server.ReviewLoop](ctx, s, "review_loops")
}

func (s *SQLite) SaveReviewLoop(ctx context.Context, loop *server.ReviewLoop) error {
	return s.saveJSONRow(ctx, "review_loops", loop.ID, loop.CreatedAt, loop)
}
