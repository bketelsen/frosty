package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
)

// Restart Frosty's dispatcher, not Stageflow. The fake host keeps the review
// alive while the first scheduler and all its workers shut down.
func TestQueueRehearsal(t *testing.T) {
	ctx := t.Context()
	release := make(chan struct{})
	var f *fixture
	f = newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		switch s.StageID {
		case "implement":
			f.host.SetStageUsage(s.RunID, stageflow.Usage{AttemptCount: 1, ReportedAttempts: 1, Models: []stageflow.ModelUsage{{Model: "example", InputTokens: 18}}})
		case "review":
			select {
			case <-release:
			case <-ctx.Done():
				return stageflow.Envelope{}
			}
		}
		return successful(ctx, s)
	})
	if f.task.Status != "queued" {
		t.Fatal(f.task.Status)
	}

	// The fixture approved one batch directly in the store. Submit a second
	// valid plan without deciding its batch; leave capacity for both tasks.
	d := draft()
	d.Name, d.Title, d.Budget = "pending", "feat: pending change", 4
	p, err := BuildPlan(ctx, d, f.base)
	requireOK(t, err)
	plan, err := digest.Canonical(p)
	requireOK(t, err)
	pd, err := digest.Of(p)
	requireOK(t, err)
	bd, err := BatchDigest([]Plan{p})
	requireOK(t, err)
	pending, err := f.Store.CreateBatch(ctx, bd, []store.Task{{Repo: p.Repo, Name: p.Name, Title: p.Title, Budget: p.Budget, PlanJSON: string(plan), PlanDigest: pd}})
	requireOK(t, err)

	// The fixture hides its DB path. Seed a named working database once,
	// before any dispatch. Both scheduler lifetimes use that same file.
	path := filepath.Join(t.TempDir(), "queue.db")
	requireOK(t, f.Store.Backup(ctx, path))
	requireOK(t, f.Store.Close())
	openRunner := func() *Runner {
		st, err := store.Open(ctx, path)
		requireOK(t, err)
		t.Cleanup(func() { requireOK(t, st.Close()) })
		sf := stageflow.New(f.url, "", nil, nil)
		t.Cleanup(sf.Close)
		return &Runner{Store: st, SF: sf, BotIdentity: testBot, ProjectRoot: f.ProjectRoot,
			Helper: gitops.NewLocalHelper(f.ProjectRoot), Mirrors: &gitops.Mirrors{Dir: f.Mirrors.Dir}}
	}
	dispatch := func(r *Runner) func() {
		s := Scheduler{Store: r.Store, Runner: r, Defaults: config.Limits{MaxTasks: 2, MaxTasksPerRepo: 2, Budget: 4}}
		run, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); s.Loop(run) }()
		stop := func() { cancel(); <-done }
		t.Cleanup(stop)
		return stop
	}
	r := openRunner()
	steps := func(id int64) []store.Step {
		got, err := r.Store.Steps(ctx, id)
		requireOK(t, err)
		return got
	}
	checkPending := func() {
		t.Helper()
		batch, tasks, err := r.Store.Batch(ctx, pending.ID)
		requireOK(t, err)
		if batch.Status != "awaiting_approval" || len(tasks) != 1 || tasks[0].PlanDigest != pd || tasks[0].Status != "awaiting_approval" || len(steps(tasks[0].ID)) != 0 {
			t.Fatal("undecided batch did not stay idle")
		}
	}
	stop := dispatch(r)
	waitFor(t, func() bool { return f.host.WaitCount() >= 2 })
	stop()
	task, err := r.Store.Task(ctx, f.task.ID)
	requireOK(t, err)
	before := steps(task.ID)
	if task.Status != "running" || len(before) != 3 || before[1].Outcome != "passed" || before[2].Name != "review" || before[2].Status != "running" || before[2].RunID == "" || len(f.host.Starts()) != 2 {
		t.Fatalf("expected in-flight review: %s %+v", task.Status, before)
	}
	var usage StageUsage
	requireOK(t, json.Unmarshal(before[0].Usage, &usage))
	if usage.StageID != "implement" || usage.Breakdown == nil || len(usage.Breakdown.Models) != 1 || usage.Breakdown.Models[0].InputTokens != 18 {
		t.Fatalf("implementation receipt: %s", before[0].Usage)
	}

	checkPending()
	r.SF.Close()
	requireOK(t, r.Store.Close())

	r = openRunner()
	checkPending()
	restored, err := r.Store.Task(ctx, task.ID)
	requireOK(t, err)
	persisted := steps(task.ID)
	if restored.Status != "running" || restored.PlanDigest != task.PlanDigest || len(persisted) != len(before) || persisted[2].Status != "running" || persisted[2].RunID != before[2].RunID || !bytes.Equal(persisted[0].Usage, before[0].Usage) {
		t.Fatalf("lost in-flight state on reopen: %s %+v", restored.Status, persisted)
	}
	waits := f.host.WaitCount()
	stop = dispatch(r)
	waitFor(t, func() bool { return f.host.WaitCount() > waits })
	close(release)
	waitFor(t, func() bool {
		got, err := r.Store.Task(ctx, task.ID)
		requireOK(t, err)
		return got.Status == "reviewed"
	})
	stop()
	after := steps(task.ID)
	starts := f.host.Starts()
	if len(starts) != 2 || starts[0].Task.Input["approval"] != task.PlanDigest || starts[1].Task.Input["implementation_run"] != before[0].RunID || len(after) != len(before) || after[2].Status != "succeeded" {
		t.Fatalf("starts=%d steps=%+v", len(starts), after)
	}
	for i, s := range after {
		if s.ID != before[i].ID || s.RunID != before[i].RunID || !bytes.Equal(s.Usage, before[i].Usage) || (i != 0 && len(s.Usage) != 0) {
			t.Fatalf("step or usage changed on resume: %+v -> %+v", before[i], s)
		}
	}
	checkPending()
}
