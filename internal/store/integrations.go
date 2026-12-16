package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"anvil/internal/integrations"
)

// Integrations keep their own data as JSON records, so the store needs no
// changes when a provider adds a kind of record. Secrets inside are sealed by
// the provider before they get here.
func (s *SQLite) migrateIntegrations(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS integration_records (
			provider TEXT NOT NULL,
			kind TEXT NOT NULL,
			key TEXT NOT NULL,
			owner_id TEXT NOT NULL DEFAULT '',
			data TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (provider, kind, key)
		)`,
		`CREATE INDEX IF NOT EXISTS integration_records_owner ON integration_records(provider, owner_id)`,
	}
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("migrate integrations: %w", err)
		}
	}
	return nil
}

func (s *SQLite) GetIntegrationRecord(ctx context.Context, provider, kind, key string) (*integrations.Record, error) {
	record := integrations.Record{Kind: kind, Key: key}
	var data, updated string
	err := s.db.QueryRowContext(ctx, `SELECT owner_id, data, updated_at FROM integration_records WHERE provider = ? AND kind = ? AND key = ?`, provider, kind, key).Scan(&record.OwnerID, &data, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, integrations.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	record.Data = []byte(data)
	record.UpdatedAt, _ = parseTime(updated)
	return &record, nil
}

func (s *SQLite) PutIntegrationRecord(ctx context.Context, provider string, record integrations.Record) error {
	if record.UpdatedAt.IsZero() {
		record.UpdatedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO integration_records (provider, kind, key, owner_id, data, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(provider, kind, key) DO UPDATE SET owner_id = excluded.owner_id, data = excluded.data, updated_at = excluded.updated_at`,
		provider, record.Kind, record.Key, record.OwnerID, string(record.Data), formatTime(record.UpdatedAt))
	return err
}

func (s *SQLite) DeleteIntegrationRecord(ctx context.Context, provider, kind, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM integration_records WHERE provider = ? AND kind = ? AND key = ?`, provider, kind, key)
	return err
}

func (s *SQLite) ListIntegrationRecords(ctx context.Context, provider, kind string) ([]integrations.Record, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, owner_id, data, updated_at FROM integration_records WHERE provider = ? AND kind = ? ORDER BY key`, provider, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []integrations.Record
	for rows.Next() {
		record := integrations.Record{Kind: kind}
		var data, updated string
		if err := rows.Scan(&record.Key, &record.OwnerID, &data, &updated); err != nil {
			return nil, err
		}
		record.Data = []byte(data)
		record.UpdatedAt, _ = parseTime(updated)
		records = append(records, record)
	}
	return records, rows.Err()
}
