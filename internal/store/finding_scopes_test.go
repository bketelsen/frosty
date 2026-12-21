package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func wantFieldError(t *testing.T, err error, field string) {
	t.Helper()
	var v *ValidationError
	if !errors.As(err, &v) || v.Field != field {
		t.Fatalf("error = %v, want a ValidationError on %s", err, field)
	}
}

func TestFindingScopes(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := t.Context()
	f, err := s.SaveFinding(ctx, FindingInput{Key: "a", Repo: "O/App", Title: "T", Problem: "P"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.Scopes, []MemoryScope{repoScope("o/app")}) {
		t.Fatalf("scopes = %+v, want o/app", f.Scopes)
	}
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "g", Title: "G"}); err != nil {
		t.Fatal(err)
	}
	g, err := s.SaveFinding(ctx, FindingInput{Key: "b", Scopes: []MemoryScope{{Kind: "group", Group: "g"}}, Title: "T", Problem: "P"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(g.Scopes, []MemoryScope{{Kind: "group", Group: "g"}}) {
		t.Fatalf("scopes = %+v, want group g", g.Scopes)
	}
	_, err = s.SaveFinding(ctx, FindingInput{Key: "c", Title: "T", Problem: "P"})
	wantFieldError(t, err, "scopes")
	_, err = s.SaveFinding(ctx, FindingInput{Key: "c", Repo: "o/app", Scopes: []MemoryScope{orgScope}, Title: "T", Problem: "P"})
	wantFieldError(t, err, "scopes")

	// An update without scopes or repo keeps them; an empty list is refused.
	f, err = s.SaveFinding(ctx, FindingInput{Key: "a", Title: "T2", Problem: "P2"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Title != "T2" || !reflect.DeepEqual(f.Scopes, []MemoryScope{repoScope("o/app")}) {
		t.Fatalf("update = %+v, want title T2 and scope o/app kept", f)
	}
	_, err = s.SaveFinding(ctx, FindingInput{Key: "a", Scopes: []MemoryScope{}, Title: "T3", Problem: "P"})
	wantFieldError(t, err, "scopes")
	if got, _ := s.GetMemory(ctx, "finding:a"); got.(Finding).Title != "T2" {
		t.Fatalf("a refused update changed the finding: %+v", got)
	}

	f, err = s.SetFindingScopes(ctx, "a", []MemoryScope{repoScope("Frostyard/NSL"), {Kind: "group", Group: "g"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.Scopes, []MemoryScope{{Kind: "group", Group: "g"}, repoScope("frostyard/nsl")}) {
		t.Fatalf("SetFindingScopes = %+v", f.Scopes)
	}
	_, err = s.SetFindingScopes(ctx, "a", nil)
	wantFieldError(t, err, "scopes")
	if _, err := s.SetFindingScopes(ctx, "missing", []MemoryScope{orgScope}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetFindingScopes(missing) = %v, want ErrNotFound", err)
	}

	found, err := s.Findings(ctx, "Frostyard/NSL", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Key != "a" {
		t.Fatalf("Findings(Frostyard/NSL) = %+v, want finding a", found)
	}
	all, err := s.Findings(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("Findings() = %d, want 2", len(all))
	}
}

func TestInitiativeScopes(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := t.Context()
	in := InitiativeInput{Key: "i", Title: "I", Summary: "S", DoneWhen: "D"}
	i, err := s.SaveInitiative(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if i.Scopes == nil || len(i.Scopes) != 0 {
		t.Fatalf("new initiative scopes = %#v, want an empty list", i.Scopes)
	}
	in.Scopes = []MemoryScope{repoScope("o/app")}
	if i, err = s.SaveInitiative(ctx, in); err != nil || !reflect.DeepEqual(i.Scopes, []MemoryScope{repoScope("o/app")}) {
		t.Fatalf("SaveInitiative with a scope = %+v, %v", i.Scopes, err)
	}
	in.Scopes = nil
	if i, err = s.SaveInitiative(ctx, in); err != nil || !reflect.DeepEqual(i.Scopes, []MemoryScope{repoScope("o/app")}) {
		t.Fatalf("SaveInitiative without scopes = %+v, %v; want them kept", i.Scopes, err)
	}
	in.Scopes = []MemoryScope{}
	if i, err = s.SaveInitiative(ctx, in); err != nil || len(i.Scopes) != 0 {
		t.Fatalf("SaveInitiative with [] = %+v, %v; want them cleared", i.Scopes, err)
	}
	in.Scopes = []MemoryScope{orgScope, repoScope("o/app")}
	_, err = s.SaveInitiative(ctx, in)
	wantFieldError(t, err, "scopes")
	plans, err := s.Plans(ctx, "")
	if err != nil || len(plans) != 1 || plans[0].Initiative.Scopes == nil {
		t.Fatalf("Plans = %+v, %v", plans, err)
	}
}

func TestSearchMemoryFindsFindingsByScope(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := t.Context()
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "gui-apps", Title: "GUI apps"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveFinding(ctx, FindingInput{Key: "by-repo", Repo: "o/app", Title: "one", Problem: "p"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveFinding(ctx, FindingInput{Key: "by-group", Scopes: []MemoryScope{{Kind: "group", Group: "gui-apps"}}, Title: "two", Problem: "p"}); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{"o/app": "finding:by-repo", "gui-apps": "finding:by-group"} {
		hits, err := s.SearchMemory(ctx, query, 10)
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, h := range hits {
			refs = append(refs, h.Ref)
		}
		if !slices.Contains(refs, want) {
			t.Errorf("SearchMemory(%q) = %v, want %s", query, refs, want)
		}
	}
}

func TestSaveFindingRepoOnUpdateKeepsOtherScopes(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := t.Context()
	if _, err := s.SaveGroup(ctx, GroupInput{Key: "g", Title: "G"}); err != nil {
		t.Fatal(err)
	}
	both := []MemoryScope{{Kind: "group", Group: "g"}, repoScope("o/app")}
	if _, err := s.SaveFinding(ctx, FindingInput{Key: "f", Scopes: both, Title: "T", Problem: "P"}); err != nil {
		t.Fatal(err)
	}
	// Agents send repo on routine updates; a repository it already has
	// keeps every scope.
	f, err := s.SaveFinding(ctx, FindingInput{Key: "f", Repo: "O/App", Title: "T2", Problem: "P", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Title != "T2" || f.Status != "in_progress" || !reflect.DeepEqual(f.Scopes, both) {
		t.Fatalf("update with its own repo = %+v, want the title and status changed and both scopes kept", f)
	}
	// Another repository would change where it applies: that's set_finding_scopes.
	_, err = s.SaveFinding(ctx, FindingInput{Key: "f", Repo: "o/other", Title: "T3", Problem: "P"})
	wantFieldError(t, err, "repo")
	if got, _ := s.GetMemory(ctx, "finding:f"); got.(Finding).Title != "T2" || !reflect.DeepEqual(got.(Finding).Scopes, both) {
		t.Fatalf("a refused update changed the finding: %+v", got)
	}
}

func TestSetFindingScopesRecordsItsEvent(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := t.Context()
	if _, err := s.SaveFinding(ctx, FindingInput{Key: "f", Repo: "o/app", Title: "T", Problem: "P"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetFindingScopes(ctx, "f", []MemoryScope{orgScope}); err != nil {
		t.Fatal(err)
	}
	events, err := s.RecentEvents(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "memory.finding" || events[0].Summary != "Rescoped finding f" || events[0].Subject != "f" {
		t.Fatalf("events = %+v, want one memory.finding event, Rescoped finding f", events)
	}
	// A refused change records nothing.
	if _, err := s.SetFindingScopes(ctx, "f", nil); err == nil {
		t.Fatal("empty scopes accepted")
	}
	if events, _ = s.RecentEvents(ctx, 5); len(events) != 1 {
		t.Fatalf("a refused change recorded an event: %+v", events)
	}
}
