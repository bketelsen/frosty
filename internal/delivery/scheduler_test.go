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

type publishFunc func(context.Context, int64) error

func (f publishFunc) Publish(ctx context.Context, id int64) error { return f(ctx, id) }

func TestSchedulerPublishesReviewedTasks(t *testing.T) {
	f := newFixture(t, 4, successful)
	f.run(t, "reviewed")
	other := queue(t, f.Store, draft(), f.base)
	started := make(chan int64, 2)
	ctx, cancel := context.WithCancel(t.Context())
	scheduler := Scheduler{Store: f.Store, Runner: f.Runner, Defaults: config.Limits{MaxTasks: 1, MaxTasksPerRepo: 1},
		Publisher: publishFunc(func(ctx context.Context, id int64) error {
			started <- id
			<-ctx.Done()
			return ctx.Err()
		})}
	done := make(chan struct{})
	go func() { defer close(done); scheduler.Loop(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case id := <-started:
		if id != f.task.ID {
			t.Fatal(id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("reviewed task was not published")
	}
	task, err := f.Store.Task(ctx, f.task.ID)
	if err != nil || task.Status != "publishing" {
		t.Fatal(task.Status, err)
	}
	if _, ok, err := f.Store.NextQueued(ctx, 1, 1); ok || err != nil {
		t.Fatal("publisher did not reserve its slot")
	}
	task, err = f.Store.Task(ctx, other.ID)
	if err != nil || task.Status != "queued" {
		t.Fatal(task.Status, err)
	}
}

func TestPollKeepsRegistrationAndTimeoutDeadlines(t *testing.T) {
	start := time.Now()
	for _, tc := range []struct{ elapsed, want time.Duration }{
		{0, time.Minute}, {50 * time.Second, time.Minute}, {61 * time.Second, 2 * time.Minute}, {139 * time.Second, 199 * time.Second}, {299 * time.Second, 5 * time.Minute},
	} {
		if got := nextPoll(start, start.Add(tc.elapsed), 5*time.Minute).Sub(start); got != tc.want {
			t.Errorf("after %s, got %s want %s", tc.elapsed, got, tc.want)
		}
	}
}

type blockingRefresh struct {
	started, release chan struct{}
}

func (b blockingRefresh) Refresh(ctx context.Context, id int64) error {
	close(b.started)
	select {
	case <-b.release:
	case <-ctx.Done():
	}
	return nil
}
func TestRefreshReservesSlotDuringFetch(t *testing.T) {
	f := newUpdate(t, 3, successful)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	requireOK(t, f.Store.ApplyPRNotice(ctx, f.pr.Repo, f.pr.Number, "base_changed", f.pr.HeadSHA, false))
	b := blockingRefresh{make(chan struct{}), make(chan struct{})}
	s := &Scheduler{Store: f.Store, Runner: f.Runner, Updater: b, Defaults: config.Limits{MaxTasks: 2, MaxTasksPerRepo: 1}}
	done := make(chan struct{})
	go func() { defer close(done); s.Loop(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-b.started:
	case <-time.After(3 * time.Second):
		t.Fatal("missing refresh")
	}
	next := queue(t, f.Store, draft(), f.base)
	requireOK(t, s.schedule(ctx, func(int64, bool) {}))
	current, err := f.Store.Task(ctx, next.ID)
	if err != nil || current.Status != "queued" {
		t.Fatal("lost reservation", current.Status, err)
	}
	close(b.release)
	waitFor(t, func() bool { current, _ := f.Store.Task(ctx, next.ID); return current.Status == "reviewed" })
}
