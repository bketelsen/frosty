package store

import (
	"context"
	"database/sql"
	"time"
)

func (s *Store) Setting(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return value, err == nil, err
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key, value, updated_at) VALUES (?, ?, ?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, key, value, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	s.notify()
	return nil
}

// ClearSetting removes an override so the config default applies again.
func (s *Store) ClearSetting(ctx context.Context, key string) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", key); err != nil {
		return err
	}
	s.notify()
	return nil
}

// ApplySettings sets and clears settings in one transaction, so a reader sees
// either none or all of the change. It notifies once.
func (s *Store) ApplySettings(ctx context.Context, set map[string]string, clear []string) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, k := range clear {
		if _, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", k); err != nil {
			return err
		}
	}
	for k, v := range set {
		if _, err = tx.ExecContext(ctx, `INSERT INTO settings(key, value, updated_at) VALUES (?, ?, ?)
 ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, k, v, now); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err == nil {
		s.notify()
	}
	return err
}
