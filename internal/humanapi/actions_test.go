package humanapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/ci"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/passkey"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
	"github.com/bketelsen/frosty/internal/testutil/softauth"
)

var brian = Approver{"owner", "desktop", "credential"}

func actions(f *prtest.Fixture) *API {
	h := New(f.Store, nil)
	h.WithGitHub(f.Client, f.Users, "bketelsen")
	return h
}
func TestApprovePRRefusesMovedHead(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", true)
	s, err := passkey.New(f.Store, "dashboard.test", "https://dashboard.test", "owner")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err = s.SetupCode(ctx, &out); err != nil {
		t.Fatal(err)
	}
	k := softauth.New(t)
	o, id, err := s.BeginRegistration(ctx, strings.Fields(out.String())[3])
	if err != nil {
		t.Fatal(err)
	}
	if err = s.FinishRegistration(ctx, id, "key", httptest.NewRequest("POST", "/", bytes.NewReader(k.Response(t, o, true)))); err != nil {
		t.Fatal(err)
	}
	o, id, err = s.BeginAction(ctx, passkey.Action{Kind: "approve_pr", Targets: []string{"1"}, Binding: prtest.Head})
	if err != nil {
		t.Fatal(err)
	}
	assertion := k.Response(t, o, false)
	f.Head = prtest.Moved
	a, c, err := s.FinishAction(ctx, id, httptest.NewRequest("POST", "/", bytes.NewReader(assertion)))
	if err != nil {
		t.Fatal(err)
	}
	by := brian
	by.CredentialID = c.ID
	if err = actions(f).ApprovePR(ctx, f.PR.TaskID, a.Binding, by); !errors.Is(err, ErrHeadMoved) || f.Operations() != "" {
		t.Fatal(err)
	}
	rows, err := f.Approvals(ctx)
	if err != nil || len(rows) != 1 || rows[0].Outcome != "refused: head moved" || rows[0].Binding != prtest.Head || rows[0].CredentialID != c.ID {
		t.Fatal(rows, err)
	}
}
func TestApprovePRUsesRepoAppUserToken(t *testing.T) {
	for _, owner := range []string{"frostyard", "bketelsen"} {
		f := prtest.New(t, owner, true)
		if err := actions(f).ApprovePR(t.Context(), f.PR.TaskID, prtest.Head, brian); err != nil || f.Operations() != "approve" {
			t.Fatal(owner, err)
		}
		checkStatus(t, f, "approved")
	}
}
func checkStatus(t *testing.T, f *prtest.Fixture, want string) {
	t.Helper()
	task, err := f.Task(t.Context(), f.PR.TaskID)
	if err != nil || task.Status != want {
		t.Fatal(task.Status, want, err)
	}
}
func TestApproveAndMergeHappyPath(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", true)
	f.Method = "REBASE"
	if err := f.SaveTarget(ctx, store.Target{Repo: f.PR.Repo, MergeMethod: "rebase"}); err != nil {
		t.Fatal(err)
	}
	if err := actions(f).ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, brian); err != nil || f.Operations() != "approve,ready" {
		t.Fatal(f.Operations(), err)
	}
	checkStatus(t, f, "merging")
	w, _ := mergeWatcher(t, f)
	f.Mu.Lock()
	f.Green = true
	f.Mu.Unlock()
	pollMerge(t, w, f, "approve,ready,merge")
	checkStatus(t, f, "merged")
	if f.MergeMessage != nil {
		t.Fatal("rebase merge sent a commit message", f.MergeMessage)
	}
}

// GitHub's default squash message adds Co-authored-by for every commit author
// other than the merger, including Frosty's own App bot.
func TestSquashMergeUsesApprovedTitle(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", true)
	if err := actions(f).ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	w, _ := mergeWatcher(t, f)
	f.Mu.Lock()
	f.Green = true
	f.Mu.Unlock()
	pollMerge(t, w, f, "approve,ready,merge")
	if want := map[string]string{"headline": "feat: sled (#42)", "body": ""}; !maps.Equal(f.MergeMessage, want) {
		t.Fatalf("merge message %q, want %q", f.MergeMessage, want)
	}
}
func mergeWatcher(t *testing.T, f *prtest.Fixture) (*ci.Watcher, store.MergeWait) {
	t.Helper()
	m, ok, err := f.MergeWait(t.Context(), f.PR.TaskID)
	if err != nil || !ok || m.Head != prtest.Head || strings.ToUpper(m.Method) != f.Method || m.StartedAt.IsZero() {
		t.Fatal("missing bound wait", m, err)
	}
	w := &ci.Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users, Now: func() time.Time { return m.StartedAt.Add(time.Minute) }}
	return w, m
}

func pollMerge(t *testing.T, w *ci.Watcher, f *prtest.Fixture, want string) {
	t.Helper()
	if _, err := w.Check(t.Context(), f.PR.TaskID); err != nil || f.Operations() != want {
		t.Fatalf("writes %q, want %q, error %v", f.Operations(), want, err)
	}
}

func TestApproveAndMergeWaitsForChecks(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprint(auto), func(t *testing.T) {
			ctx := t.Context()
			f := prtest.New(t, "frostyard", true)
			f.Blocked, f.Auto = true, auto
			if err := actions(f).ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, brian); err != nil {
				t.Fatal(err)
			}
			checkStatus(t, f, "merging")
			pending, err := f.PendingCI(ctx)
			if err != nil || len(pending) != 1 {
				t.Fatal("watcher scheduling", err)
			}
			w, m := mergeWatcher(t, f)
			f.Mu.Lock()
			f.Green = true
			f.Mu.Unlock()
			w.Now = func() time.Time { return m.StartedAt.Add(time.Minute - time.Nanosecond) }
			pollMerge(t, w, f, "approve,ready")
			w.Now = func() time.Time { return m.StartedAt.Add(time.Minute) }
			before := m.StartedAt.Add(-time.Hour).Format(time.RFC3339Nano)
			after := m.StartedAt.Add(time.Second).Format(time.RFC3339Nano)
			runs := func(status, conclusion string) {
				f.Mu.Lock()
				defer f.Mu.Unlock()
				f.Workflows = fmt.Sprintf(`{"created_at":%q,"status":"completed","conclusion":"failure"},{"created_at":%q,"status":%q,"conclusion":%q}`, before, after, status, conclusion)
			}
			runs("in_progress", "")
			pollMerge(t, w, f, "approve,ready")
			runs("completed", "success")
			pollMerge(t, w, f, "approve,ready,merge")
			pollMerge(t, w, f, "approve,ready,merge")
			checkStatus(t, f, "merged")
		})
	}
}

func TestSkippedDraftJobRerunsAfterReady(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.Green = true
	if err := actions(f).ApproveAndMerge(t.Context(), f.PR.TaskID, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	w, m := mergeWatcher(t, f)
	// The draft job reported success. Its new run has not registered a check yet.
	f.Mu.Lock()
	f.Workflows = fmt.Sprintf(`{"created_at":%q,"status":"queued"}`, m.StartedAt.Format(time.RFC3339Nano))
	f.Mu.Unlock()
	pollMerge(t, w, f, "approve,ready")
	f.Mu.Lock()
	f.Workflows = fmt.Sprintf(`{"created_at":%q,"status":"completed","conclusion":"neutral"}`, m.StartedAt.Format(time.RFC3339Nano))
	f.Checks = `{"id":3,"name":"ready-check","status":"in_progress"},{"id":1,"name":"ready-check","status":"completed","conclusion":"success"}`
	f.Mu.Unlock()
	pollMerge(t, w, f, "approve,ready")
	f.Mu.Lock()
	f.Checks = `{"id":3,"name":"ready-check","status":"completed","conclusion":"success"},{"id":2,"name":"ready-check","status":"completed","conclusion":"failure"},{"id":4,"name":"ready-check","app":{"id":1},"status":"in_progress"}`
	f.Statuses = `{"context":"ready-check","state":"pending"}`
	f.Mu.Unlock()
	pollMerge(t, w, f, "approve,ready")
	f.Mu.Lock()
	f.Statuses = ""
	f.Mu.Unlock()
	pollMerge(t, w, f, "approve,ready,merge")
}

func TestMergeWatcherDeadlineAndMovedHead(t *testing.T) {
	for _, moved := range []bool{false, true} {
		f := prtest.New(t, "frostyard", true)
		f.Blocked = true
		if err := actions(f).ApproveAndMerge(t.Context(), f.PR.TaskID, prtest.Head, brian); err != nil {
			t.Fatal(err)
		}
		w := ci.Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users}
		f.Mu.Lock()
		f.Green = true
		if moved {
			f.Head = prtest.Moved
		} else {
			w.Timeout = time.Nanosecond
		}
		f.Mu.Unlock()
		if _, err := w.Check(t.Context(), f.PR.TaskID); err != nil {
			t.Fatal(err)
		}
		if f.Operations() != "approve,ready" {
			t.Fatal("late merge")
		}
		if !moved {
			checkStatus(t, f, "ci_failed")
		}
	}
}
func TestApproveSkipsWhenAlreadyApprovedAtHead(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.Review = `{"user":{"login":"bketelsen"},"state":"APPROVED","commit_id":"` + prtest.Head + `"}`
	if err := actions(f).ApproveAndMerge(t.Context(), f.PR.TaskID, prtest.Head, brian); err != nil || f.Operations() != "ready" {
		t.Fatal(f.Operations(), err)
	}
}
func TestHeadMovedAfterReady(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.MoveOnReady = true
	if err := actions(f).ApproveAndMerge(t.Context(), f.PR.TaskID, prtest.Head, brian); !errors.Is(err, ErrHeadMoved) || f.Operations() != "approve,ready" {
		t.Fatal(f.Operations(), err)
	}
	checkPostedAudit(t, f, "ready")
}
func TestEveryDecisionAudited(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", true)
	h := actions(f)
	b, err := f.CreateBatch(ctx, "digest", []store.Task{{Repo: f.PR.Repo}})
	if err != nil {
		t.Fatal(err)
	}
	none := brian
	none.CredentialID = ""
	if h.ApproveBatch(ctx, b.ID, b.Digest, none) == nil || h.DenyBatch(ctx, b.ID, none) != nil || h.ApprovePR(ctx, 999, prtest.Head, brian) == nil || h.ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, none) == nil {
		t.Fatal("decision")
	}
	f.Closed = true
	if h.ApprovePR(ctx, f.PR.TaskID, prtest.Head, brian) == nil || f.Operations() != "" {
		t.Fatal("approved closed PR")
	}
	rows, err := f.Approvals(ctx)
	if err != nil || len(rows) != 5 {
		t.Fatal(rows, err)
	}
	for i, row := range rows {
		if row.Login != brian.Login || row.Node != brian.Node || row.Kind == "" || row.At.IsZero() || row.Targets == "" || row.Binding == "" || i == 1 && row.Outcome != "done" || i != 1 && !strings.HasPrefix(row.Outcome, "refused: ") {
			t.Fatal(row)
		}
	}
}
func TestUserNotLinkedIsClearError(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	err := actions(f).ApprovePR(t.Context(), f.PR.TaskID, prtest.Head, brian)
	if err == nil || err.Error() != "Link your GitHub account for frostyard in Settings" || f.Operations() != "" {
		t.Fatal(err)
	}
}

func TestExpiredLinkIsClearError(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	past := time.Date(2000, time.January, 2, 3, 4, 5, 0, time.UTC)
	if err := f.SaveGitHubUserToken(t.Context(), store.GitHubUserToken{
		App: "frostyard", Login: "bketelsen", Refresh: "fixture-refresh", RefreshExpiresAt: past, UpdatedAt: past,
	}); err != nil {
		t.Fatal(err)
	}
	err := actions(f).ApprovePR(t.Context(), f.PR.TaskID, prtest.Head, brian)
	if err == nil || err.Error() != "Link your GitHub account for frostyard in Settings" || f.Operations() != "" {
		t.Fatal(err)
	}
}

func TestWatcherRechecksAuthorizationAfterChecks(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.Blocked = true
	if err := actions(f).ApproveAndMerge(t.Context(), f.PR.TaskID, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	f.Mu.Lock()
	f.Green = true
	f.MoveDuringChecks = true
	f.Mu.Unlock()
	w, _ := mergeWatcher(t, f)
	if _, err := w.Check(t.Context(), f.PR.TaskID); err != nil {
		t.Fatal(err)
	}
	if f.Operations() != "approve,ready" {
		t.Fatal("attempted merge after synchronize")
	}
}

func TestMergeWatcherPersistsBoundMethodAndPendingCI(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.Blocked = true
	ctx := t.Context()
	if err := actions(f).ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	if err := f.SaveTarget(ctx, store.Target{Repo: f.PR.Repo, MergeMethod: "rebase"}); err != nil {
		t.Fatal(err)
	}
	p, _, err := f.PRByTask(ctx, f.PR.TaskID)
	if err != nil || p.CIState != "pending" {
		t.Fatal("stale CI", p.CIState, err)
	}
	f.Mu.Lock()
	f.Green = true
	f.Mu.Unlock()
	w, _ := mergeWatcher(t, f)
	if _, err = w.Check(ctx, f.PR.TaskID); err != nil {
		t.Fatal(err)
	}
	p, _, err = f.PRByTask(ctx, f.PR.TaskID)
	if err != nil || p.CIState != "passed" || f.Operations() != "approve,ready,merge" {
		t.Fatal("missing merge", err)
	}
}

func checkPostedAudit(t *testing.T, f *prtest.Fixture, step string) {
	t.Helper()
	rows, err := f.Approvals(t.Context())
	if err != nil || len(rows) != 1 || rows[0].Outcome != "error: head moved after "+step+" was posted on GitHub" {
		t.Fatal(rows, err)
	}
}

func TestHeadMovedAfterApprove(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.MoveOnApprove = true
	if err := actions(f).ApprovePR(t.Context(), f.PR.TaskID, prtest.Head, brian); !errors.Is(err, ErrHeadMoved) || f.Operations() != "approve" {
		t.Fatal(err, f.Operations())
	}
	checkPostedAudit(t, f, "approve")
}

func TestPRApprovalRequiresReviewAndPassedCI(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct{ status, state string }{
		{"your_review", "pending"}, {"approved", "failed"}, {"error", "passed"}, {"ci", "passed"}, {"ci_failed", "passed"}, {"merging", "passed"}, {"stale_base", "passed"}, {"error", "HeadChanged"},
	} {
		t.Run(tc.status+"-"+tc.state, func(t *testing.T) {
			f := prtest.NewWithStatus(t, "frostyard", true, tc.status)
			p := f.PR
			if tc.state == "HeadChanged" {
				if err := f.ApplyPRNotice(ctx, p.Repo, p.Number, "synchronize", prtest.Moved, false); err != nil {
					t.Fatal(err)
				}
				p.HeadSHA = prtest.Moved
				f.Head = prtest.Moved
			} else {
				p.CIState = tc.state
			}
			if err := f.SavePR(ctx, p); err != nil {
				t.Fatal(err)
			}
			h := actions(f)
			if h.ApprovePR(ctx, p.TaskID, p.HeadSHA, brian) == nil || h.ApproveAndMerge(ctx, p.TaskID, p.HeadSHA, brian) == nil || f.Operations() != "" {
				t.Fatal("ineligible approval", f.Operations())
			}
			rows, err := f.Approvals(ctx)
			if err != nil || len(rows) != 2 || !strings.HasPrefix(rows[0].Outcome, "refused: ") || !strings.HasPrefix(rows[1].Outcome, "refused: ") {
				t.Fatal(rows, err)
			}
		})
	}
}

func TestMergeWaitInvalidatedByPushOrBaseChange(t *testing.T) {
	ctx := t.Context()
	for _, change := range []string{"synchronize", "polled push", "base ref", "base SHA", "base_changed"} {
		t.Run(change, func(t *testing.T) {
			f := prtest.New(t, "frostyard", true)
			f.Blocked = true
			if err := actions(f).ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, brian); err != nil {
				t.Fatal(err)
			}
			w, _ := mergeWatcher(t, f)
			f.Mu.Lock()
			f.Green = true
			want := "stale_base"
			switch change {
			case "synchronize", "polled push":
				f.Head = prtest.Moved
				want = "error"
			case "base ref":
				f.BaseRef = "other"
			case "base SHA":
				f.Base = prtest.MergeBase
			}
			f.Mu.Unlock()
			if change == "synchronize" || change == "base_changed" {
				if err := f.ApplyPRNotice(ctx, f.PR.Repo, 42, change, prtest.Moved, false); err != nil {
					t.Fatal(err)
				}
				checkStatus(t, f, want)
			}
			if _, err := w.Check(ctx, f.PR.TaskID); err != nil {
				t.Fatal(err)
			}
			// A moved base carries the approval to a same-patch replay (ADR-0024).
			outcome := "carried: base moved before merge; waiting for a same-patch replay"
			if want == "error" {
				outcome = "refused: head moved before merge"
			}
			rows, err := f.Approvals(ctx)
			if err != nil || len(rows) != 2 || rows[1].Binding != prtest.Head || rows[1].Kind != "approve_merge" || rows[1].Login != brian.Login || rows[1].Outcome != outcome {
				t.Error(rows, err)
			}
			checkStatus(t, f, want)
			if _, ok, err := f.MergeWait(ctx, f.PR.TaskID); err != nil || ok || f.Operations() != "approve,ready" {
				t.Fatal("unsafe merge", f.Operations(), ok, err)
			}
		})
	}
}

func TestMergeWatcherReconcilesMissedClose(t *testing.T) {
	for _, merged := range []bool{true, false} {
		f := prtest.New(t, "frostyard", true)
		if err := actions(f).ApproveAndMerge(t.Context(), f.PR.TaskID, prtest.Head, brian); err != nil {
			t.Fatal(err)
		}
		f.Mu.Lock()
		f.Closed, f.Merged = true, merged
		f.Mu.Unlock()
		w := &ci.Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users}
		if _, err := w.Check(t.Context(), f.PR.TaskID); err != nil {
			t.Fatal(err)
		}
		if merged {
			checkStatus(t, f, "merged")
		} else {
			checkStatus(t, f, "closed")
		}
		if _, ok, err := f.MergeWait(t.Context(), f.PR.TaskID); err != nil || ok || f.Operations() != "approve,ready" {
			t.Fatal(ok, err, f.Operations())
		}
	}
}

func TestFailedReadyWorkflowTimesOut(t *testing.T) {
	for _, timeout := range []time.Duration{time.Hour, 3 * time.Minute} {
		f := prtest.New(t, "frostyard", true)
		f.Blocked = true
		ctx := t.Context()
		if err := actions(f).ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, brian); err != nil {
			t.Fatal(err)
		}
		w, m := mergeWatcher(t, f)
		w.Timeout = timeout
		f.Mu.Lock()
		f.Green = true
		f.Workflows = fmt.Sprintf(`{"created_at":%q,"status":"completed","conclusion":"failure"}`, m.StartedAt.Format(time.RFC3339))
		f.Mu.Unlock()
		pollMerge(t, w, f, "approve,ready")
		w.Now = func() time.Time { return m.StartedAt.Add(min(timeout, 45*time.Minute)) }
		pollMerge(t, w, f, "approve,ready")
		task, err := f.Task(ctx, f.PR.TaskID)
		if err != nil || task.Status != "ci_failed" || !strings.Contains(task.Error, "Timed out") {
			t.Fatal(task.Status, task.Error, err)
		}
		if _, ok, err := f.MergeWait(ctx, f.PR.TaskID); err != nil || ok {
			t.Fatal("stale wait", err)
		}
	}
}

func TestMergeSchedulerUsesReadyTime(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The PR was created more than one timeout before the merge request.
	if err := actions(f).ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	s := delivery.Scheduler{Store: f.Store, CI: &ci.Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users, Timeout: 100 * time.Millisecond,
		// A draft override must not delay the merge deadline.
		DraftTimeouts: map[string]time.Duration{f.PR.Repo: 3 * time.Hour}}}
	done := make(chan struct{})
	go func() { defer close(done); s.WatchCI(ctx) }()
	defer func() { cancel(); <-done }()
	changes, unsubscribe := f.Changes()
	defer unsubscribe()
	deadline := time.After(2 * time.Second)
	for {
		task, err := f.Task(ctx, f.PR.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status == "ci_failed" {
			return
		}
		select {
		case <-changes:
		case <-deadline:
			t.Fatal("scheduler missed merge deadline")
		}
	}
}

func TestMergeDeadlineDuringPoll(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.Green = true
	if err := actions(f).ApproveAndMerge(t.Context(), f.PR.TaskID, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	w, m := mergeWatcher(t, f)
	first := true
	w.Now = func() time.Time {
		if first {
			first = false
			return m.StartedAt.Add(time.Minute)
		}
		return m.StartedAt.Add(45 * time.Minute)
	}
	pollMerge(t, w, f, "approve,ready")
	checkStatus(t, f, "ci_failed")
}

func TestSendBackAuthorizationAndEligibility(t *testing.T) {
	for _, status := range []string{"your_review", "approved", "ci_failed", "merging", "ci"} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			f := prtest.NewWithStatus(t, "frostyard", false, status)
			h := actions(f)
			if err := h.SendBack(ctx, f.PR.TaskID, prtest.Head, "Fix this", Approver{}); err == nil {
				t.Fatal("missing passkey accepted")
			}
			if err := h.SendBack(ctx, f.PR.TaskID, prtest.Head, "  ", brian); err == nil {
				t.Fatal("blank feedback accepted")
			}
			if err := h.SendBack(ctx, f.PR.TaskID, prtest.Moved, "Fix this", brian); !errors.Is(err, ErrHeadMoved) {
				t.Fatal("wrong head accepted", err)
			}
			checkStatus(t, f, status)
			err := h.SendBack(ctx, f.PR.TaskID, prtest.Head, "Fix this", brian)
			if status == "merging" || status == "ci" {
				if err == nil {
					t.Fatal("ineligible task")
				}
				checkStatus(t, f, status)
			} else if err != nil {
				t.Fatal(err)
			} else {
				checkStatus(t, f, "updating")
			}
		})
	}
}

func TestUpdateWaitsForInFlightApproval(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	ctx := t.Context()
	started, release := make(chan struct{}), make(chan struct{})
	f.OnApprove = func() { close(started); <-release }
	approved, claimed := make(chan error, 1), make(chan error, 1)
	go func() { approved <- actions(f).ApprovePR(ctx, f.PR.TaskID, f.PR.HeadSHA, brian) }()
	select {
	case <-started:
	case err := <-approved:
		t.Fatal("approval did not start", err)
	}
	go func() {
		claimed <- f.BeginUpdate(ctx, f.PR.TaskID, store.Replay{Old: f.PR.HeadSHA, Base: f.Base, Kind: "conflict"})
	}()
	select {
	case err := <-claimed:
		close(release)
		<-approved
		t.Fatal("claimed during approval POST", err)
	case <-time.After(50 * time.Millisecond):
		close(release)
	}
	if err := <-approved; err != nil {
		t.Fatal(err)
	}
	if err := <-claimed; err != nil {
		t.Fatal(err)
	}
	checkStatus(t, f, "updating")
}

func TestApproveRefusesRewrittenBase(t *testing.T) {
	for _, merge := range []bool{false, true} {
		t.Run(fmt.Sprint(merge), func(t *testing.T) {
			ctx := t.Context()
			f := prtest.New(t, "frostyard", true)
			f.BaseComparison = "diverged"
			act := actions(f).ApprovePR
			if merge {
				act = actions(f).ApproveAndMerge
				f.BaseComparison = "missing"
				f.Review = `{"user":{"login":"bketelsen"},"state":"APPROVED","commit_id":"` + prtest.Head + `"}`
			}
			if err := act(ctx, f.PR.TaskID, prtest.Head, brian); err == nil || f.Operations() != "" {
				t.Fatal("unsafe approval", err, f.Operations())
			}
			rows, err := f.Approvals(ctx)
			if err != nil || len(rows) != 1 || rows[0].Outcome != "refused: base rewritten" {
				t.Fatal(rows, err)
			}
			task, err := f.Task(ctx, f.PR.TaskID)
			if err != nil || task.Status != "stale_base" || task.Error != "base branch main was rewritten; this PR was built on ccccccc" || CanApprove(task, f.PR, prtest.Head) {
				t.Fatal(task, err)
			}
			if _, ok, err := f.MergeWait(ctx, task.ID); err != nil || ok {
				t.Fatal("merge wait", ok, err)
			}
		})
	}
}

func TestRewrittenBaseTransitionGuards(t *testing.T) {
	for _, status := range []string{"approved", "ci", "ci_failed", "your_review", "merging", "updating"} {
		t.Run(status, func(t *testing.T) {
			f := prtest.NewWithStatus(t, "frostyard", false, status)
			if err := f.MarkBaseRewritten(t.Context(), f.PR, prtest.MergeBase); err != nil {
				t.Fatal(err)
			}
			want := "stale_base"
			if status == "merging" || status == "updating" {
				want = status
			}
			checkStatus(t, f, want)
		})
	}
}

func TestRewriteWhileApprovingPreventsMergeWait(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", true)
	f.OnApprove = func() { f.Base = strings.Repeat("d", 40); f.BaseComparison = "behind" }
	if err := actions(f).ApproveAndMerge(ctx, f.PR.TaskID, prtest.Head, brian); err == nil || f.Operations() != "approve" {
		t.Fatal(err, f.Operations())
	}
	rows, err := f.Approvals(ctx)
	if err != nil || len(rows) != 1 || rows[0].Outcome != "refused: base rewritten" {
		t.Fatal(rows, err)
	}
	checkStatus(t, f, "stale_base")
	if _, ok, err := f.MergeWait(ctx, f.PR.TaskID); err != nil || ok {
		t.Fatal(ok, err)
	}
}
