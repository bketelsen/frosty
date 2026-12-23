package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func extObs(n int, class string) ExternalObs {
	return ExternalObs{Repo: "o/r", Number: n, Class: class, AuthorLogin: "a", HeadSHA: strings.Repeat("a", 40), HeadRepo: "o/r", Title: "t"}
}

func extSeed(t *testing.T, s *Store, enabled bool) {
	t.Helper()
	if _, err := s.SaveWatch(t.Context(), WatchInput{Repo: "o/r", Enabled: &enabled}); err != nil {
		t.Fatal(err)
	}
}

func TestExternalPRsExcludeOwnedByRecordNotTitle(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	extSeed(t, s, true)
	// #7 is Frosty's own; #8 is tracked as external; #9 merely looks like Frosty's.
	settledPRSeed(t, s, "head", "passed")
	if _, err := s.AdoptExternalPR(ctx, ExternalPR{Repo: "o/r", Number: 8, Title: "x", Branch: "b", BaseBranch: "main", Head: strings.Repeat("a", 40), MergeBase: strings.Repeat("c", 40)}, "owner"); err != nil {
		t.Fatal(err)
	}
	liar := extObs(9, ClassContributor)
	liar.Title = "feat: Frosty task #1"
	if err := s.SaveExternalScan(ctx, ExternalScan{Repo: "o/r", At: time.Now(), Complete: true, Seen: []ExternalObs{extObs(7, ClassContributor), extObs(8, ClassContributor), liar}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ExternalPRs(ctx)
	if err != nil || len(got) != 2 || got[0].Number != 8 || got[1].Number != 9 {
		t.Fatalf("%+v %v", got, err)
	}
	counts, err := s.ExternalPRCounts(ctx)
	if err != nil || counts[ClassContributor] != 2 {
		t.Fatalf("%v %v", counts, err)
	}
	// Owned PRs are never vet candidates either.
	d := extObs(7, ClassDependabot)
	if err = s.SaveExternalScan(ctx, ExternalScan{Repo: "o/r", At: time.Now(), Complete: true, Seen: []ExternalObs{d}}); err != nil {
		t.Fatal(err)
	}
	if c, err := s.VetCandidates(ctx, "o/r"); err != nil || len(c) != 0 {
		t.Fatalf("%v %v", c, err)
	}
	if _, res, err := s.QueueVet(ctx, PRReview{Repo: "o/r", Number: 7, HeadSHA: d.HeadSHA, BaseSHA: d.HeadSHA}); err != nil || res != VetOwned {
		t.Fatalf("%v %v", res, err)
	}
}

func TestExternalPRsNeedAnEnabledWatch(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	extSeed(t, s, false)
	if err := s.SaveExternalScan(t.Context(), ExternalScan{Repo: "o/r", At: time.Now(), Complete: true, Seen: []ExternalObs{extObs(1, ClassContributor)}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ExternalPRs(t.Context()); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestExternalPRMatchesLatestAdvisory(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	extSeed(t, s, true)
	if err := s.SaveExternalScan(ctx, ExternalScan{Repo: "o/r", At: time.Now(), Complete: true, Seen: []ExternalObs{extObs(1, ClassContributor)}}); err != nil {
		t.Fatal(err)
	}
	id, err := s.QueuePRReview(ctx, PRReview{Repo: "o/r", Number: 1, HeadSHA: strings.Repeat("e", 40), BaseSHA: "b"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.ExternalPRs(ctx)
	if err != nil || len(got) != 1 || !got[0].HasReview || got[0].Review.ID != id || got[0].Review.HeadSHA == got[0].HeadSHA {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestQueueVetIsAtomicUnderConcurrency(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	extSeed(t, s, true)
	results := make(chan VetResult, 20)
	for range 20 {
		go func() {
			_, res, err := s.QueueVet(ctx, PRReview{Repo: "o/r", Number: 1, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40)})
			if err != nil {
				t.Error(err)
			}
			results <- res
		}()
	}
	queued := 0
	for range 20 {
		if <-results == VetQueued {
			queued++
		}
	}
	reviews, err := s.PRReviews(ctx)
	if err != nil || queued != 1 || len(reviews) != 1 {
		t.Fatalf("queued %d, reviews %d, %v", queued, len(reviews), err)
	}
}

func TestMigration0025IsForwardOnlyAndAdditive(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	for _, table := range []string{"external_prs", "external_pr_scans", "dependabot_vets"} {
		if _, err := s.db.Exec("SELECT count(*) FROM " + table); err != nil {
			t.Errorf("%s: %v", table, err)
		}
	}
}

func TestPausedWatchNeverQueuesAVet(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	extSeed(t, s, true)
	d := extObs(1, ClassDependabot)
	if err := s.SaveExternalScan(ctx, ExternalScan{Repo: "o/r", At: time.Now(), Complete: true, Seen: []ExternalObs{d}}); err != nil {
		t.Fatal(err)
	}
	if c, err := s.VetCandidates(ctx, "o/r"); err != nil || len(c) != 1 {
		t.Fatalf("%v %v", c, err)
	}
	// The watch is paused after the candidate list and the live read.
	extSeed(t, s, false)
	if c, err := s.VetCandidates(ctx, "o/r"); err != nil || len(c) != 0 {
		t.Fatalf("%v %v", c, err)
	}
	if _, res, err := s.QueueVet(ctx, PRReview{Repo: "o/r", Number: 1, HeadSHA: d.HeadSHA, BaseSHA: d.HeadSHA}); err != nil || res != VetPaused {
		t.Fatalf("%v %v", res, err)
	}
	if r, err := s.PRReviews(ctx); err != nil || len(r) != 0 {
		t.Fatalf("%v %v", r, err)
	}
}

func TestOpenExternalCountUsesOwnershipFilter(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	extSeed(t, s, true)
	settledPRSeed(t, s, "head", "passed") // o/r#7 is Frosty's own
	if err := s.SaveExternalScan(ctx, ExternalScan{Repo: "o/r", At: time.Now(), Complete: true, Seen: []ExternalObs{extObs(7, ClassContributor)}}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.OpenExternalCount(ctx, "o/r"); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}

func TestExternalScansShowMissingAndFailedReads(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	extSeed(t, s, true)
	got, err := s.ExternalScans(ctx)
	if err != nil || len(got) != 1 || got[0].Read {
		t.Fatalf("%+v %v", got, err)
	}
	if err = s.FailExternalScan(ctx, "o/r", time.Now(), "HTTP 502"); err != nil {
		t.Fatal(err)
	}
	if got, err = s.ExternalScans(ctx); err != nil || !got[0].Read || got[0].Complete || got[0].Error != "HTTP 502" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestExternalPRPrefersAdvisoryOfThisHeadAndBase(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	extSeed(t, s, true)
	o := extObs(1, ClassContributor)
	o.BaseSHA = strings.Repeat("b", 40)
	if err := s.SaveExternalScan(ctx, ExternalScan{Repo: "o/r", At: time.Now(), Complete: true, Seen: []ExternalObs{o}}); err != nil {
		t.Fatal(err)
	}
	match, err := s.QueuePRReview(ctx, PRReview{Repo: "o/r", Number: 1, HeadSHA: o.HeadSHA, BaseSHA: o.BaseSHA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.QueuePRReview(ctx, PRReview{Repo: "o/r", Number: 1, HeadSHA: strings.Repeat("e", 40), BaseSHA: o.BaseSHA}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ExternalPRs(ctx)
	if err != nil || len(got) != 1 || got[0].Review.ID != match || got[0].Review.BaseSHA != o.BaseSHA {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestManualReviewOfChangedBaseIsNotDeduplicated(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	head := strings.Repeat("a", 40)
	a, err := s.QueuePRReview(ctx, PRReview{Repo: "o/r", Number: 1, HeadSHA: head, BaseSHA: strings.Repeat("b", 40)})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.QueuePRReview(ctx, PRReview{Repo: "o/r", Number: 1, HeadSHA: head, BaseSHA: strings.Repeat("c", 40)})
	if err != nil || b == a {
		t.Fatalf("%d %d %v", a, b, err)
	}
	if again, err := s.QueuePRReview(ctx, PRReview{Repo: "o/r", Number: 1, HeadSHA: head, BaseSHA: strings.Repeat("c", 40)}); err != nil || again != b {
		t.Fatalf("%d %v", again, err)
	}
}

func TestDueWatchesRotateByLatestVet(t *testing.T) {
	s, ctx := openStore(t, filepath.Join(t.TempDir(), "db")), t.Context()
	for _, r := range []string{"a/one", "a/two"} {
		if _, err := s.SaveWatch(ctx, WatchInput{Repo: r}); err != nil {
			t.Fatal(err)
		}
	}
	if _, res, err := s.QueueVet(ctx, PRReview{Repo: "a/one", Number: 1, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40)}); err != nil || res != VetQueued {
		t.Fatalf("%v %v", res, err)
	}
	got, err := s.DueWatches(ctx, time.Now().Add(time.Hour))
	if err != nil || len(got) != 2 || got[0].Repo != "a/two" {
		t.Fatalf("%+v %v", got, err)
	}
}
