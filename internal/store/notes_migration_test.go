package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// migratedThrough opens a database with every migration up to and including
// last applied; the rest are applied when the test opens the store.
func migratedThrough(t *testing.T, path, last string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mustExec(t, db, "CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)")
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	old := Store{db: db}
	for i, e := range entries {
		if err := old.applyMigration(t.Context(), i+1, e.Name()); err != nil {
			t.Fatal(err)
		}
		if e.Name() == last {
			return db
		}
	}
	t.Fatalf("migration %s not found", last)
	return nil
}

func TestNotesBecomeMemories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db := migratedThrough(t, path, "0020_memories.sql")
	const at = "2026-12-20T10:00:00.000000000Z"
	mustExec(t, db, "INSERT INTO repositories(full_name,created_at,updated_at) VALUES('o/app',?,?)", at, at)
	// A memory that exists before the migration: notes must not take its id.
	mustExec(t, db, "INSERT INTO memories(id,type,title,body,source,created_at,updated_at) VALUES(1,'fact','existing','b','s',?,?)", at, at)
	mustExec(t, db, "INSERT INTO memory_scopes(memory_id,kind) VALUES(1,'org')")
	for _, n := range []struct {
		id                         int
		title, source, scope, when string
	}{
		{1, "o/app onboarding", "gh api", "O/App", "2026-12-20T11:00:00.000000000Z"},
		{2, "Decision: no workflow edits", "Brian", "frosty", "2026-12-20T12:00:00.000000000Z"},
		{3, "Unregistered repository", "gh api", "o/unregistered", "2026-12-20T13:00:00.000000000Z"},
		{4, "A list of DECISIONS", "  ", "", "2026-12-20T14:00:00.000000000Z"},
		{5, "Tab-padded scope", "gh api", "\to/app\n", "2026-12-20T15:00:00.000000000Z"},
		{6, "No decision yet", "Brian, in chat", "frosty", "2026-12-20T16:00:00.000000000Z"},
		{7, "\t\n", "\x00", "frosty", "2026-12-20T17:00:00.000000000Z"},
		{8, "Dashboard: Brian's decisions", "Brian's answers", "o/app", "2026-12-20T18:00:00.000000000Z"},
		{9, "Decision: from an agent", "agent summary of Brian", "o/app", "2026-12-20T19:00:00.000000000Z"},
		{11, "Waiting for Brian's decision", "Brian, in chat", "o/app", "2026-12-20T20:00:00.000000000Z"},
		{12, "Decision: someone else's", "Brianna, in chat", "o/app", "2026-12-20T21:00:00.000000000Z"},
	} {
		mustExec(t, db, "INSERT INTO notes(id,title,body,source,scope,created_at,updated_at) VALUES(?,?,?,?,?,?,?)",
			n.id, n.title, "body "+n.title, n.source, n.scope, n.when, n.when)
	}
	// SaveNote stored agent text as given.
	mustExec(t, db, "INSERT INTO notes(id,title,body,source,scope,created_at,updated_at) VALUES(10,'Login password=example','log in with password=example','gh api password=example','o/app',?,?)", at, at)
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('note:2','finding:x','about','',?)", at)
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('finding:x','note:1','about','',?)", at)
	// Early builds stored refs as given: note:01 is note 1, and this one
	// duplicates the link above once canonical.
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('finding:x','note:01','about','',?)", at)
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('note:004','finding:y','about','',?)", at)
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('finding:x','note:99','about','',?)", at)
	// Spellings the old lookup (id = text) also resolved.
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('note: 2','finding:z','about','',?)", at)
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('finding:z','note:3 ','about','',?)", at)
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('note:+4','finding:w','about','',?)", at)
	mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES('note:abc','finding:w','about','',?)", at)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s := openStore(t, path)
	ctx := t.Context()
	want := map[int64]struct {
		typ, title, source string
		scopes             []MemoryScope
		when, body         string
	}{
		2: {"fact", "o/app onboarding", "gh api", []MemoryScope{repoScope("o/app")}, "2026-12-20T11:00:00Z", ""},
		3: {"decision", "Decision: no workflow edits", "Brian (note scope: frosty)", []MemoryScope{orgScope}, "2026-12-20T12:00:00Z", ""},
		4: {"fact", "Unregistered repository", "gh api (note scope: o/unregistered)", []MemoryScope{orgScope}, "2026-12-20T13:00:00Z", ""},
		// "decision" in the title, but the source doesn't name Brian.
		5: {"fact", "A list of DECISIONS", "note 4", []MemoryScope{orgScope}, "2026-12-20T14:00:00Z", ""},
		6: {"fact", "Tab-padded scope", "gh api", []MemoryScope{repoScope("o/app")}, "2026-12-20T15:00:00Z", ""},
		// Brian is the source, but the title isn't marked as a decision.
		7: {"fact", "No decision yet", "Brian, in chat (note scope: frosty)", []MemoryScope{orgScope}, "2026-12-20T16:00:00Z", ""},
		8: {"fact", "note 7", "note 7 (note scope: frosty)", []MemoryScope{orgScope}, "2026-12-20T17:00:00Z", "body \t\n"},
		9: {"decision", "Dashboard: Brian's decisions", "Brian's answers", []MemoryScope{repoScope("o/app")}, "2026-12-20T18:00:00Z", ""},
		// Marked as a decision, but the source doesn't start with Brian.
		10: {"fact", "Decision: from an agent", "agent summary of Brian", []MemoryScope{repoScope("o/app")}, "2026-12-20T19:00:00Z", ""},
		// Mentions Brian's decision without being one, and a source that only
		// starts with the letters of his name.
		12: {"fact", "Waiting for Brian's decision", "Brian, in chat", []MemoryScope{repoScope("o/app")}, "2026-12-20T20:00:00Z", ""},
		13: {"fact", "Decision: someone else's", "Brianna, in chat", []MemoryScope{repoScope("o/app")}, "2026-12-20T21:00:00Z", ""},
	}
	for id, w := range want {
		m, err := s.Memory(ctx, id)
		if err != nil {
			t.Fatalf("memory %d: %v", id, err)
		}
		when, _ := time.Parse(time.RFC3339, w.when)
		body := w.body
		if body == "" {
			body = "body " + w.title
		}
		if m.Type != w.typ || m.Title != w.title || m.Body != body || m.Source != w.source || m.Status != "active" ||
			!reflect.DeepEqual(m.Scopes, w.scopes) || !m.CreatedAt.Equal(when) || !m.UpdatedAt.Equal(when) {
			t.Errorf("memory %d = %+v, want %+v", id, m, w)
		}
	}
	if existing, err := s.Memory(ctx, 1); err != nil || existing.Title != "existing" {
		t.Fatalf("the existing memory changed: %+v, %v", existing, err)
	}
	scrubbed, err := s.Memory(ctx, 11)
	if err != nil {
		t.Fatal(err)
	}
	for field, v := range map[string]string{"title": scrubbed.Title, "body": scrubbed.Body, "source": scrubbed.Source} {
		if strings.Contains(v, "example") || !strings.Contains(v, "[redacted]") {
			t.Errorf("migrated %s = %q, want it scrubbed", field, v)
		}
	}
	if hits, err := s.SearchMemory(ctx, "password=example", 10); err != nil || len(hits) != 0 {
		t.Fatalf("search still finds the credential: %+v, %v", hits, err)
	}
	if got := countRows(t, s, "memories"); got != 13 {
		t.Fatalf("memories = %d, want 13", got)
	}
	var notes int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name='notes'").Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != 0 {
		t.Fatal("the notes table is still there")
	}
	rows, err := s.db.QueryContext(ctx, "SELECT from_ref||'>'||to_ref FROM links ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	var links []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		links = append(links, l)
	}
	rows.Close()
	if !slices.Equal(links, []string{"finding:x>memory:2", "finding:z>memory:4", "memory:3>finding:x", "memory:3>finding:z", "memory:5>finding:w", "memory:5>finding:y"}) {
		t.Fatalf("links = %v", links)
	}
	var problems int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM pragma_foreign_key_check").Scan(&problems); err != nil {
		t.Fatal(err)
	}
	if problems != 0 {
		t.Fatalf("foreign_key_check found %d problems", problems)
	}
	if _, err := s.GetMemory(ctx, "note:1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetMemory(note:1) error = %v, want ErrNotFound", err)
	}
	got, err := s.GetMemory(ctx, "memory:3")
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := got.(Memory); !ok || m.Title != "Decision: no workflow edits" {
		t.Fatalf("GetMemory(memory:3) = %#v", got)
	}
}
