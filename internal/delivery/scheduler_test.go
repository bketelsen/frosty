package delivery

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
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

func TestAdmitRefresh(t *testing.T) {
	limits := config.Limits{MaxTasks: 4, MaxTasksPerRepo: 2}
	for _, tc := range []struct {
		status         string
		busy, repoBusy int
		want           refreshAdmission
	}{
		{"ci_failed", 1, 1, refreshStart},
		{"your_review", 3, 1, refreshStart},
		{"approved", 4, 0, refreshWait},
		{"stale_base", 2, 2, refreshWait},
		{"updating", 0, 2, refreshWait},
		{"ci", 0, 0, refreshStart},
		{"needs_scope", 0, 0, refreshDrop},
		{"needs_scope", 4, 2, refreshDrop},
		{"merged", 0, 0, refreshDrop},
		{"running", 0, 0, refreshDrop},
	} {
		if got := admitRefresh(tc.status, tc.busy, tc.repoBusy, limits); got != tc.want {
			t.Errorf("%s busy=%d repo=%d: got %d, want %d", tc.status, tc.busy, tc.repoBusy, got, tc.want)
		}
	}
	if got := admitRefresh("ci_failed", 99, 99, config.Limits{}); got != refreshStart {
		t.Errorf("unlimited: got %d", got)
	}
}

func TestHoldSlotKeepsOnePerRepository(t *testing.T) {
	held := map[int64]string{}
	for _, c := range []struct {
		id   int64
		repo string
	}{{3, "a/x"}, {5, "a/x"}, {4, "b/y"}, {9, "a/x"}} {
		holdSlot(held, c.id, c.repo)
	}
	if len(held) != 2 || held[3] != "a/x" || held[4] != "b/y" {
		t.Fatalf("held %v", held)
	}
}

// A refresh that becomes due while every slot is busy takes the next free
// slot in its repository, ahead of queued deliveries.
func TestWaitingRefreshHoldsNextSlot(t *testing.T) {
	f := newUpdate(t, 3, successful)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := blockingRefresh{make(chan struct{}), make(chan struct{})}
	s := &Scheduler{Store: f.Store, Updater: b, Defaults: config.Limits{MaxTasks: 2, MaxTasksPerRepo: 1}, released: make(chan struct{}, 1)}
	// An advisory review fills the repository's only slot.
	_, err := f.Store.QueuePRReview(ctx, store.PRReview{Repo: f.pr.Repo, Number: 9, HeadSHA: f.base, BaseSHA: f.base})
	requireOK(t, err)
	review, ok, err := f.Store.NextPRReview(ctx, 2, 1, nil)
	if err != nil || !ok {
		t.Fatal("review not started", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.watchUpdates(ctx) }()
	defer func() { cancel(); <-done }()
	requireOK(t, f.Store.ApplyPRNotice(ctx, f.pr.Repo, f.pr.Number, "base_changed", f.pr.HeadSHA, false))
	waitFor(t, func() bool {
		s.admission.Lock()
		defer s.admission.Unlock()
		return slices.Contains(s.reservedLocked(), f.pr.TaskID)
	})
	next := queue(t, f.Store, draft(), f.base)
	requireOK(t, f.Store.FinishPRReview(ctx, review, "error"))
	requireOK(t, s.schedule(ctx, func(int64, bool) {}))
	if current, err := f.Store.Task(ctx, next.ID); err != nil || current.Status != "queued" {
		t.Fatal("queued task took the held slot", current.Status, err)
	}
	select {
	case <-b.started:
	case <-time.After(3 * time.Second):
		t.Fatal("missing refresh")
	}
	requireOK(t, s.schedule(ctx, func(int64, bool) {}))
	if current, err := f.Store.Task(ctx, next.ID); err != nil || current.Status != "queued" {
		t.Fatal("queued task started during the refresh", current.Status, err)
	}
	close(b.release)
	waitFor(t, func() bool {
		requireOK(t, s.schedule(ctx, func(int64, bool) {}))
		current, _ := f.Store.Task(ctx, next.ID)
		return current.Status == "running"
	})
}

// Due refreshes are kept only in memory, so a fresh start must find open PRs
// that need bringing up to date without waiting for a base push or the
// hourly sweep.
func TestRefreshSweepsOpenPRsAtStart(t *testing.T) {
	f := newUpdate(t, 3, successful)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := blockingRefresh{make(chan struct{}), make(chan struct{})}
	s := &Scheduler{Store: f.Store, Updater: b, Defaults: config.Limits{MaxTasks: 2, MaxTasksPerRepo: 1}, released: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { defer close(done); s.watchUpdates(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-b.started:
	case <-time.After(3 * time.Second):
		t.Fatal("open PR was not refreshed at start")
	}
	close(b.release)
}

type recordingRefresh struct {
	calls   chan int64
	release chan struct{}
}

func (r recordingRefresh) Refresh(ctx context.Context, id int64) error {
	r.calls <- id
	select {
	case <-r.release:
	case <-ctx.Done():
	}
	return nil
}

// A refresh that started on another status can end after a send-back moved
// the task to updating. The update starts on the next pass, without the
// back-off meant for an update whose own dispatch failed.
func TestSendBackDuringRefreshStartsUpdatePromptly(t *testing.T) {
	f := newUpdate(t, 3, successful)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := recordingRefresh{make(chan int64, 4), make(chan struct{})}
	s := &Scheduler{Store: f.Store, Updater: r, Defaults: config.Limits{MaxTasks: 2, MaxTasksPerRepo: 1}, released: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { defer close(done); s.watchUpdates(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-r.calls:
	case <-time.After(3 * time.Second):
		t.Fatal("startup refresh did not run")
	}
	requireOK(t, f.Store.SendBack(ctx, f.pr.TaskID, f.pr.HeadSHA, "change it"))
	r.release <- struct{}{}
	select {
	case id := <-r.calls:
		if id != f.pr.TaskID {
			t.Fatal("refreshed the wrong task", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("update waited out the back-off")
	}
}
