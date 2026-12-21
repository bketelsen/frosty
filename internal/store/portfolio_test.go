package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func portfolioStore(t *testing.T) *Store {
	t.Helper()
	return openStore(t, filepath.Join(t.TempDir(), "test.db"))
}

func wantValidation(t *testing.T, err error) {
	t.Helper()
	var v *ValidationError
	if !errors.As(err, &v) {
		t.Fatalf("want a validation error, got %v", err)
	}
}

func TestGroupsMigrationKeepsRepositoriesAndForeignKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db := legacyDB(t, path)
	mustExec(t, db, "INSERT INTO targets(repo,base_branch,check_command,coder,reviewer,budget,updated_at) VALUES('o/r','main','make verify','c','r',3,'now')")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, path)
	repos, err := s.Repositories(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 || repos[0].FullName != "o/r" || repos[0].Criticality != "unset" || len(repos[0].Groups) != 0 {
		t.Fatalf("repositories after migration = %+v", repos)
	}
	rows, err := s.db.QueryContext(t.Context(), "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign_key_check found violations")
	}
}

func TestAddRepositoryNormalizesAndIsIdempotent(t *testing.T) {
	s, ctx := portfolioStore(t), t.Context()
	r, added, err := s.AddRepository(ctx, "Bketelsen/Frosty")
	if err != nil || !added || r.FullName != "bketelsen/frosty" || r.Lifecycle != "unset" {
		t.Fatalf("first add = %+v, %v, %v", r, added, err)
	}
	r, added, err = s.AddRepository(ctx, "bketelsen/frosty")
	if err != nil || added || r.FullName != "bketelsen/frosty" {
		t.Fatalf("second add = %+v, %v, %v", r, added, err)
	}
	for _, bad := range []string{"", "https://github.com/o/r", "o/r/tree/main", "nope", "o/ r"} {
		_, _, err := s.AddRepository(ctx, bad)
		wantValidation(t, err)
	}
	repos, err := s.Repositories(ctx)
	if err != nil || len(repos) != 1 {
		t.Fatalf("repositories = %+v, %v", repos, err)
	}
}

func TestSetRepositoryAttributes(t *testing.T) {
	s, ctx := portfolioStore(t), t.Context()
	if _, _, err := s.AddRepository(ctx, "o/r"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE repositories SET updated_at='2000-01-01T00:00:00Z' WHERE full_name='o/r'"); err != nil {
		t.Fatal(err)
	}
	in := RepositoryAttributes{Purpose: "Delivery engine", Criticality: "critical", Lifecycle: "growing", Priority: "invest"}
	if err := s.SetRepositoryAttributes(ctx, "O/R", in); err != nil {
		t.Fatal(err)
	}
	got, err := s.Repository(ctx, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	if got.Purpose != in.Purpose || got.Criticality != in.Criticality || got.Lifecycle != in.Lifecycle || got.Priority != in.Priority {
		t.Fatalf("attributes = %+v", got)
	}
	if got.UpdatedAt.Year() == 2000 {
		t.Fatal("updated_at not written")
	}
	for _, bad := range []RepositoryAttributes{
		{Criticality: "urgent", Lifecycle: "growing", Priority: "invest"},
		{Criticality: "critical", Lifecycle: "", Priority: "invest"},
		{Criticality: "critical", Lifecycle: "growing", Priority: "someday"},
	} {
		wantValidation(t, s.SetRepositoryAttributes(ctx, "o/r", bad))
	}
	if again, _ := s.Repository(ctx, "o/r"); again.Criticality != "critical" || again.Priority != "invest" {
		t.Fatalf("a rejected change changed the row: %+v", again)
	}
	if err := s.SetRepositoryAttributes(ctx, "o/missing", in); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unregistered repository: %v", err)
	}
	if _, err := s.Repository(ctx, "o/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Repository of an unregistered repository: %v", err)
	}
}

func TestRepositoryChoicesFollowPosition(t *testing.T) {
	s := portfolioStore(t)
	c, err := s.RepositoryChoices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := RepositoryChoices{
		Criticalities: []string{"unset", "critical", "high", "medium", "low"},
		Lifecycles:    []string{"unset", "new", "growing", "stable", "infra", "upstream-fork", "retired"},
		Priorities:    []string{"unset", "invest", "sustain", "hold"},
	}
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("choices = %+v", c)
	}
}

func TestSaveGroupValidatesAndUpdates(t *testing.T) {
	s, ctx := portfolioStore(t), t.Context()
	g, err := s.SaveGroup(ctx, GroupInput{Key: "gui-apps", Title: "GUI apps"})
	if err != nil || g.Key != "gui-apps" || g.Title != "GUI apps" {
		t.Fatalf("save = %+v, %v", g, err)
	}
	g, err = s.SaveGroup(ctx, GroupInput{Key: "gui-apps", Title: "GUI applications", Purpose: "Apps with a window"})
	if err != nil || g.Title != "GUI applications" || g.Purpose != "Apps with a window" {
		t.Fatalf("update = %+v, %v", g, err)
	}
	for _, bad := range []GroupInput{{Key: "GUI", Title: "x"}, {Key: "-x", Title: "x"}, {Key: "a b", Title: "x"}, {Key: "", Title: "x"}, {Key: "ok", Title: "  "}} {
		_, err := s.SaveGroup(ctx, bad)
		wantValidation(t, err)
	}
	groups, err := s.Groups(ctx)
	if err != nil || len(groups) != 1 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
}

func TestSetRepositoryGroupsReplacesMemberships(t *testing.T) {
	s, ctx := portfolioStore(t), t.Context()
	for _, name := range []string{"o/a", "o/b"} {
		if _, _, err := s.AddRepository(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"go-apps", "gui-apps", "cli-apps"} {
		if _, err := s.SaveGroup(ctx, GroupInput{Key: key, Title: key}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetRepositoryGroups(ctx, "O/A", []string{"gui-apps", "go-apps", "go-apps"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRepositoryGroups(ctx, "o/b", []string{"go-apps"}); err != nil {
		t.Fatal(err)
	}
	a, err := s.Repository(ctx, "o/a")
	if err != nil || !reflect.DeepEqual(a.Groups, []string{"go-apps", "gui-apps"}) {
		t.Fatalf("o/a groups = %v, %v", a.Groups, err)
	}
	wantValidation(t, s.SetRepositoryGroups(ctx, "o/a", []string{"cli-apps", "nope"}))
	if a, _ = s.Repository(ctx, "o/a"); !reflect.DeepEqual(a.Groups, []string{"go-apps", "gui-apps"}) {
		t.Fatalf("a rejected change changed memberships: %v", a.Groups)
	}
	if err := s.SetRepositoryGroups(ctx, "o/a", nil); err != nil {
		t.Fatal(err)
	}
	if a, _ = s.Repository(ctx, "o/a"); len(a.Groups) != 0 {
		t.Fatalf("clearing left %v", a.Groups)
	}
	if err := s.SetRepositoryGroups(ctx, "o/missing", []string{"go-apps"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unregistered repository: %v", err)
	}
	groups, err := s.Groups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	members := map[string][]string{}
	for _, g := range groups {
		members[g.Key] = g.Members
	}
	if !reflect.DeepEqual(members["go-apps"], []string{"o/b"}) || len(members["gui-apps"]) != 0 {
		t.Fatalf("members = %v", members)
	}
	repos, err := s.Repositories(ctx)
	if err != nil || len(repos) != 2 || !reflect.DeepEqual(repos[1].Groups, []string{"go-apps"}) {
		t.Fatalf("Repositories = %+v, %v", repos, err)
	}
}

func eventSummaries(t *testing.T, s *Store) []string {
	t.Helper()
	events, err := s.RecentEvents(t.Context(), 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		out = append(out, e.Summary)
	}
	return out
}

// Every portfolio change records its event in the same transaction, and a
// refused or empty change records none.
func TestPortfolioWritesRecordOneEventEach(t *testing.T) {
	s, ctx := portfolioStore(t), t.Context()
	if _, _, err := s.AddRepository(ctx, "o/r"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddRepository(ctx, "O/R"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRepositoryAttributes(ctx, "o/r", RepositoryAttributes{Criticality: "urgent", Lifecycle: "new", Priority: "hold"}); err == nil {
		t.Fatal("unknown criticality accepted")
	}
	if err := s.SetRepositoryAttributes(ctx, "o/r", RepositoryAttributes{Criticality: "low", Lifecycle: "new", Priority: "hold"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "go-apps", Title: "Go apps"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetRepositoryGroups(ctx, "o/r", []string{"nope"}); err == nil {
		t.Fatal("unknown group accepted")
	}
	if err := s.SetRepositoryGroups(ctx, "o/r", []string{"go-apps"}); err != nil {
		t.Fatal(err)
	}
	got := eventSummaries(t, s)
	want := []string{"Set groups of o/r", "Saved group go-apps", "Set attributes of o/r", "Added repository o/r"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

// Limits count characters, not bytes.
func TestPortfolioLimitsCountCharacters(t *testing.T) {
	s, ctx := portfolioStore(t), t.Context()
	if _, _, err := s.AddRepository(ctx, "o/r"); err != nil {
		t.Fatal(err)
	}
	attrs := RepositoryAttributes{Criticality: "low", Lifecycle: "new", Priority: "hold"}
	attrs.Purpose = strings.Repeat("日", 1000)
	if err := s.SetRepositoryAttributes(ctx, "o/r", attrs); err != nil {
		t.Fatalf("1000 multibyte characters refused: %v", err)
	}
	attrs.Purpose = strings.Repeat("日", 1001)
	wantValidation(t, s.SetRepositoryAttributes(ctx, "o/r", attrs))
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "k", Title: strings.Repeat("é", 100), Purpose: strings.Repeat("日", 1000)}); err != nil {
		t.Fatalf("multibyte group refused: %v", err)
	}
	_, err := s.SaveGroup(ctx, GroupInput{Key: "k", Title: strings.Repeat("é", 101)})
	wantValidation(t, err)
}

func TestSetGroupMembersReplacesAndRegisters(t *testing.T) {
	s := portfolioStore(t)
	ctx := t.Context()
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "go-apps", Title: "Go apps"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddRepository(ctx, "o/old"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetGroupMembers(ctx, "go-apps", []string{"o/old"}); err != nil {
		t.Fatal(err)
	}
	g, err := s.SetGroupMembers(ctx, "go-apps", []string{"O/New", "o/new", "o/two"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g.Members, []string{"o/new", "o/two"}) {
		t.Fatalf("members = %v", g.Members)
	}
	if _, err := s.Repository(ctx, "o/new"); err != nil {
		t.Fatalf("a new member wasn't registered: %v", err)
	}
	if last := lastEventSummary(t, s); last != "Set members of group go-apps" {
		t.Fatalf("last event = %q", last)
	}
	for _, bad := range []struct {
		key   string
		repos []string
	}{{"missing", []string{"o/new"}}, {"Not A Key", nil}, {"go-apps", []string{"not-a-repo"}}} {
		_, err := s.SetGroupMembers(ctx, bad.key, bad.repos)
		wantValidation(t, err)
	}
	if g, _ := s.SetGroupMembers(ctx, "go-apps", []string{}); len(g.Members) != 0 {
		t.Fatalf("an empty list left members %v", g.Members)
	}
	if got := countRows(t, s, "repositories"); got != 3 {
		t.Fatalf("repositories = %d, want 3 (refused writes register nothing)", got)
	}
}

func lastEventSummary(t *testing.T, s *Store) string {
	t.Helper()
	var summary string
	if err := s.db.QueryRowContext(t.Context(), "SELECT summary FROM events ORDER BY id DESC LIMIT 1").Scan(&summary); err != nil {
		t.Fatal(err)
	}
	return summary
}
