package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"github.com/bketelsen/frosty/internal/events"
	_ "modernc.org/sqlite"
)

type Store struct {
	prDecision sync.Mutex
	db         *sql.DB
	path       string
	changes    *events.Broadcaster
}

func Open(ctx context.Context, path string) (*Store, error) {
	s, err := openWithoutMigrating(path)
	if err != nil {
		return nil, err
	}
	if err := s.migrate(ctx); err != nil {
		s.db.Close()
		return nil, fmt.Errorf("open database %q: %w", path, err)
	}
	return s, nil
}

// OpenWithoutMigrating opens the database like Open but applies no migrations.
func OpenWithoutMigrating(ctx context.Context, path string) (*Store, error) {
	return openWithoutMigrating(path)
}

func openWithoutMigrating(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(abs)
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("database directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("database directory %q is not a directory", dir)
	}

	// The database will hold credentials (GitHub refresh tokens), so create it owner-only.
	// SQLite gives its -wal and -shm files the database file's permissions.
	f, err := os.OpenFile(abs, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("database file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	// Every transaction here writes, so each one begins IMMEDIATE and takes the
	// write lock at BEGIN, waiting up to the busy timeout. A deferred
	// transaction that reads first and then writes fails at once with
	// SQLITE_BUSY when another connection commits in between.
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_txlock=immediate"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	return &Store{db: db, path: abs, changes: events.NewBroadcaster()}, nil
}

// Defer rollback after BeginTx. A commit or automatic rollback on context
// cancellation leaves the transaction done. Preserve any other failure.
func rollback(tx *sql.Tx, result *error) {
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		*result = errors.Join(*result, fmt.Errorf("rollback: %w", err))
	}
}

func (s *Store) Close() error                       { return s.db.Close() }
func (s *Store) Changes() (<-chan struct{}, func()) { return s.changes.Subscribe() }
func (s *Store) ChangeSubscribers() int             { return s.changes.Len() }
func (s *Store) notify()                            { s.changes.Notify() }
