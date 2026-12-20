package store

import (
	"errors"
	"testing"
)

func stoppedTask(t *testing.T, s *Store, status string, prState string) int64 {
	t.Helper()
	ctx := t.Context()
	b, err := s.CreateBatch(ctx, "fp-"+status+prState, []Task{{Repo: "o/r", Name: "task", Budget: 3}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	task := tasks[0]
	if _, err := s.db.ExecContext(ctx, "UPDATE tasks SET status=? WHERE id=?", status, task.ID); err != nil {
		t.Fatal(err)
	}
	if prState != "" {
		p := PR{TaskID: task.ID, Repo: "o/r", Number: int(task.ID), Branch: "frosty/x", HeadSHA: "h", BaseBranch: "main", URL: "https://example.org/pull/1", State: prState, CIState: "pending"}
		if err := s.SavePR(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	return task.ID
}

func TestWithdrawTaskStoppedStatuses(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	for _, status := range []string{"budget_exhausted", "publish_refused", "needs_scope"} {
		id := stoppedTask(t, s, status, "")
		if err := s.WithdrawTask(ctx, id); err != nil {
			t.Fatal(status, err)
		}
		if got, err := s.Task(ctx, id); err != nil || got.Status != "withdrawn" || got.FinishedAt == nil {
			t.Fatal(status, got, err)
		}
		// A closed PR no longer blocks withdrawing.
		id = stoppedTask(t, s, status, "closed")
		if err := s.WithdrawTask(ctx, id); err != nil {
			t.Fatal(status, "closed PR", err)
		}
	}
}

func TestWithdrawTaskRefusesOpenPRAndOtherStatuses(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	cases := map[string]string{}
	for _, status := range []string{"budget_exhausted", "publish_refused", "needs_scope"} {
		cases[status] = "open"
	}
	for _, status := range []string{"your_review", "ci_failed", "merged", "closed", "withdrawn"} {
		cases[status] = ""
	}
	for status, pr := range cases {
		id := stoppedTask(t, s, status, pr)
		if err := s.WithdrawTask(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s (PR %q): err = %v", status, pr, err)
		}
		if got, err := s.Task(ctx, id); err != nil || got.Status != status {
			t.Errorf("%s changed: %v %v", status, got.Status, err)
		}
	}
}
