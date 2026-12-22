package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"anvil/internal/server"
)

// Account tables. Sign-in sessions, access tokens and invites are stored as
// SHA-256 hashes of the secret; passwords as Argon2id hashes.
func (s *SQLite) migrateAuth(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			email TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL,
			role TEXT NOT NULL,
			password_hash TEXT NOT NULL,
			disabled INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS auth_sessions (
			token_hash TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS auth_sessions_user ON auth_sessions(user_id)`,
		`CREATE TABLE IF NOT EXISTS access_tokens (
			id TEXT PRIMARY KEY,
			token_hash TEXT NOT NULL UNIQUE,
			user_id TEXT NOT NULL,
			name TEXT NOT NULL,
			last4 TEXT NOT NULL,
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL DEFAULT '',
			last_used_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS invites (
			id TEXT PRIMARY KEY,
			token_hash TEXT NOT NULL UNIQUE,
			email TEXT NOT NULL DEFAULT '',
			role TEXT NOT NULL,
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			used_at TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("migrate accounts: %w", err)
		}
	}
	// Tokens from before scopes keep full access, which is what none means.
	_, err := s.addColumnIfMissing(ctx, "access_tokens", "scopes", "TEXT NOT NULL DEFAULT ''")
	return err
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return server.ErrNotFound
	}
	return err
}

func optionalTime(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	return parseTime(value)
}

const userColumns = `id, email, name, role, disabled, created_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanUser(row rowScanner, extra ...any) (*server.User, error) {
	var user server.User
	var disabled int
	var createdAt string
	dest := append([]any{&user.ID, &user.Email, &user.Name, &user.Role, &disabled, &createdAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, notFound(err)
	}
	user.Disabled = disabled != 0
	parsed, err := parseTime(createdAt)
	if err != nil {
		return nil, fmt.Errorf("parse created_at for user %s: %w", user.ID, err)
	}
	user.CreatedAt = parsed
	return &user, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (s *SQLite) CountUsers(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count)
	return count, err
}

func (s *SQLite) CreateUser(ctx context.Context, user *server.User, passwordHash string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO users (id, email, name, role, password_hash, disabled, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		user.ID, user.Email, user.Name, user.Role, passwordHash, boolInt(user.Disabled), formatTime(user.CreatedAt))
	if err != nil {
		return fmt.Errorf("create user: %w", err)
	}
	return nil
}

func (s *SQLite) UserByID(ctx context.Context, id string) (*server.User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id))
}

func (s *SQLite) UserByEmail(ctx context.Context, email string) (*server.User, string, error) {
	var hash string
	user, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+`, password_hash FROM users WHERE email = ?`, email), &hash)
	if err != nil {
		return nil, "", err
	}
	return user, hash, nil
}

func (s *SQLite) ListUsers(ctx context.Context) ([]*server.User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+` FROM users ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []*server.User
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

func (s *SQLite) UpdateUser(ctx context.Context, user *server.User) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET name = ?, role = ?, disabled = ? WHERE id = ?`, user.Name, user.Role, boolInt(user.Disabled), user.ID)
	if err != nil {
		return fmt.Errorf("update user: %w", err)
	}
	return requireRow(result)
}

func (s *SQLite) SetPasswordHash(ctx context.Context, userID string, hash string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, userID)
	if err != nil {
		return fmt.Errorf("set password: %w", err)
	}
	return requireRow(result)
}

func requireRow(result sql.Result) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return server.ErrNotFound
	}
	return nil
}

func (s *SQLite) CreateAuthSession(ctx context.Context, tokenHash string, userID string, expiresAt time.Time) error {
	// Expired sign-ins are cleaned up whenever someone signs in.
	if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE expires_at < ?`, formatTime(time.Now())); err != nil {
		return fmt.Errorf("clean sign-ins: %w", err)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO auth_sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		tokenHash, userID, formatTime(expiresAt), formatTime(time.Now()))
	if err != nil {
		return fmt.Errorf("create sign-in: %w", err)
	}
	return nil
}

func (s *SQLite) AuthSessionUser(ctx context.Context, tokenHash string) (*server.User, time.Time, error) {
	var expiresAt string
	user, err := scanUser(s.db.QueryRowContext(ctx, `SELECT u.id, u.email, u.name, u.role, u.disabled, u.created_at, a.expires_at
		FROM auth_sessions a JOIN users u ON u.id = a.user_id WHERE a.token_hash = ?`, tokenHash), &expiresAt)
	if err != nil {
		return nil, time.Time{}, err
	}
	expires, err := parseTime(expiresAt)
	if err != nil {
		return nil, time.Time{}, err
	}
	return user, expires, nil
}

func (s *SQLite) DeleteAuthSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func (s *SQLite) DeleteUserAuthSessions(ctx context.Context, userID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE user_id = ?`, userID)
	return err
}

func (s *SQLite) CreateAccessToken(ctx context.Context, token *server.AccessToken, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO access_tokens (id, token_hash, user_id, name, last4, created_at, expires_at, scopes) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		token.ID, tokenHash, token.UserID, token.Name, token.Last4, formatTime(token.CreatedAt), formatTime(token.ExpiresAt), strings.Join(token.Scopes, " "))
	if err != nil {
		return fmt.Errorf("create access token: %w", err)
	}
	return nil
}

func scanToken(row rowScanner, extra ...any) (*server.AccessToken, error) {
	var token server.AccessToken
	var createdAt, expiresAt, lastUsedAt, scopes string
	dest := append([]any{&token.ID, &token.UserID, &token.Name, &token.Last4, &createdAt, &expiresAt, &lastUsedAt, &scopes}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, notFound(err)
	}
	var err error
	if token.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	if token.ExpiresAt, err = optionalTime(expiresAt); err != nil {
		return nil, err
	}
	if token.LastUsedAt, err = optionalTime(lastUsedAt); err != nil {
		return nil, err
	}
	token.Scopes = strings.Fields(scopes)
	return &token, nil
}

const tokenColumns = `id, user_id, name, last4, created_at, expires_at, last_used_at, scopes`

func (s *SQLite) AccessTokenUser(ctx context.Context, tokenHash string) (*server.User, *server.AccessToken, error) {
	token, err := scanToken(s.db.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM access_tokens WHERE token_hash = ?`, tokenHash))
	if err != nil {
		return nil, nil, err
	}
	user, err := s.UserByID(ctx, token.UserID)
	if err != nil {
		return nil, nil, err
	}
	return user, token, nil
}

func (s *SQLite) ListAccessTokens(ctx context.Context, userID string) ([]*server.AccessToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenColumns+` FROM access_tokens WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []*server.AccessToken
	for rows.Next() {
		token, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

func (s *SQLite) DeleteAccessToken(ctx context.Context, userID string, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM access_tokens WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	return requireRow(result)
}

func (s *SQLite) TouchAccessToken(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE access_tokens SET last_used_at = ? WHERE id = ?`, formatTime(at), id)
	return err
}

const inviteColumns = `id, email, role, created_by, created_at, expires_at, used_at`

func scanInvite(row rowScanner) (*server.Invite, error) {
	var invite server.Invite
	var createdAt, expiresAt, usedAt string
	if err := row.Scan(&invite.ID, &invite.Email, &invite.Role, &invite.CreatedBy, &createdAt, &expiresAt, &usedAt); err != nil {
		return nil, notFound(err)
	}
	var err error
	if invite.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	if invite.ExpiresAt, err = parseTime(expiresAt); err != nil {
		return nil, err
	}
	if invite.UsedAt, err = optionalTime(usedAt); err != nil {
		return nil, err
	}
	return &invite, nil
}

func (s *SQLite) CreateInvite(ctx context.Context, invite *server.Invite, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO invites (id, token_hash, email, role, created_by, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		invite.ID, tokenHash, invite.Email, invite.Role, invite.CreatedBy, formatTime(invite.CreatedAt), formatTime(invite.ExpiresAt))
	if err != nil {
		return fmt.Errorf("create invite: %w", err)
	}
	return nil
}

func (s *SQLite) InviteByHash(ctx context.Context, tokenHash string) (*server.Invite, error) {
	return scanInvite(s.db.QueryRowContext(ctx, `SELECT `+inviteColumns+` FROM invites WHERE token_hash = ?`, tokenHash))
}

func (s *SQLite) MarkInviteUsed(ctx context.Context, id string, at time.Time) error {
	result, err := s.db.ExecContext(ctx, `UPDATE invites SET used_at = ? WHERE id = ? AND used_at = ''`, formatTime(at), id)
	if err != nil {
		return err
	}
	return requireRow(result)
}

func (s *SQLite) ListInvites(ctx context.Context) ([]*server.Invite, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+inviteColumns+` FROM invites ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var invites []*server.Invite
	for rows.Next() {
		invite, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		invites = append(invites, invite)
	}
	return invites, rows.Err()
}

func (s *SQLite) DeleteInvite(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM invites WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return requireRow(result)
}

var _ server.AuthStore = (*SQLite)(nil)
