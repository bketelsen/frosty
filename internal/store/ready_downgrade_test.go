package store

import (
	"testing"
	"time"
)

// A newer build may leave a ready_label claim this build does not know, such
// as 2 for a label request whose outcome is unconfirmed. After a fallback to
// this build, the claim must survive until the newer build returns: the
// labeler gets no work for it, and neither recorder value replaces it.
func TestReadyLabelKeepsUnknownClaims(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	b, err := s.CreateBatch(ctx, "abc", []Task{{Repo: "o/r", Name: "claimed"}, {Repo: "o/r", Name: "other"}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, other := tasks[0].ID, tasks[1].ID
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, task := range []int64{id, other} {
		if err := s.SavePR(ctx, PR{TaskID: task, Repo: "o/r", Number: 7 + i, Branch: "frosty/abc", HeadSHA: "head", BaseBranch: "main", URL: "https://example.org/pull/7", State: "open", Draft: true, CIState: "passed", CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	// The other PR always has work, so an unknown claim must not hide it.
	exec("UPDATE tasks SET status='your_review' WHERE id=?", other)

	for _, claim := range []int{2, 3} {
		for _, c := range []struct{ status, ci, state string }{
			{"your_review", "passed", "open"},
			{"approved", "passed", "open"},
			{"merging", "pending", "open"},
			// State exits, which clear a known claim.
			{"your_review", "pending", "open"},
			{"ci_failed", "failed", "open"},
			{"queued", "passed", "open"},
			{"updating", "passed", "open"},
			{"stale_base", "failed", "open"},
			{"error", "pending", "open"},
			{"closed", "passed", "closed"},
			{"merged", "passed", "merged"},
		} {
			exec("UPDATE tasks SET status=? WHERE id=?", c.status, id)
			exec("UPDATE pull_requests SET ci_state=?,state=?,ready_label=? WHERE task_id=?", c.ci, c.state, claim, id)
			work, err := s.ReadyLabelWork(ctx)
			if err != nil || len(work) != 1 || work[0].TaskID != other {
				t.Errorf("claim %d in %+v: work %+v, %v; want only task %d", claim, c, work, err, other)
			}
			for _, on := range []bool{true, false} {
				exec("UPDATE pull_requests SET ready_label=? WHERE task_id=?", claim, id)
				if err := s.SetReadyLabel(ctx, id, on); err != nil {
					t.Fatal(err)
				}
				if got := readyClaim(t, s, id); got != claim {
					t.Errorf("claim %d in %+v: SetReadyLabel(%v) stored %d", claim, c, on, got)
				}
			}
		}
	}
}

// This build stores only 0 and 1, from either known claim.
func TestSetReadyLabelStoresKnownClaims(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	b, err := s.CreateBatch(ctx, "abc", []Task{{Repo: "o/r", Name: "task"}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := tasks[0].ID
	if err := s.SavePR(ctx, PR{TaskID: id, Repo: "o/r", Number: 7, HeadSHA: "head", State: "open", CIState: "passed"}); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, true, true, false} {
		if err := s.SetReadyLabel(ctx, id, on); err != nil {
			t.Fatal(err)
		}
		want := 0
		if on {
			want = 1
		}
		if got := readyClaim(t, s, id); got != want {
			t.Fatalf("SetReadyLabel(%v) stored %d", on, got)
		}
	}
}

func readyClaim(t *testing.T, s *Store, id int64) int {
	t.Helper()
	var claim int
	if err := s.db.QueryRowContext(t.Context(), "SELECT ready_label FROM pull_requests WHERE task_id=?", id).Scan(&claim); err != nil {
		t.Fatal(err)
	}
	return claim
}
