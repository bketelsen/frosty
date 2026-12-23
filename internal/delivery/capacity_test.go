package delivery

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/store"
)

func capacityScheduler(t *testing.T) (*Scheduler, []int64) {
	t.Helper()
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	b, err := st.CreateBatch(ctx, "d", []store.Task{{Repo: "a/a"}, {Repo: "a/a"}, {Repo: "b/b"}, {Repo: "b/b"}})
	if err != nil {
		t.Fatal(err)
	}
	requireOK(t, st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"))
	tasks, err := st.TasksByStatus(ctx)
	requireOK(t, err)
	// Two start running in a/a; the b/b tasks stay queued.
	for range 2 {
		_, ok, err := st.NextQueued(ctx, 4, 2)
		requireOK(t, err)
		if !ok {
			t.Fatal("not started")
		}
	}
	var ids []int64
	for _, tk := range tasks {
		ids = append(ids, tk.ID)
	}
	return &Scheduler{Store: st, Defaults: config.Limits{MaxTasks: 4, MaxTasksPerRepo: 2, Budget: 4}}, ids
}

func TestObserveCapacityUsesEffectiveLimitsAndReservations(t *testing.T) {
	s, ids := capacityScheduler(t)
	ctx := t.Context()
	got, err := s.ObserveCapacity(ctx)
	requireOK(t, err)
	if got.MaxTasks != 4 || got.MaxTasksPerRepo != 2 || got.Occupied != 2 {
		t.Fatal(got)
	}
	// A running refresh on a queued b/b task and a waiting one on its sibling.
	s.admission.Lock()
	s.refreshing = map[int64]string{ids[2]: "b/b"}
	s.waiting = map[int64]string{ids[2]: "b/b", ids[3]: "b/b"}
	s.admission.Unlock()
	got, err = s.ObserveCapacity(ctx)
	requireOK(t, err)
	if got.Occupied != 4 {
		t.Fatal("reservations, counted once each:", got.Occupied)
	}
	// Dashboard override wins and may sit below current occupancy.
	requireOK(t, s.Store.SetSetting(ctx, "max_tasks", "1"))
	requireOK(t, s.Store.SetSetting(ctx, "max_tasks_per_repo", "1"))
	got, err = s.ObserveCapacity(ctx)
	requireOK(t, err)
	if got.MaxTasks != 1 || got.MaxTasksPerRepo != 1 || got.Occupied != 4 {
		t.Fatal(got)
	}
}

func TestObserveCapacityDoesNotStallAdmission(t *testing.T) {
	s, _ := capacityScheduler(t)
	s.admission.Lock()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.ObserveCapacity(ctx); err == nil {
		t.Fatal("observed while admission was held")
	}
	s.admission.Unlock()
	// The failed observation released nothing it did not hold.
	if _, err := s.ObserveCapacity(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestObserveCapacityRacesSafely(t *testing.T) {
	s, ids := capacityScheduler(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 20 {
				if i%2 == 0 {
					s.admission.Lock()
					s.refreshing = map[int64]string{ids[2+j%2]: "b/b"}
					s.waiting = map[int64]string{ids[3]: "b/b"}
					s.admission.Unlock()
				} else if _, err := s.ObserveCapacity(t.Context()); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}
