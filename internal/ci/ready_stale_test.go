package ci

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

const greenChecks = `{"id":1,"name":"ready-check","status":"completed","conclusion":"success"},{"id":2,"name":"image","status":"completed","conclusion":"success"}`

// passAfterRestart runs one labeler pass with no in-memory state, so the test
// does not depend on how a labeler paces its re-reads.
func passAfterRestart(t *testing.T, f *prtest.Fixture) {
	t.Helper()
	if err := labeler(f).Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func hasReadyLabel(f *prtest.Fixture) bool {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Contains(f.Labels, github.ReadyLabel)
}

// ready-for-human claims that every check at the head is green and nothing is
// pending. A job that is rerun, or a workflow that starts, after Frosty added
// the label breaks that claim without a new head and without a task state
// change, so no other code path takes the label off.
func TestLabelerRemovesWhenChecksGoStaleAtTheSameHead(t *testing.T) {
	for name, reports := range map[string]string{
		"rerun in progress":     greenChecks + `,{"id":3,"name":"image","status":"in_progress"}`,
		"rerun failed":          greenChecks + `,{"id":3,"name":"image","status":"completed","conclusion":"failure"}`,
		"late job pending":      greenChecks + `,{"id":3,"name":"mechanics","status":"queued"}`,
		"required name missing": `{"id":2,"name":"image","status":"completed","conclusion":"success"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := prtest.New(t, "frostyard", false)
			f.Checks = greenChecks
			passAfterRestart(t, f)
			if !hasReadyLabel(f) {
				t.Fatal("setup: a green head did not get the label")
			}

			f.Checks = reports
			passAfterRestart(t, f)

			if hasReadyLabel(f) {
				t.Fatalf("ready-for-human is still on the PR while a gate is not green; writes: %s", f.Operations())
			}
			f.Checks = greenChecks
			passAfterRestart(t, f)
			if f.Operations() != "label,unlabel" || hasReadyLabel(f) {
				t.Fatal("green recovery rewrote the label:", f.Operations())
			}
			// The label is a projection: the task and its recorded CI result,
			// which the approval gate reads, stay as they were.
			task, err := f.Task(t.Context(), f.PR.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			pr, _, err := f.PRByTask(t.Context(), f.PR.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if task.Status != "your_review" || pr.CIState != "passed" || pr.HeadSHA != prtest.Head {
				t.Errorf("label work changed delivery state: %s %s %s", task.Status, pr.CIState, pr.HeadSHA)
			}
		})
	}
}

// Control, green before and after the fix: a label that a person took off
// stays off while the task's state is unchanged, also across a restart.
func TestLabelerLeavesAPersonsRemovalAlone(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Checks = greenChecks
	passAfterRestart(t, f)
	f.Mu.Lock()
	f.Labels = nil
	f.Mu.Unlock()
	reads := f.StatusReads
	for _, checks := range []string{greenChecks, greenChecks + `,{"id":3,"name":"image","status":"in_progress"}`, greenChecks} {
		f.Checks = checks
		passAfterRestart(t, f)
		passAfterRestart(t, f)
	}
	if f.Operations() != "label" || hasReadyLabel(f) || f.StatusReads != reads {
		t.Fatalf("Frosty touched checks or the label after a person's removal; writes: %s", f.Operations())
	}
}

func TestLabelerRejectsLiveHeadDrift(t *testing.T) {
	for _, moveDuringChecks := range []bool{false, true} {
		f := prtest.New(t, "frostyard", false)
		f.Checks = greenChecks
		f.MoveDuringChecks = moveDuringChecks
		if !moveDuringChecks {
			f.Head = prtest.Moved
		}
		passAfterRestart(t, f)
		if f.Operations() != "" {
			t.Fatal("label added to unreconciled head:", f.Operations())
		}
	}
	f := prtest.New(t, "frostyard", false)
	f.Checks = greenChecks
	passAfterRestart(t, f)
	f.Head = prtest.Moved
	passAfterRestart(t, f)
	if f.Operations() != "label,unlabel" {
		t.Fatal("label left on unreconciled head:", f.Operations())
	}
}

func TestLabelerSuppressionEndsAfterExitAndNewHead(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Checks = greenChecks
	passAfterRestart(t, f)
	f.Checks = greenChecks + `,{"id":3,"name":"image","status":"in_progress"}`
	passAfterRestart(t, f)
	ctx := t.Context()
	if err := f.SendBack(ctx, f.PR.TaskID, f.PR.HeadSHA, "change"); err != nil {
		t.Fatal(err)
	}
	passAfterRestart(t, f) // Clears the old claim without another DELETE.
	if f.Operations() != "label,unlabel" || len(readyWork(t, f)) != 0 {
		t.Fatal(f.Operations(), readyWork(t, f))
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	task.Candidate = prtest.Moved
	if err := f.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	p := f.PR
	p.HeadSHA = prtest.Moved
	if err := f.CompleteUpdate(ctx, p, prtest.Head); err != nil {
		t.Fatal(err)
	}
	f.Head, f.Checks = prtest.Moved, greenChecks
	passAfterRestart(t, f) // A new head is not enough before its CI is passed.
	if f.Operations() != "label,unlabel" {
		t.Fatal(f.Operations())
	}
	if err := f.RecordCI(ctx, p, "your_review", "CI passed", nil); err != nil {
		t.Fatal(err)
	}
	passAfterRestart(t, f)
	if f.Operations() != "label,unlabel,label" {
		t.Fatal(f.Operations())
	}
}

func TestLabelerSnosiExactHeadWorkflows(t *testing.T) {
	f := prtest.NewRepo(t, "frostyard", "snosi", false, "your_review")
	const job = `{"id":1,"name":"ready-check","status":"completed","conclusion":"success","app":{"id":14,"slug":"github-actions"},"check_suite":{"id":123}}`
	f.Checks = job
	const required = `{"name":"verify","head_sha":"` + prtest.Head + `","event":"pull_request","status":"completed","conclusion":"success","check_suite_id":123}`
	const late = `,{"name":"image","head_sha":"` + prtest.Head + `","event":"pull_request","status":"queued"}`
	const other = `,{"name":"image","head_sha":"` + prtest.Moved + `","event":"pull_request","status":"in_progress"},` +
		`{"name":"image","head_sha":"` + prtest.Head + `","event":"push","status":"completed","conclusion":"failure"}`
	f.Workflows = required + late
	passAfterRestart(t, f)
	if f.Operations() != "" {
		t.Fatal("queued workflow without jobs did not block the add:", f.Operations())
	}
	f.Workflows = required + other
	f.Checks = `{"name":"optional","status":"completed","conclusion":"success"}`
	passAfterRestart(t, f)
	if f.Operations() != "" {
		t.Fatal("a green workflow covered a missing required check name:", f.Operations())
	}
	f.Checks = job
	passAfterRestart(t, f)
	if f.Operations() != "label" {
		t.Fatal("an unrelated run blocked the add:", f.Operations())
	}
	f.Workflows = required + other + late
	passAfterRestart(t, f)
	if f.Operations() != "label,unlabel" {
		t.Fatal("a late exact-head workflow did not withdraw the label:", f.Operations())
	}
}

func TestLabelerUnknownProbesArePaced(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Checks = greenChecks
	passAfterRestart(t, f)
	l := labeler(f)
	now := time.Unix(100, 0)
	l.Now = func() time.Time { return now }
	sync := func(after time.Duration, failed bool, ops string) {
		t.Helper()
		now = now.Add(after)
		err := l.Sync(t.Context())
		if (err != nil) != failed || f.Operations() != ops {
			t.Fatalf("after %s: error %v, operations %q; want failed=%v %q", after, err, f.Operations(), failed, ops)
		}
	}
	sync(0, false, "label")
	reads := f.PullReads
	f.StatusError = true
	sync(readyRecheck-time.Minute, false, "label")
	if f.PullReads != reads {
		t.Fatal("checked again before the recheck interval")
	}
	sync(time.Minute, true, "label") // one transient error never removes
	f.StatusError = false
	sync(readyRecheck, false, "label") // a green read resets the streak
	f.PullStatus = http.StatusServiceUnavailable
	sync(readyRecheck, true, "label")
	sync(readyRecheck, true, "label") // no blind delete if PR is unreadable
	f.PullStatus, f.StatusError = 0, true
	sync(readyRecheck, true, "label,unlabel")
	f.StatusError = false
	sync(readyRecheck, false, "label,unlabel")
}

func TestLabelerDoesNotProbeDuringMerge(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Checks = greenChecks
	passAfterRestart(t, f)
	ctx := t.Context()
	id, err := f.StartApproval(ctx, store.Approval{Kind: "approve_merge", Targets: "[]", Binding: prtest.Head, Node: "n", Login: "owner", CredentialID: "test"})
	if err != nil {
		t.Fatal(err)
	}
	pending := f.PR
	pending.CIState, pending.Draft = "pending", false
	now := time.Unix(200, 0)
	if err := f.RecordPRDecision(ctx, pending, &store.MergeWait{ApprovalID: id, Head: pending.HeadSHA, BaseSHA: prtest.Moved, Method: "squash", StartedAt: now, WorkflowSince: now}); err != nil {
		t.Fatal(err)
	}
	f.Checks = `{"name":"ready-check","status":"in_progress"}`
	reads := f.PullReads
	passAfterRestart(t, f)
	if f.Operations() != "label" || f.PullReads != reads {
		t.Fatal("labeler interfered with merge wait:", f.Operations(), f.PullReads-reads)
	}
}

func TestLabelerRetriesFailedWithdrawalWhenStillNotGreen(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Checks = greenChecks
	passAfterRestart(t, f)
	f.Checks = greenChecks + `,{"id":3,"name":"image","status":"in_progress"}`
	f.LabelStatus = http.StatusServiceUnavailable
	if err := labeler(f).Sync(t.Context()); err == nil || !hasReadyLabel(f) {
		t.Fatal("withdrawal failure not reported or label already gone", err)
	}
	f.LabelStatus = 0
	passAfterRestart(t, f)
	passAfterRestart(t, f)
	if f.Operations() != "label,unlabel" {
		t.Fatal("the stale label was not removed exactly once:", f.Operations())
	}
}

func TestLabelerAmbiguousAddDoesNotRearmOnRestart(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Checks = greenChecks
	f.LabelStatus = http.StatusBadGateway
	if err := labeler(f).Sync(t.Context()); err == nil {
		t.Fatal("ambiguous add failure not reported")
	}
	f.LabelStatus = 0
	passAfterRestart(t, f)
	if f.Operations() != "" {
		t.Fatal("ambiguous write was retried:", f.Operations())
	}
	ctx := t.Context()
	if err := f.SendBack(ctx, f.PR.TaskID, f.PR.HeadSHA, "change"); err != nil {
		t.Fatal(err)
	}
	if err := f.SetReadyLabel(ctx, f.PR.TaskID, false); err != nil {
		t.Fatal(err)
	}
	passAfterRestart(t, f)                 // The label is still absent after the ready period ends.
	f.Labels = []string{github.ReadyLabel} // The ambiguous write finally lands.
	passAfterRestart(t, f)
	if hasReadyLabel(f) || f.Operations() != "unlabel" || len(readyWork(t, f)) != 0 {
		t.Fatal("the absent read lost the cleanup claim:", f.Operations(), readyWork(t, f))
	}
}
