package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeliveryWritePreservesRollbackFailure(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	err := s.deliveryWrite(t.Context(), "test", func(tx *sql.Tx) (string, error) {
		// End the transaction behind database/sql so its deferred rollback fails.
		if _, err := tx.ExecContext(t.Context(), "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
		return "", sql.ErrNoRows
	})
	if !errors.Is(err, sql.ErrNoRows) || !strings.Contains(err.Error(), "rollback:") {
		t.Fatalf("expected both the original error and rollback failure, got %v", err)
	}
}

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestOpenCreatesSchemaAndWAL(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	for query, want := range map[string]string{
		"PRAGMA journal_mode": "wal",
		"PRAGMA foreign_keys": "1",
		"PRAGMA busy_timeout": "5000",
		"SELECT name FROM sqlite_master WHERE type='table' AND name='events'": "events",
	} {
		var got string
		if err := s.db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Errorf("%s: got %q, %v, want %q", query, got, err, want)
		}
	}
}

func TestOpenMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	if s, err := Open(t.Context(), filepath.Join(dir, "test.db")); err == nil {
		s.Close()
		t.Fatal("created missing directory")
	} else if !strings.Contains(err.Error(), dir) {
		t.Errorf("missing directory not named: %v", err)
	}
}

func TestOpenTwiceSkipsAppliedMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, path)
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	var count, version int
	if err := s.db.QueryRow("SELECT count(*), min(version) FROM schema_migrations").Scan(&count, &version); err != nil || count != len(files) || version != 1 {
		t.Fatalf("count=%d version=%d err=%v", count, version, err)
	}
}

func TestMigrationsRejectGapsAndDuplicates(t *testing.T) {
	for _, names := range [][]string{{"0001_a.sql", "0003_b.sql"}, {"0001_a.sql", "0001_b.sql"}, {"0002_a.sql"}, {"1_a.sql"}} {
		if err := checkMigrationOrder(names); err == nil {
			t.Errorf("accepted %v", names)
		}
	}
}

func TestAppendEventNotifiesAndOrders(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	ch, cancel := s.Changes()
	defer cancel()
	first, err := s.AppendEvent(ctx, Event{Kind: "first", Summary: "one"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AppendEvent(ctx, Event{Kind: "second", Subject: "item", Summary: "two", Data: json.RawMessage(`{"ok":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("no change notification")
	}
	got, err := s.RecentEvents(ctx, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("events=%v err=%v", got, err)
	}
	if first.ID == 0 || second.ID <= first.ID || got[0].ID != second.ID || got[1].ID != first.ID ||
		got[0].At.IsZero() || got[0].At.Location() != time.UTC || got[0].At != second.At ||
		got[0].Kind != second.Kind || got[0].Subject != second.Subject || got[0].Summary != second.Summary ||
		string(got[0].Data) != string(second.Data) || got[1].Data != nil {
		t.Fatalf("unexpected events: %+v", got)
	}
	if limited, err := s.RecentEvents(ctx, 1); err != nil || len(limited) != 1 || limited[0].ID != second.ID {
		t.Fatalf("limited events=%v err=%v", limited, err)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	ch, cancel := s.Changes()
	defer cancel()
	if _, ok, err := s.Setting(ctx, "key"); err != nil || ok {
		t.Fatalf("missing: ok=%v err=%v", ok, err)
	}
	for _, want := range []string{"one", "two"} {
		if err := s.SetSetting(ctx, "key", want); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ch:
		default:
			t.Error("missing setting notification")
		}
		if got, ok, err := s.Setting(ctx, "key"); err != nil || !ok || got != want {
			t.Fatalf("got=%q ok=%v err=%v", got, ok, err)
		}
	}
}

func TestOpenCreatesOwnerOnlyFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	s := openStore(t, path)
	if _, err := s.AppendEvent(t.Context(), Event{Kind: "test", Summary: "write so WAL files exist"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s has mode %o, want 600", filepath.Base(name), perm)
		}
	}
}
