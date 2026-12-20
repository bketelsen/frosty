package store

import (
	"context"
	"embed"
	"fmt"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Versions start at 0001 and must match the sorted file positions.
func checkMigrationOrder(names []string) error {
	for i, name := range names {
		if !strings.HasPrefix(name, fmt.Sprintf("%04d_", i+1)) {
			return fmt.Errorf("migration %q: expected version %04d", name, i+1)
		}
	}
	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	entries, err := migrations.ReadDir("migrations") // sorted by filename
	if err != nil {
		return err
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	if err := checkMigrationOrder(names); err != nil {
		return err
	}

	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
 version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL
 )`); err != nil {
		return err
	}
	var count, first, last int
	err = s.db.QueryRowContext(ctx, `SELECT count(*), coalesce(min(version),1), coalesce(max(version),0)
 FROM schema_migrations`).Scan(&count, &first, &last)
	if err != nil {
		return err
	}
	// The primary key guarantees distinct versions, so count detects any holes.
	if first != 1 || count != last || last > len(names) {
		return fmt.Errorf("inconsistent migration history: %d applied, versions %d through %d, %d available", count, first, last, len(names))
	}
	for i := last; i < len(names); i++ {
		if err := s.applyMigration(ctx, i+1, names[i]); err != nil {
			return fmt.Errorf("migration %s: %w", names[i], err)
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, version int, name string) (err error) {
	script, err := migrations.ReadFile("migrations/" + name)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	if _, err := tx.ExecContext(ctx, string(script)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)", version, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}
