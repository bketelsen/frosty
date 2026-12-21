package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var (
	orgScope = MemoryScope{Kind: "org"}
)

func groupScope(key string) MemoryScope { return MemoryScope{Kind: "group", Group: key} }
func repoScope(name string) MemoryScope { return MemoryScope{Kind: "repository", Repo: name} }

func fact(title string, scopes ...MemoryScope) MemoryInput {
	return MemoryInput{Type: "fact", Title: title, Body: "body of " + title, Source: "test", Scopes: scopes}
}

func mustSaveMemory(t *testing.T, s *Store, in MemoryInput) Memory {
	t.Helper()
	m, err := s.SaveMemory(t.Context(), in)
	if err != nil {
		t.Fatalf("SaveMemory(%q): %v", in.Title, err)
	}
	return m
}

func countRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMemoriesMigrationSeedsTypesAndKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db := legacyDB(t, path)
	mustExec(t, db, "INSERT INTO notes(title,body,source,scope,created_at,updated_at) VALUES('n','b','s','frosty','now','now')")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, path)
	// 0021 then turns the note into a memory.
	if got := countRows(t, s, "memories"); got != 1 {
		t.Fatalf("memories after migration = %d, want 1 (from the note)", got)
	}
	rows, err := s.db.QueryContext(t.Context(), "SELECT value, authority FROM memory_types ORDER BY position")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var v, a string
		if err := rows.Scan(&v, &a); err != nil {
			t.Fatal(err)
		}
		got = append(got, v+":"+a)
	}
	want := []string{"decision:brian", "principle:brian", "goal:brian", "question:anyone", "aspiration:anyone", "fact:anyone"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("memory_types = %v, want %v", got, want)
	}
	var problems int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM pragma_foreign_key_check").Scan(&problems); err != nil {
		t.Fatal(err)
	}
	if problems != 0 {
		t.Fatalf("foreign_key_check found %d problems", problems)
	}
}

func TestMemoryScopeTriggers(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	repoOnly := mustSaveMemory(t, s, fact("repo only", repoScope("o/r")))
	if _, err := s.db.ExecContext(ctx, "INSERT INTO memory_scopes(memory_id,kind) VALUES(?, 'org')", repoOnly.ID); err == nil {
		t.Fatal("an org row next to a repository row was accepted")
	}
	orgOnly := mustSaveMemory(t, s, fact("org only", orgScope))
	if _, err := s.db.ExecContext(ctx, "INSERT INTO memory_scopes(memory_id,kind,repo) VALUES(?, 'repository', 'o/r')", orgOnly.ID); err == nil {
		t.Fatal("a repository row next to an org row was accepted")
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE memory_scopes SET kind='org', repo=NULL WHERE memory_id=?", repoOnly.ID); err == nil {
		t.Fatal("a scope row was updated in place")
	}
}

func TestSaveMemoryValidates(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "gui-apps", Title: "GUI apps"}); err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]MemoryInput{
		"no title":          {Type: "fact", Source: "s", Scopes: []MemoryScope{orgScope}},
		"no source":         {Type: "fact", Title: "t", Scopes: []MemoryScope{orgScope}},
		"unknown type":      {Type: "rumour", Title: "t", Source: "s", Scopes: []MemoryScope{orgScope}},
		"no scope":          {Type: "fact", Title: "t", Source: "s"},
		"unknown kind":      {Type: "fact", Title: "t", Source: "s", Scopes: []MemoryScope{{Kind: "team"}}},
		"org with repo":     {Type: "fact", Title: "t", Source: "s", Scopes: []MemoryScope{{Kind: "org", Repo: "o/r"}}},
		"group without key": {Type: "fact", Title: "t", Source: "s", Scopes: []MemoryScope{{Kind: "group"}}},
		"group with repo":   {Type: "fact", Title: "t", Source: "s", Scopes: []MemoryScope{{Kind: "group", Group: "gui-apps", Repo: "o/r"}}},
		"unknown group":     {Type: "fact", Title: "t", Source: "s", Scopes: []MemoryScope{groupScope("cli-apps")}},
		"bad repository":    {Type: "fact", Title: "t", Source: "s", Scopes: []MemoryScope{repoScope("not-a-repo")}},
		"repo with group":   {Type: "fact", Title: "t", Source: "s", Scopes: []MemoryScope{{Kind: "repository", Repo: "o/r", Group: "gui-apps"}}},
		"org and a group":   {Type: "fact", Title: "t", Source: "s", Scopes: []MemoryScope{orgScope, groupScope("gui-apps")}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.SaveMemory(ctx, in)
			wantValidation(t, err)
		})
	}
	if got := countRows(t, s, "memories"); got != 0 {
		t.Fatalf("refused saves left %d memories", got)
	}
	if got := countRows(t, s, "repositories"); got != 0 {
		t.Fatalf("refused saves registered %d repositories", got)
	}
}

func TestSaveMemoryRegistersRepositoriesAndCollapsesScopes(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "gui-apps", Title: "GUI apps"}); err != nil {
		t.Fatal(err)
	}
	m := mustSaveMemory(t, s, MemoryInput{
		Type: "decision", Title: "  Ship weekly  ", Body: "b", Rationale: "r", Source: "Brian, 2026-12-21", RevisitWhen: "after 4 releases",
		Scopes: []MemoryScope{repoScope("Frostyard/NSL"), repoScope("frostyard/nsl"), groupScope("gui-apps"), groupScope("gui-apps"), repoScope("frostyard/chairlift")},
	})
	if m.ID == 0 || m.Status != "active" || m.Type != "decision" || m.Title != "Ship weekly" || m.Rationale != "r" || m.RevisitWhen != "after 4 releases" {
		t.Fatalf("saved memory = %+v", m)
	}
	want := []MemoryScope{groupScope("gui-apps"), repoScope("frostyard/chairlift"), repoScope("frostyard/nsl")}
	if !reflect.DeepEqual(m.Scopes, want) {
		t.Fatalf("scopes = %+v, want %+v", m.Scopes, want)
	}
	if _, err := s.Repository(ctx, "frostyard/nsl"); err != nil {
		t.Fatalf("the scoped repository wasn't registered: %v", err)
	}
	got, err := s.Memory(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, m) {
		t.Fatalf("Memory(%d) = %+v, want %+v", m.ID, got, m)
	}
	if _, err := s.Memory(ctx, m.ID+100); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Memory(unknown) error = %v, want ErrNotFound", err)
	}
}

func TestSetMemoryScopesCorrectsInPlace(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "go-apps", Title: "Go apps"}); err != nil {
		t.Fatal(err)
	}
	m := mustSaveMemory(t, s, fact("scoped", orgScope))
	for _, scopes := range [][]MemoryScope{{groupScope("go-apps")}, {repoScope("o/r"), groupScope("go-apps")}, {orgScope}} {
		got, err := s.SetMemoryScopes(ctx, m.ID, scopes)
		if err != nil {
			t.Fatalf("SetMemoryScopes(%+v): %v", scopes, err)
		}
		if got.ID != m.ID || len(got.Scopes) != len(scopes) {
			t.Fatalf("after SetMemoryScopes(%+v): %+v", scopes, got)
		}
	}
	_, err := s.SetMemoryScopes(ctx, m.ID, nil)
	wantValidation(t, err)
	got, err := s.Memory(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Scopes, []MemoryScope{orgScope}) {
		t.Fatalf("a refused correction changed the scopes to %+v", got.Scopes)
	}
	if _, err := s.SetMemoryScopes(ctx, m.ID+100, []MemoryScope{orgScope}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetMemoryScopes(unknown) error = %v, want ErrNotFound", err)
	}
}

func TestRetireMemory(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	m := mustSaveMemory(t, s, fact("old", orgScope))
	_, err := s.RetireMemory(ctx, m.ID, "  ")
	wantValidation(t, err)
	got, err := s.RetireMemory(ctx, m.ID, "no longer true")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "retired" || got.EndedReason != "no longer true" || got.EndedAt.IsZero() {
		t.Fatalf("retired memory = %+v", got)
	}
	_, err = s.RetireMemory(ctx, m.ID, "again")
	wantValidation(t, err)
	if _, err := s.RetireMemory(ctx, m.ID+100, "gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RetireMemory(unknown) error = %v, want ErrNotFound", err)
	}
}

func TestSupersedeMemory(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	old := mustSaveMemory(t, s, fact("Go 1.24", repoScope("o/r")))
	repl, err := s.SupersedeMemory(ctx, old.ID, MemoryInput{Type: "fact", Title: "Go 1.25", Source: "go.mod"}, "upgraded")
	if err != nil {
		t.Fatal(err)
	}
	if repl.ID == old.ID || repl.Status != "active" || !reflect.DeepEqual(repl.Scopes, old.Scopes) {
		t.Fatalf("replacement = %+v (old scopes %+v)", repl, old.Scopes)
	}
	ended, err := s.Memory(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ended.Status != "superseded" || ended.SupersededBy != repl.ID || ended.EndedReason != "upgraded" || ended.EndedAt.IsZero() {
		t.Fatalf("superseded memory = %+v", ended)
	}
	before := countRows(t, s, "memories")
	_, err = s.SupersedeMemory(ctx, old.ID, fact("Go 1.26", orgScope), "")
	wantValidation(t, err)
	_, err = s.SupersedeMemory(ctx, repl.ID, MemoryInput{Type: "fact", Source: "s"}, "")
	wantValidation(t, err)
	if got := countRows(t, s, "memories"); got != before {
		t.Fatalf("refused supersedes inserted %d memories", got-before)
	}
	again, err := s.Memory(ctx, repl.ID)
	if err != nil || again.Status != "active" {
		t.Fatalf("a refused supersede changed the replacement: %+v, %v", again, err)
	}
	if _, err := s.SupersedeMemory(ctx, old.ID+100, fact("x", orgScope), ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SupersedeMemory(unknown) error = %v, want ErrNotFound", err)
	}
}

func TestPromoteMemory(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	m := mustSaveMemory(t, s, MemoryInput{Type: "aspiration", Title: "One pane of glass", Source: "Brian", Scopes: []MemoryScope{orgScope}})
	_, err := s.PromoteMemory(ctx, m.ID, "no-such-initiative", "")
	wantValidation(t, err)
	if _, err := s.SaveInitiative(ctx, InitiativeInput{Key: "dashboard", Title: "Dashboard", Summary: "See everything.", DoneWhen: "Brian uses it daily."}); err != nil {
		t.Fatal(err)
	}
	got, err := s.PromoteMemory(ctx, m.ID, "dashboard", "planned")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "promoted" || got.PromotedTo != "dashboard" || got.EndedReason != "planned" || got.EndedAt.IsZero() {
		t.Fatalf("promoted memory = %+v", got)
	}
	_, err = s.PromoteMemory(ctx, m.ID, "dashboard", "")
	wantValidation(t, err)
	// A key is matched exactly, as SaveInitiative stores it.
	other := mustSaveMemory(t, s, MemoryInput{Type: "aspiration", Title: "Another", Source: "Brian", Scopes: []MemoryScope{orgScope}})
	_, err = s.PromoteMemory(ctx, other.ID, " dashboard ", "")
	wantValidation(t, err)
	_, err = s.PromoteMemory(ctx, other.ID, "  ", "")
	wantValidation(t, err)
}

func TestScopeLookupsUseAnIndex(t *testing.T) {
	s := portfolioStore(t)
	for _, q := range []string{
		"SELECT kind FROM memory_scopes WHERE memory_id=1",
		"DELETE FROM memory_scopes WHERE memory_id=1",
	} {
		rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+q)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		if joined := strings.Join(plan, "; "); !strings.Contains(joined, "memory_scopes_memory") {
			t.Errorf("%s: plan %q doesn't use memory_scopes_memory", q, joined)
		}
	}
}

func TestMemoriesForRepository(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	for _, g := range []string{"gui-apps", "go-apps", "cli-apps"} {
		if _, err := s.SaveGroup(ctx, GroupInput{Key: g, Title: g}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []string{"o/app", "o/other"} {
		if _, _, err := s.AddRepository(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetRepositoryGroups(ctx, "o/app", []string{"gui-apps", "go-apps"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRepositoryGroups(ctx, "o/other", []string{"cli-apps"}); err != nil {
		t.Fatal(err)
	}
	orgFact := mustSaveMemory(t, s, fact("org fact", orgScope))
	twoGroups := mustSaveMemory(t, s, fact("both groups", groupScope("gui-apps"), groupScope("go-apps")))
	repoQ := mustSaveMemory(t, s, MemoryInput{Type: "question", Title: "repo question", Source: "s", Scopes: []MemoryScope{repoScope("O/App")}})
	decision := mustSaveMemory(t, s, MemoryInput{Type: "decision", Title: "group decision", Source: "Brian", Scopes: []MemoryScope{groupScope("go-apps")}})
	newerFact := mustSaveMemory(t, s, fact("newer repo fact", repoScope("o/app")))
	mustSaveMemory(t, s, fact("other repo", repoScope("o/other")))
	mustSaveMemory(t, s, fact("other group", groupScope("cli-apps")))
	retired := mustSaveMemory(t, s, fact("retired", orgScope))
	if _, err := s.RetireMemory(ctx, retired.ID, "stale"); err != nil {
		t.Fatal(err)
	}
	tie := mustSaveMemory(t, s, fact("tie", repoScope("o/app")))
	// Creation times that disagree with insertion order, and a tie that only
	// the id can break, so the test fails if either ordering key is ignored.
	for id, at := range map[int64]string{
		orgFact.ID:   "2026-01-03T00:00:00.000000000Z",
		newerFact.ID: "2026-01-02T00:00:00.000000000Z",
		twoGroups.ID: "2026-01-01T00:00:00.000000000Z",
		tie.ID:       "2026-01-01T00:00:00.000000000Z",
	} {
		if _, err := s.db.ExecContext(ctx, "UPDATE memories SET created_at=? WHERE id=?", at, id); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.MemoriesFor(ctx, "o/app")
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		id  int64
		via []MemoryScope
	}
	var rows []row
	for _, a := range got {
		rows = append(rows, row{a.ID, a.Via})
	}
	want := []row{
		{decision.ID, []MemoryScope{groupScope("go-apps")}},
		{repoQ.ID, []MemoryScope{repoScope("o/app")}},
		{orgFact.ID, []MemoryScope{orgScope}},
		{newerFact.ID, []MemoryScope{repoScope("o/app")}},
		{tie.ID, []MemoryScope{repoScope("o/app")}},
		{twoGroups.ID, []MemoryScope{groupScope("go-apps"), groupScope("gui-apps")}},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("MemoriesFor(o/app) =\n %+v\nwant\n %+v", rows, want)
	}
	if got[0].Title != "group decision" || !strings.Contains(got[5].Body, "both groups") {
		t.Fatalf("applied memories don't carry their fields: %+v", got)
	}
	if _, err := s.MemoriesFor(ctx, "o/unregistered"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("MemoriesFor(unregistered) error = %v, want ErrNotFound", err)
	}
	_, err = s.MemoriesFor(ctx, "not a repo")
	wantValidation(t, err)
}

func TestMemoryWritesRecordOneEventEach(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	if _, err := s.SaveInitiative(ctx, InitiativeInput{Key: "i", Title: "I", Summary: "S.", DoneWhen: "D."}); err != nil {
		t.Fatal(err)
	}
	events := func() int { return countRows(t, s, "events") }
	steps := []struct {
		name string
		run  func() error
		want string
	}{
		{"save", func() error { _, err := s.SaveMemory(ctx, fact("a", orgScope)); return err }, "Saved memory 1"},
		{"rescope", func() error { _, err := s.SetMemoryScopes(ctx, 1, []MemoryScope{repoScope("o/r")}); return err }, "Rescoped memory 1"},
		{"supersede", func() error { _, err := s.SupersedeMemory(ctx, 1, fact("b"), ""); return err }, "Superseded memory 1 with 2"},
		{"promote", func() error { _, err := s.PromoteMemory(ctx, 2, "i", ""); return err }, "Promoted memory 2 to i"},
		{"retire", func() error {
			if _, err := s.SaveMemory(ctx, fact("c", orgScope)); err != nil {
				return err
			}
			_, err := s.RetireMemory(ctx, 3, "stale")
			return err
		}, "Retired memory 3"},
	}
	for _, st := range steps {
		before := events()
		if err := st.run(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if got := lastEventSummary(t, s); got != st.want {
			t.Fatalf("%s: last event = %q, want %q", st.name, got, st.want)
		}
		if st.name != "retire" && events() != before+1 {
			t.Fatalf("%s recorded %d events", st.name, events()-before)
		}
	}
	before := events()
	_, err := s.RetireMemory(ctx, 3, "again")
	wantValidation(t, err)
	_, err = s.SaveMemory(ctx, fact("no scope"))
	wantValidation(t, err)
	if events() != before {
		t.Fatalf("refused writes recorded %d events", events()-before)
	}
}

func TestRepositoryWithMemories(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "go-apps", Title: "Go apps"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetGroupMembers(ctx, "go-apps", []string{"o/app"}); err != nil {
		t.Fatal(err)
	}
	mustSaveMemory(t, s, fact("group fact", groupScope("go-apps")))
	r, applies, err := s.RepositoryWithMemories(ctx, "O/App")
	if err != nil {
		t.Fatal(err)
	}
	if r.FullName != "o/app" || len(r.Groups) != 1 || len(applies) != 1 || applies[0].Via[0].Group != "go-apps" {
		t.Fatalf("RepositoryWithMemories = %+v, %+v", r, applies)
	}
	if _, _, err := s.RepositoryWithMemories(ctx, "o/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unregistered repository error = %v, want ErrNotFound", err)
	}
}
