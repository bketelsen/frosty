package delivery

import (
	"context"
	"errors"
	"testing"

	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
)

// approveFrom requests changes on every review before run n, then approves.
func approveFrom(n int) fakehost.Script {
	return func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.StageID == "review" && s.RunID < runID(n) {
			env.Payload["verdict"] = "changes_requested"
			env.Summary = "fix this"
		}
		return env
	}
}

func runID(n int) string { return "run-" + string(rune('0'+n)) }

func maxAttempts(t *testing.T, s stageflow.StartRequest) any {
	t.Helper()
	stage := s.Pipeline["stages"].([]any)[0].(map[string]any)
	return stage["on_verify_fail"].(map[string]any)["max_attempts"]
}

func TestGrantedAttemptRunsNextRoundAndPublishes(t *testing.T) {
	f := newFixture(t, 2, approveFrom(6))
	ctx := t.Context()
	got := f.run(t, "budget_exhausted")
	if got.AttemptsUsed != 2 || got.Round != 2 || !store.CanGrantAttempt(got) {
		t.Fatal(got)
	}
	requireOK(t, f.Store.GrantAttempt(ctx, got.ID, store.GrantBinding(got)))
	got = f.run(t, "reviewed")
	starts := f.host.Starts()
	if got.Round != 3 || got.AttemptsUsed != 3 || got.Granted != 1 || got.Allowed() != 3 || len(starts) != 6 {
		t.Fatal(got, len(starts))
	}
	if starts[4].Task.ID != "frosty-1-implement-3-1" || starts[4].Task.Input["feedback"] != "fix this" || maxAttempts(t, starts[4]) != float64(1) {
		t.Fatal("the granted round should get one attempt and the last review's feedback", starts[4].Task.ID)
	}
	plan, err := StoredPlan(ctx, got)
	requireOK(t, err)
	steps, err := f.Store.Steps(ctx, got.ID)
	requireOK(t, err)
	if _, err = PublicationEvidence(ctx, f.SF, got, plan, steps); err != nil {
		t.Fatal("proof should accept the granted bound:", err)
	}
	// The grant must be in the history, and the task's count must match it.
	forged := got
	forged.Granted = 0
	if _, err = PublicationEvidence(ctx, f.SF, forged, plan, steps); err == nil {
		t.Fatal("proof accepted attempts beyond the approved budget without a grant")
	}
	var withoutGrant []store.Step
	for _, s := range steps {
		if s.Name != "grant" {
			withoutGrant = append(withoutGrant, s)
		}
	}
	if _, err = PublicationEvidence(ctx, f.SF, got, plan, withoutGrant); err == nil {
		t.Fatal("proof accepted a grant count with no grant step")
	}
}

func TestGrantRefusesReviewerNeedsScope(t *testing.T) {
	f := newFixture(t, 1, verdict("needs_scope"))
	got := f.run(t, "needs_scope")
	if store.CanGrantAttempt(got) {
		t.Fatal("offered an attempt after the reviewer asked for a new scope")
	}
	if err := f.Store.GrantAttempt(t.Context(), got.ID, store.GrantBinding(got)); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestGrantedAttemptCorrectsConflict(t *testing.T) {
	legacyPipelines(t) // version 1 has a conflict allowance: see converge_test.go
	f := newUpdate(t, 1, successful)
	ctx := t.Context()
	base := f.move(t, "hello.txt", "conflict")
	task := f.refresh(t, "needs_scope")
	if task.Error != store.CorrectionsExhausted || !store.CanGrantAttempt(task) {
		t.Fatal(task)
	}
	requireOK(t, f.Store.GrantAttempt(ctx, task.ID, store.GrantBinding(task)))
	task = f.refresh(t, "ci")
	starts := f.host.Starts()
	if task.AttemptsUsed != 2 || task.Granted != 1 || len(starts) != 4 || starts[2].GitSHA != base || maxAttempts(t, starts[2]) != float64(1) ||
		starts[2].Task.Input["remaining_corrections"] != float64(1) || git(t, f.remote, "rev-parse", f.pr.Branch) != task.Candidate {
		t.Fatal(task, len(starts))
	}
}
