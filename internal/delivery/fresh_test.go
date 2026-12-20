package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/store"
)

// Tests for fresh bases and the queue (ADR-0023).

func TestPrioritizedTaskRunsFirst(t *testing.T) {
	f := newFixture(t, 1, successful)
	ctx := t.Context()
	second := queue(t, f.Store, draft(), f.base)
	requireOK(t, f.Store.PrioritizeTask(ctx, second.ID))
	if err := f.Store.PrioritizeTask(ctx, second.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("prioritized a task twice:", err)
	}
	next, ok, err := f.Store.NextQueued(ctx, 1, 1)
	if err != nil || !ok || next.ID != second.ID || next.Priority != 1 {
		t.Fatal("the prioritized task should start first", next.ID, ok, err)
	}
	if err = f.Store.PrioritizeTask(ctx, f.task.ID); err != nil {
		t.Fatal("a queued task can still be prioritized:", err)
	}
	if err = f.Store.PrioritizeTask(ctx, second.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("prioritized a running task:", err)
	}
}

func TestRefreshSoonDoesNotWaitForAPush(t *testing.T) {
	f := newUpdate(t, 3, successful)
	ctx, cancel := context.WithCancel(t.Context())
	r := recordingRefresh{calls: make(chan int64, 4), release: make(chan struct{})}
	close(r.release)
	s := &Scheduler{Store: f.Store, Updater: r, Defaults: config.Limits{MaxTasks: 2, MaxTasksPerRepo: 1}, released: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { defer close(done); s.watchUpdates(ctx) }()
	defer func() { cancel(); <-done }()
	next := func(why string) {
		t.Helper()
		select {
		case id := <-r.calls:
			if id != f.task.ID {
				t.Fatal(id)
			}
		case <-time.After(5 * time.Second):
			t.Fatal(why)
		}
	}
	next("open PR was not refreshed at start")
	s.RefreshSoon(f.task.ID)
	next("a just-published PR should be refreshed without waiting for a push")
}
