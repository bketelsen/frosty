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

// Versions 1 to 3 still review a same-patch replay, telling the reviewer.
func TestSamePatchReplayTellsTheReviewer(t *testing.T) {
	pinPipelines(t, 3)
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

// From version 4 a same-patch replay is published without a replay review:
// no Stageflow run, and CI judges the new head (ADR-0026).
func TestSamePatchReplaySkipsReview(t *testing.T) {
	f := newUpdate(t, 2, successful)
	ctx := t.Context()
	before := len(f.host.Starts())
	reviewed := f.pr.HeadSHA
	for _, name := range []string{"other", "more"} {
		base := f.move(t, name, "ok")
		task := f.refresh(t, "ci")
		if task.Candidate == reviewed || task.Verdict != "approve" || task.AttemptsUsed != 1 || task.UpdateBase != base ||
			git(t, f.remote, "rev-list", "--parents", "-1", f.pr.Branch) != task.Candidate+" "+base {
			t.Fatal("the replay should be pushed on the new base as the approved candidate", task)
		}
		reviewed = task.Candidate
		f.pr.HeadSHA = task.Candidate
	}
	if starts := f.host.Starts(); len(starts) != before {
		t.Fatal("a same-patch replay should start no Stageflow run", len(starts)-before)
	}
	steps, err := f.Store.Steps(ctx, f.pr.TaskID)
	requireOK(t, err)
	for _, s := range steps {
		if s.Name == "replay_review" {
			t.Fatal("a same-patch replay should record no replay review", s)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.checks) == 0 || !strings.Contains(f.checks[len(f.checks)-2], "Same patch as") || strings.Contains(f.checks[len(f.checks)-2], "Acceptance passed") {
		t.Fatal("the acceptance check on the new head must not claim a run that did not happen", f.checks)
	}
}

func TestSkipsReplayReview(t *testing.T) {
	same := store.Replay{Kind: "needs_verification", Old: "a", Commit: "b", SamePatch: true}
	changed, conflict := same, same
	changed.SamePatch = false
	conflict.Kind = "conflict"
	for _, c := range []struct {
		version int
		replay  store.Replay
		want    bool
	}{
		{4, same, true}, {3, same, false}, {0, same, false},
		{4, changed, false}, {4, conflict, false}, {4, store.Replay{Kind: "needs_verification", Old: "a", SamePatch: true}, false},
	} {
		if got := proof.SkipsReplayReview(proof.Plan{Pipelines: c.version}, c.replay); got != c.want {
			t.Errorf("version %d, replay %+v: got %v", c.version, c.replay, got)
		}
	}
}

// The cost of version 4: a same-patch replay that breaks against the new base
// is published without the local acceptance run that version 3 corrects it
// from, and GitHub CI on the new head is what catches it (ADR-0026).
func TestSamePatchRegressionGoesToCI(t *testing.T) {
	f := trackUpdate(t, fixtureWithCheck(t, 2, successful, `if test -e upstream && grep -q run-1 hello.txt; then echo "upstream regression" >&2; exit 1; fi`))
	before := len(f.host.Starts())
	f.move(t, "upstream", "changed")
	task := f.refresh(t, "ci")
	if len(f.host.Starts()) != before || task.AttemptsUsed != 1 || git(t, f.remote, "rev-parse", f.pr.Branch) != task.Candidate || task.Candidate == f.pr.HeadSHA {
		t.Fatal("the replay should go to CI without a local acceptance run", task, len(f.host.Starts())-before)
	}
}
