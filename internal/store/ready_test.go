package store

import (
	"testing"
	"time"
)

// ReadyLabelWork lists eligible PRs even after claiming their label, and
// keeps listing an ineligible PR until its old claim is cleared.
func TestReadyLabelWork(t *testing.T) {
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
	p := PR{TaskID: id, Repo: "o/r", Number: 7, Branch: "frosty/abc", HeadSHA: "head", BaseBranch: "main", URL: "https://example.org/pull/7", State: "open", Draft: true, CIState: "passed", CreatedAt: time.Now().UTC()}
	if err = s.SavePR(ctx, p); err != nil {
		t.Fatal(err)
	}
	set := func(status, ci, state string) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status=? WHERE id=?", status, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.ExecContext(ctx, "UPDATE pull_requests SET ci_state=?,state=? WHERE task_id=?", ci, state, id); err != nil {
			t.Fatal(err)
		}
	}
	want := func(label string, expect ...bool) {
		t.Helper()
		work, err := s.ReadyLabelWork(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(work) != len(expect) {
			t.Fatalf("%s: work %+v, want %v", label, work, expect)
		}
		for i, w := range work {
			if w.Want != expect[i] || w.TaskID != id || w.Repo != "o/r" || w.Number != 7 || w.HeadSHA != "head" {
				t.Fatalf("%s: work %+v, want %v", label, w, expect)
			}
		}
	}

	for _, c := range []struct {
		status, ci string
		ready      bool
	}{
		{"ci", "pending", false},
		{"ci_failed", "failed", false},
		{"your_review", "pending", false},
		{"your_review", "passed", true},
		{"approved", "passed", true},
		// Starting a merge resets ci_state; the PR passed every gate first.
		{"merging", "pending", true},
		{"updating", "pending", false},
		{"error", "pending", false},
		{"stale_base", "failed", false},
	} {
		set(c.status, c.ci, "open")
		if c.ready {
			want(c.status+"/"+c.ci, true)
		} else {
			want(c.status + "/" + c.ci)
		}
	}

	set("your_review", "passed", "open")
	if err = s.SetReadyLabel(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	want("labelled", true)
	claimed, err := s.ReadyLabelWork(ctx)
	if err != nil || len(claimed) != 1 || claimed[0].Claim != ReadyLabelIssued {
		t.Fatal(claimed, err)
	}
	set("error", "pending", "open")
	want("state exit", false)
	if recorded, err := s.RecordReadyLabel(ctx, claimed[0], ReadyLabelUnclaimed); err != nil || recorded {
		t.Fatalf("stale snapshot cleared the claim: %v, %v", recorded, err)
	}
	left, err := s.ReadyLabelWork(ctx)
	if err != nil || len(left) != 1 || left[0].Claim != ReadyLabelIssued {
		t.Fatal(left, err)
	}
	if recorded, err := s.RecordReadyLabel(ctx, left[0], ReadyLabelUnclaimed); err != nil || !recorded {
		t.Fatal(recorded, err)
	}
	want("unlabelled")

	// A closed or merged PR keeps whatever label it has.
	set("your_review", "passed", "open")
	if err = s.SetReadyLabel(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	set("merged", "passed", "merged")
	want("merged")
	if err = s.SetReadyLabel(ctx, 999, true); err == nil {
		t.Fatal("labelled a missing task")
	}
}
