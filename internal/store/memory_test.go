package store

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func memoryStore(t *testing.T) *Store { return openStore(t, filepath.Join(t.TempDir(), "memory.db")) }
func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func field(t *testing.T, err error, name string) {
	t.Helper()
	var v *ValidationError
	if !errors.As(err, &v) || v.Field != name {
		t.Fatalf("want validation error for %s", name)
	}
}

func TestSaveWatchDefaultsAndPartialUpdate(t *testing.T) {
	s, c := memoryStore(t), t.Context()
	w, err := s.SaveWatch(c, WatchInput{Repo: "A/B"})
	check(t, err)
	if w.Repo != "a/b" || !w.Enabled || w.EveryHours != 1 || w.MinPRs != 1 || w.MinFailures != 1 {
		t.Fatal(w)
	}
	w, err = s.SaveWatch(c, WatchInput{Repo: w.Repo, Enabled: new(false), MinPRs: new(0), EveryHours: new(2)})
	check(t, err)
	w, err = s.SaveWatch(c, WatchInput{Repo: w.Repo, MinFailures: new(3)})
	check(t, err)
	if w.Enabled || w.EveryHours != 2 || w.MinPRs != 0 || w.MinFailures != 3 {
		t.Fatal(w)
	}
}

func TestDueWatches(t *testing.T) {
	s, c := memoryStore(t), t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	for _, r := range []string{"a/b", "a/c", "a/d", "a/e"} {
		_, err := s.SaveWatch(c, WatchInput{Repo: r, Enabled: new(r != "a/e")})
		check(t, err)
	}
	check(t, s.UpdateWatchResult(c, "a/b", now, now.Add(time.Nanosecond), "", ""))
	check(t, s.UpdateWatchResult(c, "a/c", now, now, "", ""))
	got, err := s.DueWatches(c, now)
	check(t, err)
	if len(got) != 2 || got[0].Repo != "a/c" || got[1].Repo != "a/d" {
		t.Fatal(got)
	}
}

func TestSaveSnapshotKeepsFive(t *testing.T) {
	s, c := memoryStore(t), t.Context()
	for i := 6; i >= 0; i-- {
		check(t, s.SaveSnapshot(c, Snapshot{Repo: "a/b", ID: strconv.Itoa(i), ObservedAt: time.Unix(1, int64(i))}, []SnapshotItem{{Kind: "issue", Title: strconv.Itoa(i)}}))
	}
	var n int
	check(t, s.db.QueryRow("SELECT count(*) FROM snapshots").Scan(&n))
	snap, items, ok, err := s.LatestSnapshot(c, "a/b")
	check(t, err)
	if n != 5 || !ok || snap.ID != "6" || len(items) != 1 || items[0].Title != "6" {
		t.Fatal(n, snap, items)
	}
}

func TestFindingLifecycle(t *testing.T) {
	s, c := memoryStore(t), t.Context()
	in := FindingInput{Repo: "a/b", Key: "x", Title: "Bug", Problem: "Failure"}
	f, err := s.SaveFinding(c, in)
	check(t, err)
	if f.Status != "open" {
		t.Fatal(f)
	}
	field(t, s.DeferFinding(c, "x", " ", "later"), "reason")
	field(t, s.DeferFinding(c, "x", "busy", " "), "revisit_when")
	check(t, s.DeferFinding(c, "x", "busy", "later"))
	fs, err := s.Findings(c, "a/b", "deferred")
	check(t, err)
	if len(fs) != 1 || fs[0].RevisitWhen != "later" {
		t.Fatal(fs)
	}
	check(t, s.UndeferFinding(c, "x"))
	check(t, s.ResolveFinding(c, "x", "dismissed", "duplicate", nil))
	fs, err = s.Findings(c, "", "dismissed")
	check(t, err)
	if len(fs) != 1 || fs[0].Resolution != "duplicate" || fs[0].DeferReason != "" {
		t.Fatal(fs)
	}
	field(t, s.ResolveFinding(c, "x", "open", "", nil), "status")
	in.Status = "unknown"
	_, err = s.SaveFinding(c, in)
	field(t, err, "status")
}

func TestSaveInitiativeRequiresSummaryAndDoneWhen(t *testing.T) {
	s := memoryStore(t)
	in := InitiativeInput{Key: "i", Title: "Plan", Summary: "   ", DoneWhen: "   "}
	_, err := s.SaveInitiative(t.Context(), in)
	field(t, err, "summary")
	in.Summary = "Summary."
	_, err = s.SaveInitiative(t.Context(), in)
	field(t, err, "done_when")
}

func TestMilestoneNeedsInitiative(t *testing.T) {
	_, err := memoryStore(t).SaveMilestone(t.Context(), MilestoneInput{Key: "m", Title: "Step", Acceptance: "ok", Initiative: "none"})
	field(t, err, "initiative")
}

func seed(t *testing.T, s *Store) {
	c := t.Context()
	_, err := s.SaveInitiative(c, InitiativeInput{Key: "i", Title: "Plan", Summary: "Find me", DoneWhen: "Ready"})
	check(t, err)
	_, err = s.SaveMilestone(c, MilestoneInput{Key: "m", Initiative: "i", Title: "Step", Acceptance: "Find me"})
	check(t, err)
	_, err = s.SaveFinding(c, FindingInput{Key: "f", Repo: "a/b", Title: "Bug", Problem: "Find me"})
	check(t, err)
	_, err = s.SaveMemory(c, MemoryInput{Type: "fact", Title: "Memo", Body: "Find me", Source: "a review", Scopes: []MemoryScope{{Kind: "org"}}})
	check(t, err)
	_, err = s.SaveWatch(c, WatchInput{Repo: "a/b"})
	check(t, err)
	check(t, s.ResolveFinding(c, "f", "resolved", "fixed", []string{"a/b#3"}))
}

func TestPlansOrderedWithMilestones(t *testing.T) {
	s, c := memoryStore(t), t.Context()
	seed(t, s)
	_, err := s.SaveInitiative(c, InitiativeInput{Key: "a", Title: "Later", Summary: "Summary", DoneWhen: "Ready", Position: new(2)})
	check(t, err)
	_, err = s.SaveMilestone(c, MilestoneInput{Key: "a", Title: "First", Initiative: "i", Acceptance: "Ready"})
	check(t, err)
	p, err := s.Plans(c, "proposed")
	check(t, err)
	if len(p) != 2 || p[0].Initiative.Key != "i" || len(p[0].Milestones) != 2 || p[0].Milestones[0].Key != "a" {
		t.Fatal(p)
	}
}

func TestSearchMemory(t *testing.T) {
	s := memoryStore(t)
	seed(t, s)
	for _, n := range []int{2, 4} {
		hits, err := s.SearchMemory(t.Context(), "fIND ME", n)
		check(t, err)
		if len(hits) != n {
			t.Fatal(hits)
		}
	}
}

func TestSearchMemoryFindsMemoriesBySource(t *testing.T) {
	s := memoryStore(t)
	seed(t, s)
	hits, err := s.SearchMemory(t.Context(), "a review", 10)
	check(t, err)
	if len(hits) != 1 || hits[0].Ref != "memory:1" || hits[0].Title != "Memo" {
		t.Fatal(hits)
	}
}

func TestSearchMemoryFindsMemoriesByScope(t *testing.T) {
	s := memoryStore(t)
	c := t.Context()
	_, err := s.SaveGroup(c, GroupInput{Key: "gui-apps", Title: "GUI apps"})
	check(t, err)
	_, err = s.SaveMemory(c, MemoryInput{Type: "fact", Title: "Scoped", Source: "s", Scopes: []MemoryScope{{Kind: "repository", Repo: "o/app"}, {Kind: "group", Group: "gui-apps"}}})
	check(t, err)
	if _, err := s.SaveMemory(c, MemoryInput{Type: "question", Title: "Later", Source: "s", RevisitWhen: "after the spring release", Scopes: []MemoryScope{{Kind: "org"}}}); err != nil {
		t.Fatal(err)
	}
	if hits, err := s.SearchMemory(c, "spring release", 10); err != nil || len(hits) != 1 || hits[0].Ref != "memory:2" {
		t.Fatalf("search by revisit condition = %+v, %v", hits, err)
	}
	for _, q := range []string{"o/app", "gui-apps"} {
		hits, err := s.SearchMemory(c, q, 10)
		check(t, err)
		if len(hits) != 1 || hits[0].Ref != "memory:1" {
			t.Fatalf("search %q = %+v", q, hits)
		}
	}
}

func TestGetMemoryRefs(t *testing.T) {
	s := memoryStore(t)
	seed(t, s)
	for _, ref := range []string{"finding:f", "initiative:i", "milestone:m", "memory:1", "watch:a/b"} {
		v, err := s.GetMemory(t.Context(), ref)
		check(t, err)
		if v == nil {
			t.Fatal(ref)
		}
	}
	for _, ref := range []string{"missing", "note:1", "memory:2", "memory:x", "memory:-1", "finding:z", "initiative:z"} {
		_, err := s.GetMemory(t.Context(), ref)
		if !errors.Is(err, ErrNotFound) {
			t.Error(ref)
		}
	}
}

func TestWritesNotify(t *testing.T) {
	s, c := memoryStore(t), t.Context()
	notified := func(name string, write func() error) {
		t.Helper()
		ch, cancel := s.Changes()
		defer cancel()
		check(t, write())
		select {
		case <-ch:
		default:
			t.Errorf("%s did not notify", name)
		}
	}
	notified("SaveWatch", func() error {
		_, err := s.SaveWatch(c, WatchInput{Repo: "a/b"})
		return err
	})
	notified("SaveFinding", func() error {
		_, err := s.SaveFinding(c, FindingInput{Key: "f", Repo: "a/b", Title: "Bug", Problem: "Failure"})
		return err
	})
	notified("SaveInitiative", func() error {
		_, err := s.SaveInitiative(c, InitiativeInput{Key: "i", Title: "Plan", Summary: "Summary", DoneWhen: "Ready"})
		return err
	})
	notified("SaveMilestone", func() error {
		_, err := s.SaveMilestone(c, MilestoneInput{Key: "m", Initiative: "i", Title: "Step", Acceptance: "Ready"})
		return err
	})
	notified("SetFindingScopes", func() error {
		_, err := s.SetFindingScopes(c, "f", []MemoryScope{{Kind: "org"}})
		return err
	})
	org := []MemoryScope{{Kind: "org"}}
	notified("SaveMemory", func() error {
		_, err := s.SaveMemory(c, MemoryInput{Type: "fact", Title: "Memo", Source: "s", Scopes: org})
		return err
	})
	notified("SetMemoryScopes", func() error {
		_, err := s.SetMemoryScopes(c, 1, []MemoryScope{{Kind: "repository", Repo: "a/b"}})
		return err
	})
	notified("SupersedeMemory", func() error {
		_, err := s.SupersedeMemory(c, 1, MemoryInput{Type: "fact", Title: "Memo 2", Source: "s"}, "")
		return err
	})
	notified("RetireMemory", func() error {
		_, err := s.RetireMemory(c, 2, "stale")
		return err
	})
	notified("PromoteMemory", func() error {
		m, err := s.SaveMemory(c, MemoryInput{Type: "aspiration", Title: "Idea", Source: "s", Scopes: org})
		if err == nil {
			_, err = s.PromoteMemory(c, m.ID, "i", "")
		}
		return err
	})
	notified("DeferFinding", func() error { return s.DeferFinding(c, "f", "wait", "tomorrow") })
	notified("UndeferFinding", func() error { return s.UndeferFinding(c, "f") })
	notified("ResolveFinding", func() error { return s.ResolveFinding(c, "f", "resolved", "done", []string{"a/b#1"}) })
	notified("SaveSnapshot", func() error {
		return s.SaveSnapshot(c, Snapshot{ID: "1", Repo: "a/b", ObservedAt: time.Now()}, nil)
	})
	notified("UpdateWatchResult", func() error {
		return s.UpdateWatchResult(c, "a/b", time.Now(), time.Now(), "", "")
	})
}

func TestSaveFindingPreservesSourceURL(t *testing.T) {
	s, c := memoryStore(t), t.Context()
	const source = "https://github.com/a/b/issues/12"
	_, err := s.SaveFinding(c, FindingInput{Key: "f", Repo: "a/b", Title: "Bug", Problem: "Failure", SourceURL: source})
	check(t, err)
	f, err := s.SaveFinding(c, FindingInput{Key: "f", Repo: "a/b", Title: "Bug", Problem: "Updated"})
	check(t, err)
	if f.Problem != "Updated" || f.SourceURL != source {
		t.Fatal(f)
	}
}

func TestSaveMilestonePreservesEvidenceAndPrerequisites(t *testing.T) {
	s, c := memoryStore(t), t.Context()
	_, err := s.SaveInitiative(c, InitiativeInput{Key: "i", Title: "Plan", Summary: "Summary", DoneWhen: "Ready"})
	check(t, err)
	_, err = s.SaveMilestone(c, MilestoneInput{Key: "review", Initiative: "i", Title: "Review", Acceptance: "Ready"})
	check(t, err)
	_, err = s.SaveMilestone(c, MilestoneInput{Key: "m", Initiative: "i", Title: "Step", Acceptance: "Ready", Evidence: "CI", Prerequisites: []string{"review"}})
	check(t, err)
	m, err := s.SaveMilestone(c, MilestoneInput{Key: "m", Initiative: "i", Title: "Step", Acceptance: "Updated"})
	check(t, err)
	if m.Acceptance != "Updated" || m.Evidence != "CI" || len(m.Prerequisites) != 1 || m.Prerequisites[0] != "review" {
		t.Fatal(m)
	}
}
