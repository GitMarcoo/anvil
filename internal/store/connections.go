package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"anvil/internal/server"
)

// Connections keep their sealed secrets in separate columns; everything else
// is JSON, so new fields don't need migrations.
func (s *SQLite) migrateConnections(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS connections (
			id TEXT PRIMARY KEY,
			owner_id TEXT NOT NULL,
			connection_json TEXT NOT NULL,
			secret_sealed TEXT NOT NULL DEFAULT '',
			refresh_sealed TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS connections_owner ON connections(owner_id)`,
		`CREATE TABLE IF NOT EXISTS audit_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			session_id TEXT NOT NULL DEFAULT '',
			connection_id TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS audit_events_user ON audit_events(user_id, id)`,
		`CREATE TABLE IF NOT EXISTS session_tokens (
			token_hash TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			user_id TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS session_tokens_session ON session_tokens(session_id)`,
		`CREATE TABLE IF NOT EXISTS sign_in_providers (
			id TEXT PRIMARY KEY,
			provider_json TEXT NOT NULL,
			client_secret_sealed TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS user_identities (
			provider_id TEXT NOT NULL,
			subject TEXT NOT NULL,
			user_id TEXT NOT NULL,
			email TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			PRIMARY KEY (provider_id, subject)
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS user_identities_user ON user_identities(user_id, provider_id)`,
	}
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("migrate connections: %w", err)
		}
	}
	return nil
}

func scanConnection(row rowScanner) (*server.Connection, error) {
	var encoded, secret, refresh, owner string
	if err := row.Scan(&owner, &encoded, &secret, &refresh); err != nil {
		return nil, notFound(err)
	}
	var connection server.Connection
	if err := json.Unmarshal([]byte(encoded), &connection); err != nil {
		return nil, fmt.Errorf("decode connection: %w", err)
	}
	connection.OwnerID, connection.SecretSealed, connection.RefreshSealed = owner, secret, refresh
	return &connection, nil
}

func (s *SQLite) ListConnections(ctx context.Context, ownerID string) ([]*server.Connection, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT owner_id, connection_json, secret_sealed, refresh_sealed FROM connections WHERE owner_id = ? ORDER BY created_at`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var connections []*server.Connection
	for rows.Next() {
		connection, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		connections = append(connections, connection)
	}
	return connections, rows.Err()
}

func (s *SQLite) GetConnection(ctx context.Context, ownerID string, id string) (*server.Connection, error) {
	return scanConnection(s.db.QueryRowContext(ctx, `SELECT owner_id, connection_json, secret_sealed, refresh_sealed FROM connections WHERE id = ? AND owner_id = ?`, id, ownerID))
}

func (s *SQLite) SaveConnection(ctx context.Context, connection *server.Connection) error {
	encoded, err := json.Marshal(connection)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO connections (id, owner_id, connection_json, secret_sealed, refresh_sealed, created_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET connection_json=excluded.connection_json, secret_sealed=excluded.secret_sealed, refresh_sealed=excluded.refresh_sealed
		WHERE connections.owner_id = excluded.owner_id`,
		connection.ID, connection.OwnerID, string(encoded), connection.SecretSealed, connection.RefreshSealed, formatTime(connection.CreatedAt))
	if err != nil {
		return fmt.Errorf("save connection: %w", err)
	}
	return nil
}

func (s *SQLite) DeleteConnection(ctx context.Context, ownerID string, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM connections WHERE id = ? AND owner_id = ?`, id, ownerID)
	if err != nil {
		return err
	}
	return requireRow(result)
}

func (s *SQLite) TouchConnection(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE connections SET connection_json = json_set(connection_json, '$.lastUsedAt', ?) WHERE id = ?`, formatTime(at), id)
	return err
}

func (s *SQLite) AddAuditEvent(ctx context.Context, event server.AuditEvent) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit_events (user_id, session_id, connection_id, action, detail, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		event.UserID, event.SessionID, event.ConnectionID, event.Action, event.Detail, formatTime(event.CreatedAt))
	if err != nil {
		return err
	}
	// Keep the log bounded: the newest 5000 events per user.
	_, err = s.db.ExecContext(ctx, `DELETE FROM audit_events WHERE user_id = ? AND id <= (SELECT id FROM audit_events WHERE user_id = ? ORDER BY id DESC LIMIT 1 OFFSET 5000)`, event.UserID, event.UserID)
	return err
}

func (s *SQLite) ListAuditEvents(ctx context.Context, ownerID string, connectionID string, limit int) ([]server.AuditEvent, error) {
	query := `SELECT id, session_id, connection_id, action, detail, created_at FROM audit_events WHERE user_id = ?`
	args := []any{ownerID}
	if connectionID != "" {
		query += ` AND connection_id = ?`
		args = append(args, connectionID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []server.AuditEvent
	for rows.Next() {
		var event server.AuditEvent
		var createdAt string
		if err := rows.Scan(&event.ID, &event.SessionID, &event.ConnectionID, &event.Action, &event.Detail, &createdAt); err != nil {
			return nil, err
		}
		if event.CreatedAt, err = parseTime(createdAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *SQLite) SaveSessionToken(ctx context.Context, tokenHash string, sessionID string, userID string, createdAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO session_tokens (token_hash, session_id, user_id, created_at) VALUES (?, ?, ?, ?)`, tokenHash, sessionID, userID, formatTime(createdAt))
	return err
}

func (s *SQLite) SessionTokenByHash(ctx context.Context, tokenHash string) (string, string, error) {
	var sessionID, userID string
	err := s.db.QueryRowContext(ctx, `SELECT session_id, user_id FROM session_tokens WHERE token_hash = ?`, tokenHash).Scan(&sessionID, &userID)
	if err != nil {
		return "", "", notFound(err)
	}
	return sessionID, userID, nil
}

func (s *SQLite) DeleteSessionTokens(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM session_tokens WHERE session_id = ?`, sessionID)
	return err
}

func (s *SQLite) ListSignInProviders(ctx context.Context) ([]*server.SignInProvider, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT provider_json, client_secret_sealed FROM sign_in_providers ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var providers []*server.SignInProvider
	for rows.Next() {
		var encoded, secret string
		if err := rows.Scan(&encoded, &secret); err != nil {
			return nil, err
		}
		var provider server.SignInProvider
		if err := json.Unmarshal([]byte(encoded), &provider); err != nil {
			return nil, fmt.Errorf("decode sign-in provider: %w", err)
		}
		provider.ClientSecretSealed = secret
		providers = append(providers, &provider)
	}
	return providers, rows.Err()
}

func (s *SQLite) SaveSignInProvider(ctx context.Context, provider *server.SignInProvider) error {
	encoded, err := json.Marshal(provider)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO sign_in_providers (id, provider_json, client_secret_sealed, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET provider_json=excluded.provider_json, client_secret_sealed=excluded.client_secret_sealed`,
		provider.ID, string(encoded), provider.ClientSecretSealed, formatTime(provider.CreatedAt))
	return err
}

func (s *SQLite) DeleteSignInProvider(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM sign_in_providers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if err := requireRow(result); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM user_identities WHERE provider_id = ?`, id)
	return err
}

func (s *SQLite) IdentityUser(ctx context.Context, providerID string, subject string) (string, error) {
	var userID string
	if err := s.db.QueryRowContext(ctx, `SELECT user_id FROM user_identities WHERE provider_id = ? AND subject = ?`, providerID, subject).Scan(&userID); err != nil {
		return "", notFound(err)
	}
	return userID, nil
}

func (s *SQLite) SaveIdentity(ctx context.Context, identity server.Identity) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_identities (provider_id, subject, user_id, email, username, created_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider_id, subject) DO UPDATE SET email=excluded.email, username=excluded.username WHERE user_identities.user_id = excluded.user_id`,
		identity.ProviderID, identity.Subject, identity.UserID, identity.Email, identity.Username, formatTime(identity.CreatedAt))
	if err != nil {
		return fmt.Errorf("save linked account: %w", err)
	}
	return nil
}

func (s *SQLite) ListIdentities(ctx context.Context, userID string) ([]server.Identity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT provider_id, email, username, created_at FROM user_identities WHERE user_id = ? ORDER BY created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var identities []server.Identity
	for rows.Next() {
		var identity server.Identity
		var createdAt string
		if err := rows.Scan(&identity.ProviderID, &identity.Email, &identity.Username, &createdAt); err != nil {
			return nil, err
		}
		if identity.CreatedAt, err = parseTime(createdAt); err != nil {
			return nil, err
		}
		identities = append(identities, identity)
	}
	return identities, rows.Err()
}

func (s *SQLite) DeleteIdentity(ctx context.Context, userID string, providerID string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM user_identities WHERE user_id = ? AND provider_id = ?`, userID, providerID)
	if err != nil {
		return err
	}
	return requireRow(result)
}

var (
	_ server.ConnectionStore = (*SQLite)(nil)
	_ server.OAuthStore      = (*SQLite)(nil)
)
