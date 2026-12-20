package ci

import (
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

// An expired link ends the merge wait with the relink reason instead of
// retrying until the wait times out.
func TestMergeWaitFailsWhenLinkExpired(t *testing.T) {
	ctx := t.Context()
	// Far before any wall clock, so the stored expiry is past without reading the time.
	past := time.Date(2000, time.January, 2, 3, 4, 5, 0, time.UTC)
	f := prtest.New(t, "frostyard", true)
	f.Green, f.Ready = true, true
	for _, app := range []string{"frostyard", "bketelsen"} {
		err := f.SaveGitHubUserToken(ctx, store.GitHubUserToken{
			App: app, Login: "bketelsen", Refresh: app, RefreshExpiresAt: past, UpdatedAt: past,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	start := past.Add(-10 * time.Minute)
	p := f.PR
	p.Draft = false
	id, err := f.StartApproval(ctx, store.Approval{Kind: "approve_merge", Login: "bketelsen"})
	if err != nil {
		t.Fatal(err)
	}
	wait := store.MergeWait{ApprovalID: id, Head: prtest.Head, BaseSHA: f.Base, Method: "squash", WorkflowSince: start, StartedAt: start}
	if err := f.RecordPRDecision(ctx, p, &wait); err != nil {
		t.Fatal(err)
	}
	w := &Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users, Now: func() time.Time { return start.Add(time.Minute) }}
	if done, err := w.Check(ctx, p.TaskID); err != nil || !done {
		t.Fatalf("Check returned done=%v, err=%v", done, err)
	}
	task, err := f.Task(ctx, p.TaskID)
	if err != nil || task.Status != "ci_failed" || task.Error != "GitHub link expired: link your GitHub account again in Settings" {
		t.Fatalf("task %q error %q, err %v", task.Status, task.Error, err)
	}
	if ops := f.Operations(); ops != "" {
		t.Fatalf("unexpected writes %q", ops)
	}
}
