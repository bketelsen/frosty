package store

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func relationsStore(t *testing.T) *Store {
	t.Helper()
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	if _, err := s.SaveInitiative(t.Context(), InitiativeInput{Key: "i", Title: "I", Summary: "S", DoneWhen: "D"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func milestone(t *testing.T, s *Store, key, title string, prerequisites []string) (Milestone, error) {
	t.Helper()
	return s.SaveMilestone(t.Context(), MilestoneInput{Key: key, Initiative: "i", Title: title, Acceptance: "A", Prerequisites: prerequisites})
}

func mustMilestone(t *testing.T, s *Store, key string, prerequisites []string) Milestone {
	t.Helper()
	m, err := milestone(t, s, key, "T", prerequisites)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func storedMilestone(t *testing.T, s *Store, key string) Milestone {
	t.Helper()
	got, err := s.GetMemory(t.Context(), "milestone:"+key)
	if err != nil {
		t.Fatal(err)
	}
	return got.(Milestone)
}

func TestMilestonePrerequisites(t *testing.T) {
	s := relationsStore(t)
	mustMilestone(t, s, "m1", nil)
	if m := mustMilestone(t, s, "m2", []string{"m1"}); !slices.Equal(m.Prerequisites, []string{"m1"}) {
		t.Fatalf("prerequisites = %v, want [m1]", m.Prerequisites)
	}
	if m := mustMilestone(t, s, "m2", nil); !slices.Equal(m.Prerequisites, []string{"m1"}) {
		t.Fatalf("prerequisites after nil = %v, want them kept", m.Prerequisites)
	}
	if m := mustMilestone(t, s, "m2", []string{}); m.Prerequisites == nil || len(m.Prerequisites) != 0 {
		t.Fatalf("prerequisites after [] = %#v, want an empty list", m.Prerequisites)
	}
	mustMilestone(t, s, "m2", []string{"m1"})
	mustMilestone(t, s, "m3", []string{"m2"})

	for name, prerequisites := range map[string][]string{
		"unknown key":       {"nope"},
		"itself":            {"m1"},
		"two-step cycle":    {"m2"},
		"three-step cycle":  {"m3"},
		"cycle among valid": {"m3", "nope"},
	} {
		_, err := milestone(t, s, "m1", "changed", prerequisites)
		wantFieldError(t, err, "prerequisites")
		if m := storedMilestone(t, s, "m1"); m.Title != "T" || len(m.Prerequisites) != 0 {
			t.Errorf("%s: a refused save changed m1: %+v", name, m)
		}
	}
	// A new milestone whose prerequisite is unknown isn't created.
	_, err := milestone(t, s, "m4", "T", []string{"nope"})
	wantFieldError(t, err, "prerequisites")
	if _, err := s.GetMemory(t.Context(), "milestone:m4"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("m4 exists after a refused save: %v", err)
	}
	plans, err := s.Plans(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range plans[0].Milestones {
		got = append(got, m.Key+"<"+fmtList(m.Prerequisites))
	}
	if !slices.Equal(got, []string{"m1<", "m2<m1", "m3<m2"}) {
		t.Fatalf("plan milestones = %v", got)
	}
}

func fmtList(v []string) string {
	out := ""
	for i, s := range v {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

func storedFinding(t *testing.T, s *Store, key string) Finding {
	t.Helper()
	got, err := s.GetMemory(t.Context(), "finding:"+key)
	if err != nil {
		t.Fatal(err)
	}
	return got.(Finding)
}

func TestResolveFindingFixedBy(t *testing.T) {
	s := relationsStore(t)
	ctx := t.Context()
	for _, k := range []string{"f", "g"} {
		if _, err := s.SaveFinding(ctx, FindingInput{Key: k, Repo: "o/app", Title: "T", Problem: "P"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ResolveFinding(ctx, "f", "resolved", "done", []string{"Frostyard/NSL#142"}); err != nil {
		t.Fatal(err)
	}
	if f := storedFinding(t, s, "f"); f.Status != "resolved" || !slices.Equal(f.FixedBy, []string{"frostyard/nsl#142"}) {
		t.Fatalf("finding f = %+v, want resolved and fixed by frostyard/nsl#142", f)
	}
	if _, err := s.Repository(ctx, "frostyard/nsl"); err != nil {
		t.Fatalf("frostyard/nsl isn't registered: %v", err)
	}
	for _, bad := range []string{"nsl#142", "frostyard/nsl#0", "frostyard/nsl#x", "frostyard/nsl", "frostyard/nsl#-3", " "} {
		err := s.ResolveFinding(ctx, "g", "resolved", "done", []string{"o/app#1", bad})
		wantFieldError(t, err, "fixed_by")
		if g := storedFinding(t, s, "g"); g.Status != "open" || len(g.FixedBy) != 0 {
			t.Errorf("%q: a refused resolve changed g: %+v", bad, g)
		}
	}
	if err := s.ResolveFinding(ctx, "f", "resolved", "again", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ResolveFinding(ctx, "f", "resolved", "and again", []string{"o/app#7", "frostyard/nsl#142"}); err != nil {
		t.Fatal(err)
	}
	if f := storedFinding(t, s, "f"); f.Resolution != "and again" || !slices.Equal(f.FixedBy, []string{"frostyard/nsl#142", "o/app#7"}) {
		t.Fatalf("finding f = %+v, want both fixes", f)
	}
	if err := s.ResolveFinding(ctx, "missing", "resolved", "x", []string{"o/app#1"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ResolveFinding(missing) = %v, want ErrNotFound", err)
	}
	if found, err := s.Findings(ctx, "o/app", "resolved"); err != nil || len(found) != 1 || len(found[0].FixedBy) != 2 {
		t.Fatalf("Findings = %+v, %v", found, err)
	}
}

func TestInitiativeBlockedBy(t *testing.T) {
	s := relationsStore(t)
	ctx := t.Context()
	if _, err := s.SaveFinding(ctx, FindingInput{Key: "x", Repo: "o/app", Title: "T", Problem: "P"}); err != nil {
		t.Fatal(err)
	}
	in := InitiativeInput{Key: "i", Title: "I", Summary: "S", DoneWhen: "D", BlockedBy: []string{"x"}}
	i, err := s.SaveInitiative(ctx, in)
	if err != nil || !slices.Equal(i.BlockedBy, []string{"x"}) {
		t.Fatalf("SaveInitiative = %+v, %v; want blocked by x", i, err)
	}
	in.BlockedBy = nil
	if i, err = s.SaveInitiative(ctx, in); err != nil || !slices.Equal(i.BlockedBy, []string{"x"}) {
		t.Fatalf("SaveInitiative(nil) = %+v, %v; want blockers kept", i.BlockedBy, err)
	}
	in.BlockedBy, in.Title = []string{"x", "nope"}, "changed"
	_, err = s.SaveInitiative(ctx, in)
	wantFieldError(t, err, "blocked_by")
	plans, err := s.Plans(ctx, "")
	if err != nil || plans[0].Initiative.Title != "I" || !slices.Equal(plans[0].Initiative.BlockedBy, []string{"x"}) {
		t.Fatalf("a refused save changed the initiative: %+v, %v", plans, err)
	}
	in.BlockedBy, in.Title = []string{}, "I"
	if i, err = s.SaveInitiative(ctx, in); err != nil || i.BlockedBy == nil || len(i.BlockedBy) != 0 {
		t.Fatalf("SaveInitiative([]) = %#v, %v; want blockers cleared", i.BlockedBy, err)
	}
}

func TestSearchMemoryFindsMilestonesByPrerequisite(t *testing.T) {
	s := relationsStore(t)
	mustMilestone(t, s, "first-step", nil)
	mustMilestone(t, s, "m2", []string{"first-step"})
	hits, err := s.SearchMemory(t.Context(), "first-step", 10)
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, h := range hits {
		refs = append(refs, h.Ref)
	}
	if !slices.Contains(refs, "milestone:m2") {
		t.Fatalf("SearchMemory(first-step) = %v, want milestone:m2", refs)
	}
}

func TestRelationKeysAreExact(t *testing.T) {
	s := relationsStore(t)
	mustMilestone(t, s, "build ", nil)
	mustMilestone(t, s, "build", nil)
	if m := mustMilestone(t, s, "ship", []string{"build "}); !slices.Equal(m.Prerequisites, []string{"build "}) {
		t.Fatalf("prerequisites = %q, want the exact key \"build \"", m.Prerequisites)
	}
	_, err := milestone(t, s, "ship", "T", []string{" "})
	wantFieldError(t, err, "prerequisites")
}

func TestRelationKeysRefuseCredentials(t *testing.T) {
	s := relationsStore(t)
	ctx := t.Context()
	// Keys stored before this check could hold one.
	if _, err := s.SaveFinding(ctx, FindingInput{Key: "password=example", Repo: "o/app", Title: "T", Problem: "P"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.SaveInitiative(ctx, InitiativeInput{Key: "i", Title: "I", Summary: "S", DoneWhen: "D", BlockedBy: []string{"password=example"}})
	wantFieldError(t, err, "blocked_by")
	_, err = milestone(t, s, "m", "T", []string{"token=abcdefabcdef"})
	wantFieldError(t, err, "prerequisites")
}

func TestFixedByErrorDoesNotEchoTheRef(t *testing.T) {
	s := relationsStore(t)
	ctx := t.Context()
	if _, err := s.SaveFinding(ctx, FindingInput{Key: "f", Repo: "o/app", Title: "T", Problem: "P"}); err != nil {
		t.Fatal(err)
	}
	err := s.ResolveFinding(ctx, "f", "resolved", "x", []string{"o/app#1", `password="example"`})
	wantFieldError(t, err, "fixed_by")
	if strings.Contains(err.Error(), "example") || !strings.Contains(err.Error(), "2") {
		t.Fatalf("error = %q, want it to name the second ref without echoing it", err)
	}
}
