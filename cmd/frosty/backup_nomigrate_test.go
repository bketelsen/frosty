package main

import (
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupCommandDoesNotMigrate(t *testing.T) {
	dir := t.TempDir()
	cfg := writeConfig(t, dir)
	dbPath := filepath.Join(dir, "frosty.db")
	script, err := os.ReadFile("../../internal/store/migrations/0001_core.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(script)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL); INSERT INTO schema_migrations VALUES(1,'')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	out := filepath.Join(t.TempDir(), "snap.db")
	if err := runBackup(t.Context(), []string{"-config", cfg, "-out", out}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dbPath, out} {
		d, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatal(err)
		}
		var v int
		if err := d.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&v); err != nil || v != 1 {
			t.Fatal(p, v, err)
		}
		d.Close()
	}
}
