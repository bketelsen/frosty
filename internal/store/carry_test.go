package store

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

const (
	carryOld     = "1111111111111111111111111111111111111111"
	carryReplay  = "2222222222222222222222222222222222222222"
	carryBase    = "3333333333333333333333333333333333333333"
	carryNewBase = "4444444444444444444444444444444444444444"
	carryOther   = "5555555555555555555555555555555555555555"
	carryOutcome = "carried: base moved before merge; waiting for a same-patch replay"
)

type carryFixture struct {
	s          *Store
	pr         PR
	approval   int64
	approvedAt time.Time
}

// newCarry is a task in your_review at carryOld with CI passed. With wait, the
// owner approved it to merge: an approvals row and a merge wait at carryOld.
func newCarry(t *testing.T, external, wait bool) carryFixture {
	t.Helper()
	s, ctx := deliveryStore(t), t.Context()
	b, err := s.CreateBatch(ctx, "abc", []Task{{Repo: "o/r", Name: "task", PlanJSON: `{"base_sha":"` + carryBase + `"}`}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	id := tasks[0].ID
	if _, err = s.db.ExecContext(ctx, "UPDATE tasks SET status='your_review',candidate=?,verdict='approve',external=? WHERE id=?", carryOld, external, id); err != nil {
		t.Fatal(err)
	}
	f := carryFixture{s: s, pr: PR{TaskID: id, Repo: "o/r", Number: 7, URL: "https://example.org/pull/7", Branch: "frosty/abc", HeadSHA: carryOld, BaseBranch: "main", State: "open", Draft: true, CIState: "passed", CISummary: "CI passed"}}
	if err = s.SavePR(ctx, f.pr); err != nil {
		t.Fatal(err)
	}
	if !wait {
		return f
	}
	if f.approval, err = s.StartApproval(ctx, Approval{Kind: "approve_merge", Targets: fmt.Sprint(id), Binding: carryOld, Login: "owner", Node: "desktop", CredentialID: "credential"}); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishApproval(ctx, f.approval, "done"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Approvals(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	f.approvedAt = rows[0].At
	p := f.pr
	p.Draft = false
	now := time.Now()
	if err = s.RecordPRDecision(ctx, p, &MergeWait{ApprovalID: f.approval, Head: carryOld, BaseSHA: carryBase, Method: "squash", WorkflowSince: now.Truncate(time.Second), StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f carryFixture) baseChanged(t *testing.T) {
	t.Helper()
	if err := f.s.ApplyPRNotice(t.Context(), "o/r", 7, "base_changed", carryOld, false); err != nil {
		t.Fatal(err)
	}
}

func (f carryFixture) carry(t *testing.T) (CarriedApproval, bool) {
	t.Helper()
	c, ok, err := f.s.CarriedApproval(t.Context(), f.pr.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	return c, ok
}

func (f carryFixture) task(t *testing.T) Task {
	t.Helper()
	task, err := f.s.Task(t.Context(), f.pr.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (f carryFixture) setStatus(t *testing.T, status string) {
	t.Helper()
	if _, err := f.s.db.ExecContext(t.Context(), "UPDATE tasks SET status=? WHERE id=?", status, f.pr.TaskID); err != nil {
		t.Fatal(err)
	}
}

func TestBaseChangedCarriesMergeApproval(t *testing.T) {
	ctx := t.Context()
	f := newCarry(t, false, true)
	f.baseChanged(t)
	c, ok := f.carry(t)
	if !ok || c.TaskID != f.pr.TaskID || c.ApprovalID != f.approval || c.Head != carryOld || c.Method != "squash" || c.ReplayCommit != "" || !c.ApprovedAt.Equal(f.approvedAt) || c.CreatedAt.IsZero() {
		t.Fatalf("carry %+v, found %v, want approval %d at %v", c, ok, f.approval, f.approvedAt)
	}
	if task := f.task(t); task.Status != "stale_base" || task.Error != BaseChangedCarried {
		t.Fatalf("task %q %q", task.Status, task.Error)
	}
	if _, ok, err := f.s.MergeWait(ctx, f.pr.TaskID); err != nil || ok {
		t.Fatal("merge wait remains", ok, err)
	}
	rows, err := f.s.Approvals(ctx)
	if err != nil || len(rows) != 2 || rows[1].Kind != "approve_merge" || rows[1].Binding != carryOld || rows[1].Login != "owner" || rows[1].Outcome != carryOutcome {
		t.Fatal(rows, err)
	}
}

func TestBaseChangedCarriesNothingWithoutAWait(t *testing.T) {
	for _, tc := range []struct {
		name            string
		external, wait  bool
		audits          int
		outcome, reason string
	}{
		{"external", true, true, 2, "refused: head moved before merge", "PR base changed before merge"},
		{"no wait", false, false, 0, "", "PR base changed before merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCarry(t, tc.external, tc.wait)
			f.baseChanged(t)
			if _, ok := f.carry(t); ok {
				t.Fatal("carried an approval")
			}
			if task := f.task(t); task.Status != "stale_base" || task.Error != tc.reason {
				t.Fatalf("task %q %q", task.Status, task.Error)
			}
			rows, err := f.s.Approvals(t.Context())
			if err != nil || len(rows) != tc.audits || tc.audits > 0 && rows[1].Outcome != tc.outcome {
				t.Fatal(rows, err)
			}
		})
	}
}

func TestCarryDroppedByCloseAndOutsidePush(t *testing.T) {
	for _, tc := range []struct{ action, head string }{{"synchronize", carryOther}, {"closed", carryOld}} {
		t.Run(tc.action, func(t *testing.T) {
			f := newCarry(t, false, true)
			f.baseChanged(t)
			if err := f.s.ApplyPRNotice(t.Context(), "o/r", 7, tc.action, tc.head, false); err != nil {
				t.Fatal(err)
			}
			if _, ok := f.carry(t); ok {
				t.Fatal("carry survived", tc.action)
			}
		})
	}
}

// Frosty's own push of the replay is not a push outside Frosty: its
// synchronize notice leaves the carry for the CI watcher.
func TestCarrySurvivesFrostysOwnPush(t *testing.T) {
	ctx := t.Context()
	f := newCarry(t, false, true)
	f.baseChanged(t)
	if err := f.s.BeginUpdate(ctx, f.pr.TaskID, Replay{Kind: "needs_verification", Old: carryOld, Base: carryNewBase, Commit: carryReplay, SamePatch: true}); err != nil {
		t.Fatal(err)
	}
	task := f.task(t)
	task.Step, task.Candidate = "publish", carryReplay
	if err := f.s.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := f.s.ApplyPRNotice(ctx, "o/r", 7, "synchronize", carryReplay, false); err != nil {
		t.Fatal(err)
	}
	if c, ok := f.carry(t); !ok || c.ReplayCommit != carryReplay {
		t.Fatalf("carry %+v, found %v", c, ok)
	}
}

func TestBeginUpdateKeepsCarryOnlyForSamePatchReplay(t *testing.T) {
	samePatch := Replay{Kind: "needs_verification", Old: carryOld, Base: carryNewBase, Commit: carryReplay, SamePatch: true}
	changedPatch := samePatch
	changedPatch.SamePatch = false
	for _, tc := range []struct {
		name   string
		replay Replay
		status string // the task's status before the update
		head   string // the carry's head, when it differs from carryOld
		keep   bool
	}{
		{"same patch", samePatch, "", "", true},
		{"changed patch", changedPatch, "", "", false},
		{"conflict", Replay{Kind: "conflict", Old: carryOld, Base: carryNewBase, Commit: carryNewBase}, "", "", false},
		{"already included", Replay{Kind: "already_included", Old: carryOld, Base: carryNewBase}, "", "", false},
		{"send back", Replay{Kind: "send_back", Old: carryOld, Commit: carryOld, Feedback: "change"}, "your_review", "", false},
		{"different head", samePatch, "", carryOther, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newCarry(t, false, true)
			f.baseChanged(t)
			if tc.status != "" {
				f.setStatus(t, tc.status)
			}
			if tc.head != "" {
				if _, err := f.s.db.ExecContext(ctx, "UPDATE carried_approvals SET head=? WHERE task_id=?", tc.head, f.pr.TaskID); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.s.BeginUpdate(ctx, f.pr.TaskID, tc.replay); err != nil {
				t.Fatal(err)
			}
			if task := f.task(t); task.Status != "updating" {
				t.Fatal("update did not start", task.Status)
			}
			c, ok := f.carry(t)
			if ok != tc.keep {
				t.Fatalf("carry %+v, found %v, want %v", c, ok, tc.keep)
			}
			if ok && (c.ReplayCommit != carryReplay || c.Head != carryOld || c.ApprovalID != f.approval) {
				t.Fatalf("carry %+v", c)
			}
		})
	}
}

func TestMarkBaseRewrittenDropsCarry(t *testing.T) {
	// stale_base is the status a base change leaves; the rewrite guard skips it.
	for _, status := range []string{"stale_base", "your_review"} {
		t.Run(status, func(t *testing.T) {
			f := newCarry(t, false, true)
			f.baseChanged(t)
			f.setStatus(t, status)
			if err := f.s.MarkBaseRewritten(t.Context(), f.pr, carryBase); err != nil {
				t.Fatal(err)
			}
			if _, ok := f.carry(t); ok {
				t.Fatal("carry survived a rewritten base")
			}
			if task := f.task(t); task.Status != "stale_base" {
				t.Fatal(task.Status)
			}
		})
	}
}

func TestRecordPRDecisionDropsCarry(t *testing.T) {
	ctx := t.Context()
	f := newCarry(t, false, true)
	f.baseChanged(t)
	f.setStatus(t, "your_review")
	if _, err := f.s.db.ExecContext(ctx, "UPDATE pull_requests SET ci_state='passed' WHERE task_id=?", f.pr.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RecordPRDecision(ctx, f.pr, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.carry(t); ok {
		t.Fatal("carry survived a fresh decision")
	}
	if task := f.task(t); task.Status != "approved" {
		t.Fatal(task.Status)
	}
}

// replayed is the carried task after its same-patch replay was published and
// CI passed on carryReplay: back in your_review with the carry set.
func replayed(t *testing.T) (carryFixture, PR, CarriedApproval) {
	t.Helper()
	ctx := t.Context()
	f := newCarry(t, false, true)
	f.baseChanged(t)
	if err := f.s.BeginUpdate(ctx, f.pr.TaskID, Replay{Kind: "needs_verification", Old: carryOld, Base: carryNewBase, Commit: carryReplay, SamePatch: true}); err != nil {
		t.Fatal(err)
	}
	task := f.task(t)
	task.Step, task.Candidate, task.Verdict = "publish", carryReplay, "approve"
	if err := f.s.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := f.s.CompleteUpdate(ctx, PR{TaskID: f.pr.TaskID, Repo: "o/r", Number: 7, HeadSHA: carryReplay, Draft: true}, carryOld); err != nil {
		t.Fatal(err)
	}
	pr, ok, err := f.s.PRByTask(ctx, f.pr.TaskID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	pr.CIState = "passed"
	if err = f.s.RecordCI(ctx, pr, "your_review", "CI passed", nil); err != nil {
		t.Fatal(err)
	}
	if pr, _, err = f.s.PRByTask(ctx, f.pr.TaskID); err != nil {
		t.Fatal(err)
	}
	c, ok := f.carry(t)
	if !ok || c.ReplayCommit != carryReplay {
		t.Fatalf("carry %+v, found %v", c, ok)
	}
	return f, pr, c
}

func carryWait(c CarriedApproval, head string) MergeWait {
	now := time.Now().UTC()
	return MergeWait{ApprovalID: c.ApprovalID, Head: head, BaseSHA: carryNewBase, Method: c.Method, WorkflowSince: now.Truncate(time.Second), StartedAt: now}
}

func TestCarryToMergeWait(t *testing.T) {
	ctx := t.Context()
	f, pr, c := replayed(t)
	wait := carryWait(c, carryReplay)
	if err := f.s.CarryToMergeWait(ctx, pr, c, wait); err != nil {
		t.Fatal(err)
	}
	got, ok, err := f.s.MergeWait(ctx, f.pr.TaskID)
	if err != nil || !ok || got.ApprovalID != f.approval || got.Head != carryReplay || got.BaseSHA != carryNewBase || got.Method != "squash" || !got.StartedAt.Equal(wait.StartedAt) || !got.WorkflowSince.Equal(wait.WorkflowSince) {
		t.Fatalf("merge wait %+v, found %v, err %v", got, ok, err)
	}
	if task := f.task(t); task.Status != "merging" || task.Error != "" {
		t.Fatalf("task %q %q", task.Status, task.Error)
	}
	if p, _, err := f.s.PRByTask(ctx, f.pr.TaskID); err != nil || p.Draft || p.CIState != "pending" || p.CISummary != "Waiting for required merge checks" || p.HeadSHA != carryReplay {
		t.Fatalf("PR %+v, err %v", p, err)
	}
	if _, ok := f.carry(t); ok {
		t.Fatal("carry remains")
	}
	rows, err := f.s.Approvals(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	if a := rows[2]; a.Kind != "approve_merge" || a.Targets != fmt.Sprint(f.pr.TaskID) || a.Login != "owner" || a.Node != "desktop" || a.CredentialID != "credential" ||
		a.Binding != carryReplay || a.Outcome != "carried from 1111111 (same patch); merging" {
		t.Fatalf("audit %+v", a)
	}
}

func TestCarryToMergeWaitRefusesWithoutChanges(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f carryFixture, pr *PR, c CarriedApproval)
	}{
		// The watcher saw another head than the replay.
		{"wrong head", func(t *testing.T, f carryFixture, pr *PR, c CarriedApproval) { pr.HeadSHA = carryOther }},
		// The PR row moved after the watcher read it: the carry delete
		// matches, the guarded PR update does not, and both roll back.
		{"PR moved", func(t *testing.T, f carryFixture, pr *PR, c CarriedApproval) {
			if _, err := f.s.db.ExecContext(t.Context(), "UPDATE pull_requests SET head_sha=? WHERE task_id=?", carryOther, f.pr.TaskID); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing carry", func(t *testing.T, f carryFixture, pr *PR, c CarriedApproval) {
			if err := f.s.DropCarriedApproval(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f, pr, c := replayed(t)
			tc.setup(t, f, &pr, c)
			_, hadCarry := f.carry(t)
			before, _, err := f.s.PRByTask(ctx, f.pr.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.CarryToMergeWait(ctx, pr, c, carryWait(c, pr.HeadSHA)); !errors.Is(err, ErrNotFound) {
				t.Fatal(err)
			}
			if _, ok := f.carry(t); ok != hadCarry {
				t.Fatal("carry changed", ok)
			}
			if _, ok, err := f.s.MergeWait(ctx, f.pr.TaskID); err != nil || ok {
				t.Fatal("merge wait recorded", ok, err)
			}
			if task := f.task(t); task.Status != "your_review" {
				t.Fatal(task.Status)
			}
			if after, _, err := f.s.PRByTask(ctx, f.pr.TaskID); err != nil || after != before {
				t.Fatalf("PR changed: %+v, err %v", after, err)
			}
			if rows, err := f.s.Approvals(ctx); err != nil || len(rows) != 2 {
				t.Fatal(rows, err)
			}
		})
	}
}

// A carry follows its own chain of same-patch replays: when the base moves
// again before the carry is used, the second replay keeps the approval
// (ADR-0026). A failed CI run, or a changed patch, drops it.
func TestBeginUpdateCarriesAlongTheReplayChain(t *testing.T) {
	const (
		chainNext = "6666666666666666666666666666666666666666"
		chainBase = "7777777777777777777777777777777777777777"
	)
	for _, tc := range []struct {
		name      string
		status    string // the task's status when the base moves again
		samePatch bool
		keep      bool
	}{
		{"same patch while CI runs", "ci", true, true},
		{"same patch after CI passed", "your_review", true, true},
		{"same patch after CI failed", "ci_failed", true, false},
		{"changed patch while CI runs", "ci", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newCarry(t, false, true)
			f.baseChanged(t)
			if err := f.s.BeginUpdate(ctx, f.pr.TaskID, Replay{Kind: "needs_verification", Old: carryOld, Base: carryNewBase, Commit: carryReplay, SamePatch: true}); err != nil {
				t.Fatal(err)
			}
			// Frosty publishes the first replay and CI starts on it.
			task := f.task(t)
			task.Step, task.Candidate = "publish", carryReplay
			if err := f.s.UpdateTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			pr := f.pr
			pr.HeadSHA = carryReplay
			if err := f.s.CompleteUpdate(ctx, pr, carryOld); err != nil {
				t.Fatal(err)
			}
			if tc.status != "ci" {
				f.setStatus(t, tc.status)
			}
			if err := f.s.BeginUpdate(ctx, f.pr.TaskID, Replay{Kind: "needs_verification", Old: carryReplay, Base: chainBase, Commit: chainNext, SamePatch: tc.samePatch}); err != nil {
				t.Fatal(err)
			}
			c, ok := f.carry(t)
			if ok != tc.keep {
				t.Fatalf("carry %+v, found %v, want %v", c, ok, tc.keep)
			}
			if ok && (c.ReplayCommit != chainNext || c.Head != carryOld || c.ApprovalID != f.approval) {
				t.Fatalf("carry %+v", c)
			}
		})
	}
}
