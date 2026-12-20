package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
)

// Tests for version 1 pipelines and later (ADR-0021).

func TestReviewerGetsPreviousFindingsAndFinalRound(t *testing.T) {
	f := newFixture(t, 2, approveFrom(4))
	ctx := t.Context()
	got := f.run(t, "reviewed")
	starts := f.host.Starts()
	if got.Round != 2 || len(starts) != 4 {
		t.Fatal(got, len(starts))
	}
	first, second := starts[1].Task.Input, starts[3].Task.Input
	if _, ok := first["previous_findings"]; ok || first["final_round"] != nil {
		t.Fatal("the first review has no earlier findings and one attempt left", first)
	}
	if second["previous_findings"] != "fix this" || second["previous_candidate"] != first["candidate"] || second["final_round"] != true {
		t.Fatal("the last review should get the earlier findings, their candidate and final_round", second)
	}
	plan, err := StoredPlan(ctx, got)
	requireOK(t, err)
	if plan.Pipelines != pipelines.Current || !strings.Contains(got.PlanJSON, fmt.Sprintf(`"pipelines":%d`, pipelines.Current)) {
		t.Fatal("a new plan should bind the current pipelines", got.PlanJSON)
	}
	steps, err := f.Store.Steps(ctx, got.ID)
	requireOK(t, err)
	if _, err = PublicationEvidence(ctx, f.SF, got, plan, steps); err != nil {
		t.Fatal("proof should rebuild the version 1 review input:", err)
	}
}

func TestLegacyPlanKeepsItsReviewInput(t *testing.T) {
	legacyPipelines(t)
	f := newFixture(t, 2, approveFrom(4))
	ctx := t.Context()
	got := f.run(t, "reviewed")
	second := f.host.Starts()[3].Task.Input
	for _, key := range []string{"previous_findings", "previous_candidate", "final_round"} {
		if _, ok := second[key]; ok {
			t.Fatal("a version 0 plan must keep the request it was approved with:", key)
		}
	}
	if strings.Contains(got.PlanJSON, "pipelines\":") {
		t.Fatal("a version 0 plan must keep its canonical JSON", got.PlanJSON)
	}
	plan, err := StoredPlan(ctx, got)
	requireOK(t, err)
	steps, err := f.Store.Steps(ctx, got.ID)
	requireOK(t, err)
	if _, err = PublicationEvidence(ctx, f.SF, got, plan, steps); err != nil {
		t.Fatal(err)
	}
}

func TestConflictCorrectionHasItsOwnAllowance(t *testing.T) {
	f := newUpdate(t, 1, successful)
	base := f.move(t, "hello.txt", "conflict")
	task := f.refresh(t, "ci")
	starts := f.host.Starts()
	if task.AttemptsUsed != 1 || task.Granted != 0 || len(starts) != 4 || starts[2].GitSHA != base || maxAttempts(t, starts[2]) != float64(2) ||
		starts[2].Task.Input["remaining_corrections"] != float64(2) || git(t, f.remote, "rev-parse", f.pr.Branch) != task.Candidate {
		t.Fatal("a conflict should be corrected without spending the budget", task, len(starts))
	}
}

func TestConflictAllowanceThenBudget(t *testing.T) {
	// The delivery spends the whole budget; every correction review asks for changes.
	f := newUpdate(t, 1, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.StageID == "review" && s.RunID >= runID(3) {
			env.Payload["verdict"] = "changes_requested"
			env.Summary = "fix the merge"
		}
		return env
	})
	f.move(t, "hello.txt", "conflict")
	task := f.refresh(t, "needs_scope")
	starts := f.host.Starts()
	if task.AttemptsUsed != 1 || len(starts) != 6 || starts[5].Task.Input["final_round"] != true || starts[5].Task.Input["previous_findings"] != "fix the merge" {
		t.Fatal("two free correction rounds should run, the last one final", task, len(starts))
	}
	if !store.CanGrantAttempt(task) {
		t.Fatal("the owner should be able to grant an attempt once the allowance and budget are spent", task)
	}
}

func TestSamePatchReplayTellsTheReviewer(t *testing.T) {
	f := newUpdate(t, 2, successful)
	f.move(t, "other", "ok")
	f.refresh(t, "ci")
	if f.host.Starts()[2].Task.Input["same_patch"] != true {
		t.Fatal("a replay with an identical patch should say so")
	}
}

func TestLegacySameReplayHasNoSamePatch(t *testing.T) {
	legacyPipelines(t)
	f := newUpdate(t, 2, successful)
	f.move(t, "other", "ok")
	f.refresh(t, "ci")
	if _, ok := f.host.Starts()[2].Task.Input["same_patch"]; ok {
		t.Fatal("a version 0 plan must keep its replay request")
	}
}

func TestChargedSpendsFreeAttemptsFirst(t *testing.T) {
	for _, c := range []struct{ start, free, budget, remaining, want int }{
		{0, 0, 3, 3, 0}, {0, 0, 3, 1, 2}, // no allowance: budget-remaining
		{1, 2, 3, 2, 1}, {1, 2, 3, 1, 1}, {1, 2, 3, 0, 1}, // budget 1, all used, 2 free
		{1, 2, 5, 1, 2}, // budget 3, 1 used: 2 free then 1 charged
	} {
		if got := proof.Charged(c.start, c.free, c.budget, c.remaining); got != c.want {
			t.Errorf("Charged%+v = %d", c, got)
		}
	}
}
