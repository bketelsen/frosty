package store

import (
	"errors"
	"testing"
	"time"
)

func ptrNow() *time.Time { now := time.Now().UTC(); return &now }

func exhausted(t *testing.T, s *Store, status, reason, verdict string, used, round int) Task {
	t.Helper()
	id := stoppedTask(t, s, status, "")
	if _, err := s.db.ExecContext(t.Context(), "UPDATE tasks SET error=?,verdict=?,attempts_used=?,round=? WHERE id=?", reason, verdict, used, round, id); err != nil {
		t.Fatal(err)
	}
	task, err := s.Task(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestCanGrantAttempt(t *testing.T) {
	s := deliveryStore(t)
	cases := []struct {
		status, reason, verdict string
		used                    int
		want                    bool
	}{
		{"budget_exhausted", "", "changes_requested", 3, true},
		{"budget_exhausted", AttemptsExhausted, "", 3, true},
		{"needs_scope", CorrectionsExhausted, "changes_requested", 3, true},
		{"needs_scope", "", "approve", 3, true}, // a send-back with no attempts left
		{"needs_scope", "", "needs_scope", 3, false},
		{"needs_scope", "", "changes_requested", 2, false},
		{"budget_exhausted", VerificationFailed, "", 3, true}, // ADR-0022: a failed run can get another try
		{"needs_scope", HostFailure, "", 3, true},
		{"budget_exhausted", VerificationFailed, "", 2, false},
		{"publish_refused", "", "approve", 3, false},
		{"error", "", "", 3, false},
		{"your_review", "", "approve", 3, false},
	}
	for _, c := range cases {
		task := exhausted(t, s, c.status, c.reason, c.verdict, c.used, 2)
		if got := CanGrantAttempt(task); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}

func TestGrantAttemptRecordsRoundAndRequeues(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	task := exhausted(t, s, "budget_exhausted", "", "changes_requested", 3, 2)
	if _, err := s.SaveStep(ctx, Step{TaskID: task.ID, Name: "review", Round: 2, Status: "succeeded", Outcome: "{}", FinishedAt: ptrNow()}); err != nil {
		t.Fatal(err)
	}
	if err := s.GrantAttempt(ctx, task.ID, "budget_exhausted:2:3/2"); !errors.Is(err, ErrNotFound) {
		t.Fatal("granted against a stale binding", err)
	}
	if err := s.GrantAttempt(ctx, task.ID, GrantBinding(task)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, task.ID)
	if err != nil || got.Status != "queued" || got.Granted != 1 || got.Allowed() != 4 || got.Error != "" || got.FinishedAt != nil {
		t.Fatal(got, err)
	}
	steps, err := s.Steps(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := steps[len(steps)-1]
	if last.Name != "grant" || last.Round != 3 || last.Attempts != 1 || last.Status != "succeeded" {
		t.Fatal(last)
	}
	// The same assertion can't grant twice: the task moved on.
	if err := s.GrantAttempt(ctx, task.ID, GrantBinding(task)); !errors.Is(err, ErrNotFound) {
		t.Fatal("granted twice", err)
	}
}

func TestGrantAttemptResumesUpdateInReplayRound(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	task := exhausted(t, s, "needs_scope", CorrectionsExhausted, "approve", 3, 3)
	if _, err := s.SaveStep(ctx, Step{TaskID: task.ID, Name: "replay", Round: 3, Status: "succeeded", Outcome: "{}", FinishedAt: ptrNow()}); err != nil {
		t.Fatal(err)
	}
	if err := s.GrantAttempt(ctx, task.ID, GrantBinding(task)); err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(ctx, task.ID)
	if err != nil || got.Status != "updating" || got.Granted != 1 {
		t.Fatal(got, err)
	}
	steps, err := s.Steps(ctx, task.ID)
	if err != nil || steps[len(steps)-1].Name != "grant" || steps[len(steps)-1].Round != 3 {
		t.Fatal(steps, err)
	}
}
