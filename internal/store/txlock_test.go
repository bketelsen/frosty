package store

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// A write transaction holds SQLite's write lock from BEGIN. A transaction that
// reads before it writes (BeginUpdate does) would otherwise start as a reader,
// and a commit from another connection in between makes its first write fail
// at once with SQLITE_BUSY: the busy timeout can't help a stale snapshot.
func TestWriteTransactionsHoldTheWriteLockFromBegin(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	// A second handle that never waits, so a held lock shows up as an error.
	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(s.path), RawQuery: "_pragma=busy_timeout(0)"}
	other, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })

	ctx := t.Context()
	err = s.deliveryWrite(ctx, "checked lock", func(tx *sql.Tx) (string, error) {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM tasks").Scan(&n); err != nil {
			return "", err
		}
		// Only a read so far, yet no other connection may start writing.
		_, err := other.ExecContext(ctx, "INSERT INTO settings(key,value,updated_at) VALUES('txlock','other','now')")
		if err == nil || !strings.Contains(err.Error(), "SQLITE_BUSY") {
			t.Errorf("another connection wrote during an open write transaction: %v", err)
		}
		return "lock", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Once the transaction commits, the other connection can write.
	if _, err := other.ExecContext(ctx, "INSERT INTO settings(key,value,updated_at) VALUES('txlock','other','now')"); err != nil {
		t.Fatal(err)
	}
}
