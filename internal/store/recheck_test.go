package store

import (
	"errors"
	"testing"
	"time"
)

func recheckFixture(t *testing.T, external bool) carryFixture {
	t.Helper()
	f := newCarry(t, external, false)
	ctx := t.Context()
	f.setStatus(t, "ci")
	pr := f.pr
	pr.CIState = "failed"
	if err := f.s.RecordCI(ctx, pr, "ci_failed", "Failed", []CheckFailure{{Name: "build"}}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRecheckCIRestartsCI(t *testing.T) {
	f := recheckFixture(t, false)
	ctx := t.Context()
	old := time.Now().Add(-time.Hour)
	if _, err := f.s.db.ExecContext(ctx, "UPDATE pull_requests SET created_at=? WHERE task_id=?", stamp(old), f.pr.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecheckCI(ctx, f.pr.TaskID); err != nil {
		t.Fatal(err)
	}
	if task := f.task(t); task.Status != "ci" || task.Step != "ci" || task.Error != "" {
		t.Fatalf("task %+v", task)
	}
	pr, ok, err := f.s.PRDetailsByTask(ctx, f.pr.TaskID)
	if err != nil || !ok || pr.CIState != "pending" || pr.CISummary != "" || len(pr.Failures) != 0 || pr.HeadSHA != carryOld {
		t.Fatalf("PR %+v err=%v", pr, err)
	}
	var created string
	if err = f.s.db.QueryRowContext(ctx, "SELECT created_at FROM pull_requests WHERE task_id=?", f.pr.TaskID).Scan(&created); err != nil || created == stamp(old) {
		t.Fatal("CI clock not restarted", created, err)
	}
	steps, err := f.s.Steps(ctx, f.pr.TaskID)
	if err != nil || len(steps) != 1 || steps[0].Name != "ci" || steps[0].Status != "running" || steps[0].FinishedAt != nil || steps[0].Outcome != "" {
		t.Fatalf("steps %+v err=%v", steps, err)
	}
	if err = f.s.RecheckCI(ctx, f.pr.TaskID); !errors.Is(err, ErrNotFound) {
		t.Fatal("second recheck", err)
	}
}

func TestRecheckCIRefusesOtherStatusesAndExternal(t *testing.T) {
	f := newCarry(t, false, false)
	for _, status := range []string{"your_review", "ci", "approved", "stale_base"} {
		f.setStatus(t, status)
		if err := f.s.RecheckCI(t.Context(), f.pr.TaskID); !errors.Is(err, ErrNotFound) {
			t.Fatal(status, err)
		}
		if task := f.task(t); task.Status != status {
			t.Fatal("changed", task.Status)
		}
	}
	pr, _, _ := f.s.PRDetailsByTask(t.Context(), f.pr.TaskID)
	if pr.CIState != "passed" {
		t.Fatal("PR changed", pr.CIState)
	}
	e := recheckFixture(t, true)
	if err := e.s.RecheckCI(t.Context(), e.pr.TaskID); !errors.Is(err, ErrNotFound) {
		t.Fatal("external", err)
	}
	if task := e.task(t); task.Status != "ci_failed" {
		t.Fatal(task.Status)
	}
}

func TestRecheckCIDropsCarriedApproval(t *testing.T) {
	f := newCarry(t, false, true)
	f.baseChanged(t)
	if _, ok := f.carry(t); !ok {
		t.Fatal("no carried approval to drop")
	}
	f.setStatus(t, "ci_failed")
	if err := f.s.RecheckCI(t.Context(), f.pr.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.carry(t); ok {
		t.Fatal("carried approval survived")
	}
}

func TestRecheckCIChangesOnlyTheGivenTask(t *testing.T) {
	f := recheckFixture(t, false)
	ctx := t.Context()
	b, err := f.s.CreateBatch(ctx, "def", []Task{{Repo: "o/r", Name: "other", PlanJSON: `{"base_sha":"` + carryBase + `"}`}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := f.s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := tasks[0].ID
	if _, err = f.s.db.ExecContext(ctx, "UPDATE tasks SET status='ci_failed',candidate=? WHERE id=?", carryOld, id); err != nil {
		t.Fatal(err)
	}
	other := f.pr
	other.TaskID, other.Number, other.Branch, other.CIState = id, 8, "frosty/def", "failed"
	if err = f.s.SavePR(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err = f.s.RecheckCI(ctx, f.pr.TaskID); err != nil {
		t.Fatal(err)
	}
	if task, err := f.s.Task(ctx, id); err != nil || task.Status != "ci_failed" {
		t.Fatal(task.Status, err)
	}
	if pr, _, _ := f.s.PRDetailsByTask(ctx, id); pr.CIState != "failed" {
		t.Fatal(pr.CIState)
	}
}
