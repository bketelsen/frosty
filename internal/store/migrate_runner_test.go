package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

const runner0001 = `CREATE TABLE p(id INTEGER PRIMARY KEY);
CREATE TABLE c(id INTEGER PRIMARY KEY, p_id INTEGER NOT NULL REFERENCES p(id));
INSERT INTO p VALUES(1);
INSERT INTO c VALUES(1,1);
`

func runnerStore(t *testing.T, dir string, files map[string]string) (*Store, string) {
	t.Helper()
	s, err := OpenWithoutMigrating(t.Context(), filepath.Join(dir, "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, filepath.Join(dir, "bk")
}

func mapFS(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for k, v := range files {
		m[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return m
}

func atV1(t *testing.T) (*Store, string, string) {
	dir := t.TempDir()
	s, bk := runnerStore(t, dir, nil)
	if err := s.migrateFrom(t.Context(), mapFS(map[string]string{"0001_a.sql": runner0001}), bk); err != nil {
		t.Fatal(err)
	}
	return s, bk, dir
}

func maxVersion(t *testing.T, s *Store) int {
	var v int
	if err := s.db.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMarkedMigrationRebuildsReferencedTable(t *testing.T) {
	s, bk, _ := atV1(t)
	m := foreignKeysOffMarker + "\nCREATE TABLE p_new(id INTEGER PRIMARY KEY);\nINSERT INTO p_new SELECT id FROM p;\nDROP TABLE p;\nALTER TABLE p_new RENAME TO p;\n"
	err := s.migrateFrom(t.Context(), mapFS(map[string]string{"0001_a.sql": runner0001, "0002_b.sql": m}), bk)
	if err != nil {
		t.Fatal(err)
	}
	if v := maxVersion(t, s); v != 2 {
		t.Fatal(v)
	}
	var n int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM p)+(SELECT count(*) FROM c)").Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if err := s.db.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestMarkedMigrationRollsBackOnDanglingReference(t *testing.T) {
	s, bk, _ := atV1(t)
	m := foreignKeysOffMarker + "\nINSERT INTO c VALUES(99,12345);\n"
	err := s.migrateFrom(t.Context(), mapFS(map[string]string{"0001_a.sql": runner0001, "0002_b.sql": m}), bk)
	if err == nil || !strings.Contains(err.Error(), "c") {
		t.Fatal(err)
	}
	if v := maxVersion(t, s); v != 1 {
		t.Fatal(v)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM c WHERE id=99").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestUnmarkedMigrationStillEnforcesForeignKeys(t *testing.T) {
	s, bk, _ := atV1(t)
	err := s.migrateFrom(t.Context(), mapFS(map[string]string{"0001_a.sql": runner0001, "0002_b.sql": "INSERT INTO c VALUES(99,12345);\n"}), bk)
	if err == nil {
		t.Fatal("want error")
	}
	if v := maxVersion(t, s); v != 1 {
		t.Fatal(v)
	}
}

func TestForeignKeysOnAfterMarkedMigration(t *testing.T) {
	for i, body := range []string{"CREATE TABLE z(id INTEGER);\n", "INSERT INTO c VALUES(99,12345);\n"} {
		s, bk, _ := atV1(t)
		s.db.SetMaxOpenConns(1)
		err := s.migrateFrom(t.Context(), mapFS(map[string]string{"0001_a.sql": runner0001, "0002_b.sql": foreignKeysOffMarker + "\n" + body}), bk)
		if (i == 0) != (err == nil) {
			t.Fatalf("case %d: unexpected migration result: %v", i, err)
		}
		var fk int
		if err := s.db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
			t.Fatal(fk, err)
		}
	}
}

func TestPreMigrationBackupBeforePendingMigrations(t *testing.T) {
	s, bk, _ := atV1(t)
	err := s.migrateFrom(t.Context(), mapFS(map[string]string{"0001_a.sql": runner0001, "0002_b.sql": "CREATE TABLE later(id INTEGER);\n"}), bk)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(bk)
	if err != nil || len(entries) != 1 {
		t.Fatal(entries, err)
	}
	if !regexp.MustCompile(`^premigrate-0001-to-0002-\d{8}T\d{6}Z\.db$`).MatchString(entries[0].Name()) {
		t.Fatal(entries[0].Name())
	}
	file := filepath.Join(bk, entries[0].Name())
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v, n int
	if err := db.QueryRow("SELECT max(version) FROM schema_migrations").Scan(&v); err != nil || v != 1 {
		t.Fatal(v, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='later'").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestNoPreMigrationBackupForNewOrCurrentDatabase(t *testing.T) {
	dir := t.TempDir()
	s, bk := runnerStore(t, dir, nil)
	fsys := mapFS(map[string]string{"0001_a.sql": runner0001})
	for range 2 {
		if err := s.migrateFrom(t.Context(), fsys, bk); err != nil {
			t.Fatal(err)
		}
	}
	if entries, err := os.ReadDir(bk); err == nil && len(entries) != 0 {
		t.Fatal(entries)
	}
}

func TestPreMigrationBackupFailureStopsMigrations(t *testing.T) {
	s, _, dir := atV1(t)
	bad := filepath.Join(dir, "file")
	if err := os.WriteFile(bad, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := s.migrateFrom(t.Context(), mapFS(map[string]string{"0001_a.sql": runner0001, "0002_b.sql": "CREATE TABLE later(id INTEGER);\n"}), bad)
	if err == nil || !strings.Contains(err.Error(), "pre-migration backup") {
		t.Fatal(err)
	}
	if v := maxVersion(t, s); v != 1 {
		t.Fatal(v)
	}
}

func TestOpenWithoutMigratingAppliesNothing(t *testing.T) {
	s, _ := runnerStore(t, t.TempDir(), nil)
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='schema_migrations'").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
