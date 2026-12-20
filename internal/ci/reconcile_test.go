package ci

import (
	"testing"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func reconcile(t *testing.T, f *prtest.Fixture) (store.Task, store.PR) {
	t.Helper()
	r := &Reconciler{Store: f.Store, GitHub: f.Client}
	if err := r.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	task, err := f.Task(t.Context(), f.PR.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	pr, ok, err := f.PRByTask(t.Context(), f.PR.TaskID)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	return task, pr
}

// A PR merged on GitHub while its task waits on the owner is recorded as
// merged even when the pull_request webhook never arrived.
func TestReconcilerRecordsAMergeMadeOnGitHub(t *testing.T) {
	for _, status := range []string{"your_review", "approved", "ci_failed"} {
		t.Run(status, func(t *testing.T) {
			f := prtest.NewWithStatus(t, "frostyard", false, status)
			f.Closed, f.Merged = true, true
			task, pr := reconcile(t, f)
			if task.Status != "merged" || pr.State != "merged" || task.FinishedAt == nil {
				t.Fatalf("task %q finished %v, PR %q", task.Status, task.FinishedAt, pr.State)
			}
			if f.Operations() != "" {
				t.Fatal("reconciling wrote to GitHub:", f.Operations())
			}
		})
	}
}

func TestReconcilerRecordsAPRClosedOnGitHub(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Closed = true
	task, pr := reconcile(t, f)
	if task.Status != "closed" || pr.State != "closed" {
		t.Fatalf("task %q, PR %q", task.Status, pr.State)
	}
}

// A push to the PR branch outside Frosty stops the task, as the synchronize
// webhook would: the owner's approval no longer covers the head.
func TestReconcilerRecordsAHeadPushedOutsideFrosty(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Head = prtest.Moved
	task, pr := reconcile(t, f)
	if task.Status != "error" || task.Error != store.HeadChanged || pr.HeadSHA != prtest.Moved || pr.State != "open" {
		t.Fatalf("task %q %q, PR %q at %s", task.Status, task.Error, pr.State, pr.HeadSHA)
	}
}

func TestReconcilerLeavesAnUnchangedPRAlone(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	task, pr := reconcile(t, f)
	if task.Status != "your_review" || pr.State != "open" || pr.HeadSHA != prtest.Head || f.Operations() != "" {
		t.Fatalf("task %q, PR %q at %s, writes %q", task.Status, pr.State, pr.HeadSHA, f.Operations())
	}
}

// The CI watcher owns PRs that wait for CI or a merge; the reconciler leaves
// them to it.
func TestReconcilerSkipsPRsTheWatcherPolls(t *testing.T) {
	f := prtest.NewWithStatus(t, "frostyard", false, "ci")
	f.Closed, f.Merged = true, true
	task, pr := reconcile(t, f)
	if task.Status != "ci" || pr.State != "open" {
		t.Fatalf("task %q, PR %q", task.Status, pr.State)
	}
}

// Tasks stopped for any other reason still leave Needs you once their PR is
// merged or closed on GitHub. A finished task, such as a withdrawn one, keeps
// its status, and the reconciler still records its PR's state.
func TestReconcilerCoversEveryTaskStatus(t *testing.T) {
	for _, status := range []string{"needs_scope", "stale_base", "budget_exhausted", "publish_refused", "error", "question"} {
		t.Run(status+" merged", func(t *testing.T) {
			f := prtest.NewWithStatus(t, "frostyard", false, status)
			f.Closed, f.Merged = true, true
			task, pr := reconcile(t, f)
			if task.Status != "merged" || pr.State != "merged" {
				t.Fatalf("task %q, PR %q", task.Status, pr.State)
			}
		})
		t.Run(status+" closed", func(t *testing.T) {
			f := prtest.NewWithStatus(t, "frostyard", false, status)
			f.Closed = true
			task, pr := reconcile(t, f)
			if task.Status != "closed" || pr.State != "closed" {
				t.Fatalf("task %q, PR %q", task.Status, pr.State)
			}
		})
	}
	t.Run("withdrawn merged", func(t *testing.T) {
		f := prtest.NewWithStatus(t, "frostyard", false, "withdrawn")
		f.Closed, f.Merged = true, true
		task, pr := reconcile(t, f)
		if task.Status != "withdrawn" || pr.State != "merged" {
			t.Fatalf("task %q, PR %q", task.Status, pr.State)
		}
	})
	t.Run("withdrawn closed", func(t *testing.T) {
		f := prtest.NewWithStatus(t, "frostyard", false, "withdrawn")
		f.Closed = true
		task, pr := reconcile(t, f)
		if task.Status != "withdrawn" || pr.State != "closed" {
			t.Fatalf("task %q, PR %q", task.Status, pr.State)
		}
	})
}
