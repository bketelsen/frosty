package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
)

func (f *fixture) schedule(t *testing.T) *Scheduler {
	t.Helper()
	s := &Scheduler{Store: f.Store, Runner: f.Runner, Defaults: config.Limits{MaxTasks: 3, MaxTasksPerRepo: 2, Budget: 4}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Loop(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return s
}

func TestSchedulerHonoursLoweredLimit(t *testing.T) {
	for _, setting := range []string{"max_tasks", "max_tasks_per_repo"} {
		t.Run(setting, func(t *testing.T) {
			ctx := t.Context()
			release := make(chan struct{}, 3)
			f := newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
				if s.StageID == "implement" {
					select {
					case <-ctx.Done():
						return stageflow.Envelope{}
					case <-release:
					}
				}
				return successful(ctx, s)
			})
			queue(t, f.Store, draft(), f.base)
			f.schedule(t)
			waitFor(t, func() bool { return f.host.WaitCount() >= 2 })
			if err := f.Store.SetSetting(ctx, setting, "1"); err != nil {
				t.Fatal(err)
			}
			third := queue(t, f.Store, draft(), f.base)
			release <- struct{}{}
			waitFor(t, func() bool { finished, _ := f.Store.TasksByStatus(ctx, "reviewed"); return len(finished) == 1 })
			time.Sleep(70 * time.Millisecond)
			pending, err := f.Store.Task(ctx, third.ID)
			if err != nil || pending.Status != "queued" || len(f.host.Starts()) != 3 {
				t.Fatal("started third before capacity", pending.Status, err)
			}
			release <- struct{}{}
			waitFor(t, func() bool { return len(f.host.Starts()) == 5 })
			release <- struct{}{}
			waitFor(t, func() bool { finished, _ := f.Store.TasksByStatus(ctx, "reviewed"); return len(finished) == 3 })
		})
	}
}

func TestSchedulerResumesRunningTasks(t *testing.T) {
	f := newFixture(t, 4, blocked)
	if _, ok, err := f.Store.NextQueued(t.Context(), 1, 1); err != nil || !ok {
		t.Fatal(ok, err)
	}
	s := f.schedule(t)
	waitFor(t, func() bool { return f.host.WaitCount() > 0 })
	s.Stop(f.task.ID)
	waitFor(t, func() bool { return f.host.CancelReason("run-1") == "withdrawn by Brian" })
	got, err := f.Store.Task(t.Context(), f.task.ID)
	if err != nil || got.Status != "withdrawn" || len(f.host.Starts()) != 1 {
		t.Fatal(got, err)
	}
}
