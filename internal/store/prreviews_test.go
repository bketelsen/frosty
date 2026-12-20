package store

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPRReviewDedupWindow(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	r := PRReview{Repo: "owner/repo", Number: 1, HeadSHA: "head"}
	id, err := s.QueuePRReview(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Focus = "another request"
	check := func() {
		t.Helper()
		if got, err := s.QueuePRReview(ctx, r); err != nil || got != id {
			t.Fatalf("duplicate: %d, %v", got, err)
		}
	}
	check()
	active, ok, err := s.NextPRReview(ctx, 1, 1, nil)
	if err != nil || !ok {
		t.Fatal(err)
	}
	check()
	active.Verdict, active.Summary = "approve", "looks fine"
	if err = s.FinishPRReview(ctx, active, "done"); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err = s.db.Exec("UPDATE pr_reviews SET finished_at=?", stamp(time.Now().Add(-25*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if got, err := s.QueuePRReview(ctx, r); err != nil || got == id {
		t.Fatal("expired", got, err)
	}
	r.HeadSHA = "other"
	if got, err := s.QueuePRReview(ctx, r); err != nil || got <= 2 {
		t.Fatal("new head", got, err)
	}
}

func TestPRReviewCapConcurrent(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	r := PRReview{Repo: "owner/repo", Number: 1, HeadSHA: "head"}
	id, err := s.QueuePRReview(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.NextPRReview(ctx, 1, 1, nil); err != nil || !ok {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			_, err := s.QueuePRReview(ctx, PRReview{Repo: r.Repo, Number: i + 2, HeadSHA: r.HeadSHA})
			if err != nil && !strings.Contains(err.Error(), "5") {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	rows, err := s.PRReviews(ctx)
	if err != nil || len(rows) != 5 {
		t.Fatal(len(rows), err)
	}
	if got, err := s.QueuePRReview(ctx, r); err != nil || got != id {
		t.Fatal("dedup at cap", got, err)
	}
}

func TestPRReviewRequestableAfterErrorOrCancel(t *testing.T) {
	for _, end := range []string{"error", "cancelled"} {
		t.Run(end, func(t *testing.T) {
			s := openStore(t, filepath.Join(t.TempDir(), "db"))
			ctx := t.Context()
			r := PRReview{Repo: "owner/repo", Number: 1, HeadSHA: "head"}
			id, err := s.QueuePRReview(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			active, _, err := s.NextPRReview(ctx, 1, 1, nil)
			if err != nil {
				t.Fatal(err)
			}
			if end == "cancelled" {
				if err = s.CancelPRReview(ctx, id); err != nil {
					t.Fatal(err)
				}
			} else {
				active.Error = "the stage failed"
			}
			if err = s.FinishPRReview(ctx, active, end); err != nil {
				t.Fatal(err)
			}
			got, err := s.QueuePRReview(ctx, r)
			if err != nil || got == id {
				t.Fatalf("not requeued: %d, %v", got, err)
			}
			if again, err := s.QueuePRReview(ctx, r); err != nil || again != got {
				t.Fatalf("queued duplicate: %d, %v", again, err)
			}
			old, err := s.PRReview(ctx, id)
			if err != nil || old.Status != end || (end == "error" && old.Error != "the stage failed") {
				t.Fatal(old, err)
			}
		})
	}
}
