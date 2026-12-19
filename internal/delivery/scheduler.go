package delivery

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/store"
)

type Scheduler struct {
	Store    *store.Store
	Runner   *Runner
	Defaults config.Limits
	Log      *slog.Logger
}

// Stop persists intent first. The runner observes it even when the request
// that initiated the stop has already returned.
func (s *Scheduler) Stop(taskID int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.Store.WithdrawTask(ctx, taskID); err != nil && s.Log != nil {
		s.Log.Warn("could not stop task", "task", taskID)
	}
}

func (s *Scheduler) Loop(ctx context.Context) {
	changes, unsubscribe := s.Store.Changes()
	defer unsubscribe()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	var active sync.Map
	launch := func(id int64, withdrawn bool) {
		if _, busy := active.LoadOrStore(id, true); busy {
			return
		}

		workers.Go(func() {
			defer active.Delete(id)
			var err error
			if withdrawn {
				err = s.Runner.cancelOpen(ctx, id)
			} else {
				err = s.Runner.Run(ctx, id)
			}
			if err != nil && ctx.Err() == nil && s.Log != nil {
				s.Log.Warn("delivery task stopped with an error", "task", id)
			}
		})
	}
	for ctx.Err() == nil {
		if err := s.schedule(ctx, launch); err != nil && ctx.Err() == nil && s.Log != nil {
			s.Log.Warn("could not schedule delivery work")
		}
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) schedule(ctx context.Context, launch func(int64, bool)) error {
	running, err := s.Store.TasksByStatus(ctx, "running")
	if err != nil {
		return err
	}
	for _, t := range running {
		launch(t.ID, false)
	}
	// Recover a stop committed just before shutdown, including interrupted runs.
	steps, err := s.Store.OpenSteps(ctx)
	if err != nil {
		return err
	}
	for _, step := range steps {
		t, err := s.Store.Task(ctx, step.TaskID)
		if err != nil {
			return err
		}
		if t.Status == "withdrawn" {
			launch(t.ID, true)
		}
	}
	for ctx.Err() == nil {
		limits, err := s.Store.Limits(ctx, s.Defaults)
		if err != nil {
			return err
		}
		task, ok, err := s.Store.NextQueued(ctx, limits.MaxTasks, limits.MaxTasksPerRepo)
		if err != nil || !ok {
			return err
		}
		launch(task.ID, false)
	}
	return ctx.Err()
}
