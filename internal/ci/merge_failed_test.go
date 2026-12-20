package ci

import (
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func prSummary(t *testing.T, s *store.Store, id int64) store.PR {
	t.Helper()
	p, ok, err := s.PRByTask(t.Context(), id)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	return p
}

func TestMergeWaitEndsWhenRequiredCheckRunFails(t *testing.T) {
	f, w, task := mergingTask(t)
	f.Mu.Lock()
	f.Checks = `{"name":"ready-check","status":"completed","conclusion":"failure"}`
	f.BlockStatus = true
	f.Mu.Unlock()
	if done, err := w.checkMerge(t.Context(), task); err != nil || !done {
		t.Fatal(done, err)
	}
	got, err := f.Task(t.Context(), task.ID)
	if err != nil || got.Status != "ci_failed" || got.Error != "CI did not pass: ready-check" {
		t.Fatalf("%q %q %v", got.Status, got.Error, err)
	}
	if _, ok, err := f.MergeWait(t.Context(), task.ID); err != nil || ok {
		t.Fatal("wait remains", ok, err)
	}
	if f.StatusReads != 0 || f.Operations() != "" {
		t.Fatal("read statuses or merged:", f.StatusReads, f.Operations())
	}
}

func TestMergeWaitEndsWhenRequiredStatusFails(t *testing.T) {
	f, w, task := mergingTask(t)
	f.Mu.Lock()
	f.Checks = `{"name":"other","status":"completed","conclusion":"success"}`
	f.Statuses = `{"context":"ready-check","state":"failure"}`
	f.Mu.Unlock()
	if done, err := w.checkMerge(t.Context(), task); err != nil || !done {
		t.Fatal(done, err)
	}
	got, err := f.Task(t.Context(), task.ID)
	if err != nil || got.Status != "ci_failed" || got.Error != "CI did not pass: ready-check" {
		t.Fatalf("%q %q %v", got.Status, got.Error, err)
	}
	if f.Operations() != "" {
		t.Fatal("merged")
	}
}

func TestMergeWaitIgnoresUnrelatedFailingStatus(t *testing.T) {
	f, w, task := mergingTask(t)
	f.Mu.Lock()
	f.Checks = `{"name":"ready-check","status":"in_progress"}`
	f.Statuses = `{"context":"x","state":"failure"}`
	f.Mu.Unlock()
	if done, err := w.checkMerge(t.Context(), task); err != nil || done {
		t.Fatal(done, err)
	}
	checkWaiting(t, f)
}

func TestMergeWaitKeepsWaitingWhenStatusesUnreadable(t *testing.T) {
	f, w, task := mergingTask(t)
	f.Mu.Lock()
	f.Checks = `{"name":"ready-check","status":"in_progress"}`
	f.StatusError = true
	f.Mu.Unlock()
	if done, err := w.checkMerge(t.Context(), task); err == nil || done {
		t.Fatal(done, err)
	}
	checkWaiting(t, f)
}

func TestMergeWaitIgnoresFailedOptionalCheckWithoutRequirements(t *testing.T) {
	f, w, task := mergingTask(t)
	f.Mu.Lock()
	f.NoRequired = true
	f.Checks = `{"name":"optional","status":"completed","conclusion":"failure"}`
	f.Mu.Unlock()
	if done, err := w.checkMerge(t.Context(), task); err != nil || done {
		t.Fatal(done, err)
	}
	checkWaiting(t, f)
}

func TestMergeWaitShowsWhyRequiredChecksAreUnreadable(t *testing.T) {
	f, w, task := mergingTask(t)
	const base = "Waiting for required merge checks"
	set := func(status int) {
		f.Mu.Lock()
		f.ProtectionStatus = status
		f.Mu.Unlock()
	}
	set(403)
	if done, err := w.checkMerge(t.Context(), task); err != nil || done {
		t.Fatal(done, err)
	}
	if s := prSummary(t, f.Store, task.ID).CISummary; !strings.HasPrefix(s, base+": ") || !strings.Contains(s, "403") {
		t.Fatal(s)
	}
	checkWaiting(t, f)
	set(500)
	if done, err := w.checkMerge(t.Context(), task); err == nil || done {
		t.Fatal(done, err)
	}
	p := prSummary(t, f.Store, task.ID)
	if p.CISummary != base+": could not read the required checks (GitHub API error 500)" || strings.Contains(p.CISummary, "secret-body") || p.CIState == "failed" {
		t.Fatal(p.CISummary, p.CIState)
	}
	checkWaiting(t, f)
	set(0)
	f.Mu.Lock()
	f.Checks = `{"name":"ready-check","status":"in_progress"}`
	f.Mu.Unlock()
	if done, err := w.checkMerge(t.Context(), task); err != nil || done {
		t.Fatal(done, err)
	}
	if s := prSummary(t, f.Store, task.ID).CISummary; s != base {
		t.Fatal(s)
	}
}

func TestMergeWaitSummaryNeedsActiveWait(t *testing.T) {
	f, _, task := mergingTask(t)
	m, _, err := f.MergeWait(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	p := prSummary(t, f.Store, task.ID)
	other := p
	other.HeadSHA = "other"
	if err := f.SetMergeWaitSummary(t.Context(), other, m.ApprovalID, "x"); err != nil {
		t.Fatal(err)
	}
	if s := prSummary(t, f.Store, task.ID).CISummary; s == "x" {
		t.Fatal("wrote for another head")
	}
	if err := f.EndMergeWait(t.Context(), p, m.ApprovalID, "boom"); err != nil {
		t.Fatal(err)
	}
	if err := f.SetMergeWaitSummary(t.Context(), p, m.ApprovalID, "late"); err != nil {
		t.Fatal(err)
	}
	if s := prSummary(t, f.Store, task.ID).CISummary; s != "boom" {
		t.Fatal(s)
	}
}

func TestFailedNonRequiredWorkflowKeepsWaiting(t *testing.T) {
	f, w, task := mergingTask(t)
	m, _, _ := f.MergeWait(t.Context(), task.ID)
	f.Mu.Lock()
	f.Workflows = `{"created_at":"` + m.WorkflowSince.Add(1e9).Format("2006-01-02T15:04:05Z07:00") + `","status":"completed","conclusion":"failure"}`
	f.Mu.Unlock()
	if done, err := w.checkMerge(t.Context(), task); err != nil || done {
		t.Fatal(done, err)
	}
	checkWaiting(t, f)
}
