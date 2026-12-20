package delivery

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Coalesce base pushes per tracked PR. The scheduler owns the timer and
// workers, so shutdown does not leave callbacks using a closed store.
type refreshQueue struct {
	mu   sync.Mutex
	wake chan struct{}
	due  map[int64]time.Time
}

func (q *refreshQueue) signalLocked() chan struct{} {
	if q.wake == nil {
		q.wake = make(chan struct{}, 1)
	}
	return q.wake
}

func (s *Scheduler) BasePush(ctx context.Context, repo, ref string) error {
	branch, ok := strings.CutPrefix(ref, "refs/heads/")
	if !ok || s.Updater == nil {
		return nil
	}
	prs, err := s.Store.OpenPRs(ctx)
	if err != nil {
		return err
	}
	q := &s.refreshes
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.due == nil {
		q.due = make(map[int64]time.Time)
	}
	for _, p := range prs {
		if p.Repo == strings.ToLower(repo) && p.BaseBranch == branch {
			q.due[p.TaskID] = time.Now().Add(30 * time.Second)
			select {
			case q.signalLocked() <- struct{}{}:
			default:
			}
		}
	}
	return nil
}

func (q *refreshQueue) drain(now time.Time, pending map[int64]bool) (<-chan struct{}, time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	next := now.Add(time.Hour)
	for id, at := range q.due {
		if !at.After(now) {
			pending[id] = true
			delete(q.due, id)
		} else if at.Before(next) {
			next = at
		}
	}
	return q.signalLocked(), next
}

func (s *Scheduler) watchUpdates(ctx context.Context) {
	changes, unsub := s.Store.Changes()
	defer unsub()
	var workers sync.WaitGroup
	defer workers.Wait()
	done := make(chan int64)
	s.admission.Lock()
	active := make(map[int64]string)
	s.refreshing = active
	s.admission.Unlock()
	retryAfter := map[int64]time.Time{}
	pending := map[int64]bool{}
	stale := map[int64]time.Time{}
	sweep := time.NewTicker(time.Hour)
	defer sweep.Stop()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for ctx.Err() == nil {
		now := time.Now()
		wake, next := s.refreshes.drain(now, pending)
		s.admission.Lock()
		tasks, err := s.Store.TasksByStatus(ctx, "stale_base", "updating", "running", "publishing", "question")
		if err == nil {
			limits, limitErr := s.Store.Limits(ctx, s.Defaults)
			err = limitErr
			// Existing deliveries and updates share the same per-repository limits.
			busy := len(active)
			byRepo := make(map[string]int)
			if reviews, e := s.Store.RunningPRReviews(ctx); e != nil {
				err = e
			} else {
				busy += len(reviews)
				for _, r := range reviews {
					byRepo[r.Repo]++
				}
			}
			for _, repo := range active {
				byRepo[repo]++
			}
			for _, t := range tasks {
				switch t.Status {
				case "stale_base":
					if stale[t.ID] != t.UpdatedAt {
						pending[t.ID] = true
						stale[t.ID] = t.UpdatedAt
					}
				case "updating":
					if active[t.ID] == "" {
						pending[t.ID] = true
					}
				default:
					busy++
					byRepo[t.Repo]++
				}
			}
			for id := range pending {
				if err != nil || limits.MaxTasks > 0 && busy >= limits.MaxTasks {
					break
				}
				if retryAfter[id].After(now) {
					if retryAfter[id].Before(next) {
						next = retryAfter[id]
					}
					continue
				}
				delete(retryAfter, id)
				if active[id] != "" {
					continue
				}
				t, readErr := s.Store.Task(ctx, id)
				if readErr != nil {
					err = readErr
					break
				}
				if limits.MaxTasksPerRepo > 0 && byRepo[t.Repo] >= limits.MaxTasksPerRepo {
					continue
				}
				delete(pending, id)
				switch t.Status {
				case "ci", "ci_failed", "stale_base", "approved", "your_review", "updating":
				default:
					continue
				}
				active[id] = t.Repo
				busy++
				byRepo[t.Repo]++
				workers.Go(func() {
					if err := s.Updater.Refresh(ctx, id); err != nil && s.Log != nil && ctx.Err() == nil {
						s.Log.Warn("could not refresh PR", "task", id)
					}
					select {
					case done <- id:
					case <-ctx.Done():
					}
				})
			}
		}
		s.admission.Unlock()
		if err != nil {
			next = now.Add(15 * time.Second)
			if s.Log != nil && ctx.Err() == nil {
				s.Log.Warn("could not schedule PR updates")
			}
		}
		timer.Reset(time.Until(next))
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-wake:
		case <-timer.C:
		case id := <-done:
			s.admission.Lock()
			delete(active, id)
			s.admission.Unlock()
			// Back off only if dispatch failed to advance a persisted update.
			if t, err := s.Store.Task(ctx, id); err == nil && t.Status == "updating" {
				retryAfter[id] = time.Now().Add(15 * time.Second)
			}
			select {
			case s.released <- struct{}{}:
			default:
			}
		case <-sweep.C:
			prs, err := s.Store.OpenPRs(ctx)
			if err == nil {
				for _, p := range prs {
					pending[p.TaskID] = true
				}
			} else if s.Log != nil && ctx.Err() == nil {
				s.Log.Warn("could not list PRs for refresh")
			}
		}
	}
}
