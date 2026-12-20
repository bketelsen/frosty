package ci

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

// carryOld is the head the owner approved to merge before the base moved.
const carryOld = "dddddddddddddddddddddddddddddddddddddddd"

// carriedReplay is a task whose owner approved a merge at carryOld until the
// base moved, which carried the approval (ADR-0024). The refresh replayed
// carryOld as replay, and Frosty published prtest.Head as a draft, now in CI
// with green checks. replay is prtest.Head unless a correction followed it.
func carriedReplay(t *testing.T, linked bool, replay string) (*prtest.Fixture, *Watcher, int64) {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f := prtest.NewWithStatus(t, "frostyard", linked, "running")
	id := f.PR.TaskID
	task, err := f.Task(ctx, id)
	must(err)
	task.Status, task.Candidate, task.Verdict = "your_review", carryOld, "approve"
	must(f.UpdateTask(ctx, task))
	p := f.PR
	p.HeadSHA = carryOld
	must(f.SavePR(ctx, p))
	approval, err := f.StartApproval(ctx, store.Approval{Kind: "approve_merge", Targets: fmt.Sprint(id), Binding: carryOld, Login: "owner", Node: "desktop", CredentialID: "credential"})
	must(err)
	p.Draft = false
	now := time.Now()
	must(f.RecordPRDecision(ctx, p, &store.MergeWait{ApprovalID: approval, Head: carryOld, BaseSHA: prtest.MergeBase, Method: "squash", WorkflowSince: now.Truncate(time.Second), StartedAt: now}))
	must(f.ApplyPRNotice(ctx, p.Repo, p.Number, "base_changed", carryOld, false))
	must(f.BeginUpdate(ctx, id, store.Replay{Kind: "needs_verification", Old: carryOld, Base: prtest.Moved, Commit: replay, SamePatch: true}))
	task, err = f.Task(ctx, id)
	must(err)
	task.Step, task.Candidate, task.Verdict = "publish", prtest.Head, "approve"
	must(f.UpdateTask(ctx, task))
	must(f.CompleteUpdate(ctx, store.PR{TaskID: id, Repo: p.Repo, Number: p.Number, HeadSHA: prtest.Head, Draft: true}, carryOld))
	f.Mu.Lock()
	f.Green = true
	f.Mu.Unlock()
	at := now.Add(2 * time.Minute)
	return f, &Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users, Now: func() time.Time { return at }}, approval
}

// checkNotCarried asserts the task waits in Your review as it would without a
// carry: no GitHub write, no merge wait and no carry left.
func checkNotCarried(t *testing.T, f *prtest.Fixture) {
	t.Helper()
	ctx := t.Context()
	if f.Operations() != "" {
		t.Fatal("wrote to GitHub:", f.Operations())
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil || task.Status != "your_review" {
		t.Fatal(task.Status, err)
	}
	if _, ok, err := f.MergeWait(ctx, f.PR.TaskID); err != nil || ok {
		t.Fatal("merge wait recorded", ok, err)
	}
	if c, ok, err := f.CarriedApproval(ctx, f.PR.TaskID); err != nil || ok {
		t.Fatalf("carry left %+v, err %v", c, err)
	}
}

func TestCarriedApprovalMergesSamePatchReplay(t *testing.T) {
	f, w, approval := carriedReplay(t, true, prtest.Head)
	// The scheduler cancels a poll's context once its task leaves ci, as
	// the your_review write does. Hold the carry's PR read until then.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	changes, unsubscribe := f.Changes()
	defer unsubscribe()
	go func() {
		select {
		case <-changes:
			cancel()
		case <-ctx.Done():
		}
	}()
	f.Mu.Lock()
	f.OnPull = func(reads int) {
		if reads == 2 {
			<-ctx.Done()
		}
	}
	f.Mu.Unlock()
	if done, err := w.Check(ctx, f.PR.TaskID); err != nil || !done {
		t.Fatal(done, err)
	}
	if f.Operations() != "approve,ready" {
		t.Fatal("GitHub writes:", f.Operations())
	}
	check := t.Context()
	task, err := f.Task(check, f.PR.TaskID)
	if err != nil || task.Status != "merging" {
		t.Fatal(task.Status, err)
	}
	m, ok, err := f.MergeWait(check, f.PR.TaskID)
	if err != nil || !ok || m.ApprovalID != approval || m.Head != prtest.Head || m.BaseSHA != prtest.Moved || m.Method != "squash" || !m.StartedAt.Equal(w.now()) {
		t.Fatalf("merge wait %+v, found %v, err %v", m, ok, err)
	}
	if _, ok, err := f.CarriedApproval(check, f.PR.TaskID); err != nil || ok {
		t.Fatal("carry left", ok, err)
	}
	rows, err := f.Approvals(check)
	if err != nil || len(rows) != 3 || rows[2].Binding != prtest.Head || rows[2].Login != "owner" || rows[2].Outcome != "carried from ddddddd (same patch); merging" {
		t.Fatal(rows, err)
	}
}

func TestCarriedApprovalExpires(t *testing.T) {
	ctx := t.Context()
	f, w, _ := carriedReplay(t, true, prtest.Head)
	rows, err := f.Approvals(ctx)
	if err != nil || len(rows) == 0 {
		t.Fatal(rows, err)
	}
	approvedAt := rows[0].At
	// Move to Your review without the watcher's own hook, then run it with
	// a clock past the window.
	pr, _, err := f.PRByTask(ctx, f.PR.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	pr.CIState = "passed"
	if err = f.RecordCI(ctx, pr, "your_review", "CI passed", nil); err != nil {
		t.Fatal(err)
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	w.Now = func() time.Time { return approvedAt.Add(CarryWindow + time.Second) }
	if err = w.carryApproval(ctx, task, pr); err != nil {
		t.Fatal(err)
	}
	checkNotCarried(t, f)
}

func TestCarriedApprovalRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		linked bool
		replay string
	}{
		// A correction followed the replay, so the head isn't its commit.
		{"head mismatch", true, "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"},
		{"unlinked user", false, prtest.Head},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, w, _ := carriedReplay(t, tc.linked, tc.replay)
			if done, err := w.Check(t.Context(), f.PR.TaskID); err != nil || !done {
				t.Fatal(done, err)
			}
			checkNotCarried(t, f)
		})
	}
}
