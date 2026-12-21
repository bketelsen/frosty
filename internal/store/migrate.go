package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// foreignKeysOffMarker, as the first line of a migration, makes the runner
// apply it with foreign keys off (SQLite's procedure for rebuilding a table
// that other tables reference).
const foreignKeysOffMarker = "-- frosty:foreign-keys-off"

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
	if s.path == "" {
		return errors.New("migrate: store has no database path")
	}
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	return s.migrateFrom(ctx, sub, filepath.Join(filepath.Dir(s.path), "backups"))
}

func (s *Store) migrateFrom(ctx context.Context, fsys fs.FS, backupDir string) error {
	entries, err := fs.ReadDir(fsys, ".") // sorted by filename
	if err != nil {
		return err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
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
	if last > 0 && last < len(names) {
		err := os.MkdirAll(backupDir, 0o700)
		if err == nil {
			err = s.Backup(ctx, filepath.Join(backupDir, fmt.Sprintf("premigrate-%04d-to-%04d-%s.db", last, len(names), time.Now().UTC().Format("20060102T150405Z"))))
		}
		if err != nil {
			return fmt.Errorf("pre-migration backup: %w", err)
		}
	}
	for i := last; i < len(names); i++ {
		script, err := fs.ReadFile(fsys, names[i])
		if err != nil {
			return err
		}
		if err := s.applyScript(ctx, i+1, names[i], script); err != nil {
			return fmt.Errorf("migration %s: %w", names[i], err)
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, version int, name string) error {
	script, err := migrations.ReadFile("migrations/" + name)
	if err != nil {
		return err
	}
	return s.applyScript(ctx, version, name, script)
}

func (s *Store) applyScript(ctx context.Context, version int, name string, script []byte) (err error) {
	if !bytes.HasPrefix(script, []byte(foreignKeysOffMarker+"\n")) {
		var tx *sql.Tx
		tx, err = s.db.BeginTx(ctx, nil)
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

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	// Never return this connection to the pool: it ran with foreign keys off.
	defer func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }) }()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	if _, err := tx.ExecContext(ctx, string(script)); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	if rows.Next() {
		var table string
		scanErr := rows.Scan(&table, new(any), new(any), new(any))
		rows.Close()
		if scanErr != nil {
			return scanErr
		}
		return fmt.Errorf("foreign key check failed: dangling reference in table %q", table)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)", version, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}
