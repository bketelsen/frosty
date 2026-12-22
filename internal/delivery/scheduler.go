package delivery

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/ci"
	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/store"
)

type Scheduler struct {
	Updater interface {
		Refresh(context.Context, int64) error
	}
	refreshes  refreshQueue
	admission  admissionLock
	refreshing map[int64]string
	// waiting holds, per repository, the first due refresh that has no slot
	// yet. Guarded by admission, like refreshing.
	waiting   map[int64]string
	released  chan struct{}
	Publisher interface {
		Publish(context.Context, int64) error
	}
	CI       *ci.Watcher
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
	if s.Runner != nil && s.Runner.SF != nil {
		workers.Go(func() { s.watchQuestions(ctx) })
	}
	if s.Updater != nil {
		s.released = make(chan struct{}, 1)
		workers.Go(func() { s.watchUpdates(ctx) })
	}
	if s.CI != nil {
		workers.Go(func() { s.WatchCI(ctx) })
	}
	var active sync.Map
	finished := make(chan struct{}, 1)
	launch := func(id int64, stop bool) {
		if _, busy := active.LoadOrStore(id, true); busy {
			return
		}

		workers.Go(func() {
			var err error
			defer func() {
				active.Delete(id)
				// Retry unconfirmed starts on the periodic pass.
				if stop || err != nil {
					return
				}
				// The final store change can arrive while the old worker still owns the slot.
				select {
				case finished <- struct{}{}:
				default:
				}
			}()
			if stop {
				err = s.Runner.cancelOpen(ctx, id)
			} else {
				task, readErr := s.Store.Task(ctx, id)
				switch {
				case readErr != nil:
					err = readErr
				case task.Status == "publishing" && s.Publisher != nil:
					if err = s.Publisher.Publish(ctx, id); err == nil {
						// The plan's base may have moved while the task ran.
						// Replay the new PR now instead of leaving it stale
						// until the next push to its base (ADR-0023).
						s.RefreshSoon(id)
					}
				case task.Status == "running":
					err = s.Runner.Run(ctx, id)
				}
			}
			if err != nil && ctx.Err() == nil && s.Log != nil {
				s.Log.Warn("delivery task stopped with an error", "task", id)
			}
		})
	}
	var reviews sync.Map
	launchReview := func(r store.PRReview) {
		if _, busy := reviews.LoadOrStore(r.ID, true); busy {
			return
		}
		workers.Go(func() {
			err := s.Runner.RunPRReview(ctx, r.ID)
			reviews.Delete(r.ID)
			if err != nil {
				if ctx.Err() == nil && s.Log != nil {
					s.Log.Warn("advisory review failed", "review", r.ID)
				}
				return
			}
			select {
			case finished <- struct{}{}:
			default:
			}
		})
	}
	for ctx.Err() == nil {
		if err := s.schedule(ctx, launch); err != nil && ctx.Err() == nil && s.Log != nil {
			s.Log.Warn("could not schedule delivery work")
		}
		if err := s.scheduleReviews(ctx, launchReview); err != nil && ctx.Err() == nil && s.Log != nil {
			s.Log.Warn("could not schedule advisory reviews")
		}
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-finished:
		case <-s.released:
		case <-ticker.C:
		}
	}
}

// reservedLocked lists the tasks whose refresh holds a slot: refreshes that
// are running and the waiting ones holdSlot chose. The caller holds admission.
func (s *Scheduler) reservedLocked() []int64 {
	ids := slices.Collect(maps.Keys(s.refreshing))
	for id := range s.waiting {
		if s.refreshing[id] == "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Scheduler) scheduleReviews(ctx context.Context, launchReview func(store.PRReview)) error {
	reviews, err := s.Store.RunningPRReviews(ctx)
	if err != nil {
		return err
	}
	for _, r := range reviews {
		launchReview(r)
	}
	for ctx.Err() == nil {
		limits, err := s.Store.Limits(ctx, s.Defaults)
		if err != nil {
			return err
		}
		s.admission.Lock()
		review, found, err := s.Store.NextPRReview(ctx, limits.MaxTasks, limits.MaxTasksPerRepo, s.reservedLocked())
		s.admission.Unlock()
		if err != nil || !found {
			return err
		}
		launchReview(review)
	}
	return ctx.Err()
}

func (s *Scheduler) schedule(ctx context.Context, launch func(int64, bool)) error {
	running, err := s.Store.TasksByStatus(ctx, "running", "publishing")
	if err != nil {
		return err
	}
	for _, t := range running {
		if t.Status == "publishing" && s.Publisher == nil {
			continue
		}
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
		if t.Status == "error" && step.Status == "cancelled" {
			continue
		}
		if needsCancellation(t) {
			launch(t.ID, true)
		}
	}
	for ctx.Err() == nil {
		limits, err := s.Store.Limits(ctx, s.Defaults)
		if err != nil {
			return err
		}
		s.admission.Lock()
		task, ok, err := s.Store.NextDeliveryWithRefresh(ctx, limits.MaxTasks, limits.MaxTasksPerRepo, s.Publisher != nil, s.reservedLocked())
		s.admission.Unlock()
		if err != nil || !ok {
			return err
		}
		launch(task.ID, false)
	}
	return ctx.Err()
}

// WatchCI does not hold delivery slots or require a Stageflow runner. Each head gets an immediate poll, a
// one-minute fallback and coalesced webhook wakeups, even during an active GET.
func (s *Scheduler) WatchCI(ctx context.Context) {
	changes, unsubscribe := s.Store.Changes()
	defer unsubscribe()
	var workers sync.WaitGroup
	defer workers.Wait()
	completed := make(chan int64)
	active := map[int64]context.CancelFunc{}
	type schedule struct {
		periodic, webhookAfter time.Time
		notified               bool
	}
	next := map[int64]schedule{}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for ctx.Err() == nil {
		prs, err := s.Store.PendingCI(ctx)
		if err != nil && s.Log != nil && ctx.Err() == nil {
			s.Log.Warn("could not schedule CI")
		}
		now := time.Now()
		wake := now.Add(time.Minute)
		due := make(map[int64]schedule, len(prs))
		for _, pr := range prs {
			id := pr.TaskID
			entry := next[id]
			at := entry.periodic
			if entry.notified && entry.webhookAfter.Before(at) {
				at = entry.webhookAfter
			}
			if active[id] == nil && !at.After(now) {
				poll, cancel := context.WithCancel(ctx)
				active[id] = cancel
				timeout := s.CI.DraftTimeout(pr.Repo)
				if pr.Merging {
					timeout = s.CI.MergeTimeout()
				}
				entry.periodic = nextPoll(pr.StartedAt, now, timeout)
				// Start the window at dispatch, including when a previous
				// request kept a coalesced notice waiting.
				if entry.notified && !entry.webhookAfter.After(now) {
					entry.notified = false
					entry.webhookAfter = now.Add(10 * time.Second)
				}
				workers.Go(func() {
					_, err := s.CI.Check(poll, id)
					if err != nil && poll.Err() == nil && s.Log != nil {
						s.Log.Warn("CI poll failed", "task", id)
					}
					select {
					case completed <- id:
					case <-ctx.Done():
					}
				})
			}
			due[id] = entry
			if active[id] == nil && at.Before(wake) {
				wake = at
			}
		}
		if err == nil {
			next = due
			for id, cancel := range active {
				if _, watching := due[id]; !watching {
					cancel()
				}
			}
		}
		timer.Reset(time.Until(wake))
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-timer.C:
		case id := <-completed:
			active[id]()
			delete(active, id)
		case <-s.CI.Wake():
			for _, id := range s.CI.TakePending() {
				entry := next[id]
				entry.notified = true
				next[id] = entry
			}
		}
	}
}

// A webhook at 59s must not delay registration, the no-jobs decision, or
// the overall timeout by another full polling interval.
func nextPoll(start, now time.Time, timeout time.Duration) time.Time {
	if timeout == 0 {
		timeout = ci.DefaultTimeout
	}
	next := now.Add(time.Minute)
	for _, d := range []time.Duration{time.Minute, 2 * time.Minute, timeout} {
		at := start.Add(d)
		if at.After(now) && at.Before(next) {
			next = at
		}
	}
	return next
}
