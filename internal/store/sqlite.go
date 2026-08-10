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
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	s := &SQLite{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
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
	return nil
}

func (s *SQLite) LoadSessions(ctx context.Context) ([]*server.Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, status, error, mode, repo, workspace_path, sandbox_name, ssh_host, attach_command, shell_command, web_url, open_code_session_id, published_ports, created_at, ended_at FROM sessions WHERE status != 'deleted' ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []*server.Session
	for rows.Next() {
		var session server.Session
		var sandbox server.Sandbox
		var portsJSON string
		var createdAt string
		var endedAt string
		if err := rows.Scan(&session.ID, &session.Status, &session.Error, &session.Mode, &session.RepositoryURL, &session.WorkspacePath, &sandbox.Name, &sandbox.SSHHost, &sandbox.AttachCommand, &sandbox.ShellCommand, &sandbox.WebURL, &sandbox.OpenCodeSessionID, &portsJSON, &createdAt, &endedAt); err != nil {
			return nil, err
		}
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
	_, err = s.db.ExecContext(ctx, `INSERT INTO sessions (id, status, error, mode, repo, workspace_path, sandbox_name, ssh_host, attach_command, shell_command, web_url, open_code_session_id, published_ports, created_at, ended_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status, error=excluded.error, mode=excluded.mode, repo=excluded.repo, workspace_path=excluded.workspace_path, sandbox_name=excluded.sandbox_name, ssh_host=excluded.ssh_host, attach_command=excluded.attach_command, shell_command=excluded.shell_command, web_url=excluded.web_url, open_code_session_id=excluded.open_code_session_id, published_ports=excluded.published_ports, created_at=excluded.created_at, ended_at=excluded.ended_at`,
		session.ID, session.Status, session.Error, session.Mode, session.RepositoryURL, session.WorkspacePath, sandbox.Name, sandbox.SSHHost, sandbox.AttachCommand, sandbox.ShellCommand, sandbox.WebURL, sandbox.OpenCodeSessionID, string(portsJSON), formatTime(session.CreatedAt), formatTime(session.EndedAt))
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
