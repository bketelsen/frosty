package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/redact"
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

// RefreshSoon makes a task's open PR due for a refresh now. A refresh of a
// PR that is already current only reads the base and returns.
func (s *Scheduler) RefreshSoon(taskID int64) {
	if s.Updater == nil {
		return
	}
	q := &s.refreshes
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.due == nil {
		q.due = make(map[int64]time.Time)
	}
	q.due[taskID] = time.Now()
	select {
	case q.signalLocked() <- struct{}{}:
	default:
	}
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
	// Refreshes that started on an update in progress. Only those back off
	// when they end with the task still updating; a refresh that started on
	// another status (for example from the startup sweep) can end after a
	// send-back has moved the task to updating, and that update must start
	// on the next pass.
	startedUpdating := map[int64]bool{}
	pending := map[int64]bool{}
	stale := map[int64]time.Time{}
	sweep := time.NewTicker(time.Hour)
	defer sweep.Stop()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	// Due refreshes live only in memory, so a restart (every deploy) drops
	// them. Sweep once at start rather than waiting an hour for the ticker;
	// Refresh does nothing for a PR that already contains its base.
	sweepOpen := func() {
		prs, err := s.Store.OpenPRs(ctx)
		if err == nil {
			for _, p := range prs {
				pending[p.TaskID] = true
			}
		} else if s.Log != nil && ctx.Err() == nil {
			s.Log.Warn("could not list PRs for refresh")
		}
	}
	sweepOpen()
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
			// Lowest ID first, so the slot each repository holds goes to its
			// oldest due refresh.
			held := make(map[int64]string)
			for _, id := range slices.Sorted(maps.Keys(pending)) {
				if err != nil {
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
				switch admitRefresh(t.Status, busy, byRepo[t.Repo], limits) {
				case refreshDrop:
					delete(pending, id)
					continue
				case refreshWait:
					holdSlot(held, id, t.Repo)
					continue
				}
				delete(pending, id)
				active[id] = t.Repo
				startedUpdating[id] = t.Status == "updating"
				busy++
				byRepo[t.Repo]++
				workers.Go(func() {
					err := s.Updater.Refresh(ctx, id)
					s.recordRefreshOutcome(ctx, id, err)
					if err != nil && s.Log != nil && ctx.Err() == nil {
						s.Log.Warn("could not refresh PR", "task", id)
					}
					select {
					case done <- id:
					case <-ctx.Done():
					}
				})
			}
			if err == nil {
				s.waiting = held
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
			wasUpdating := startedUpdating[id]
			delete(startedUpdating, id)
			if t, err := s.Store.Task(ctx, id); err == nil && t.Status == "updating" && wasUpdating {
				retryAfter[id] = time.Now().Add(15 * time.Second)
			}
			select {
			case s.released <- struct{}{}:
			default:
			}
		case <-sweep.C:
			sweepOpen()
		}
	}
}

type refreshAdmission int

const (
	refreshStart refreshAdmission = iota
	refreshWait
	refreshDrop
)

// admitRefresh decides what a due refresh does on this pass. Updater.Refresh
// moves only these statuses, so any other drops out of the pending set; a
// later base push or sweep adds it again.
func admitRefresh(status string, busy, repoBusy int, limits config.Limits) refreshAdmission {
	switch status {
	case "ci", "ci_failed", "stale_base", "approved", "your_review", "updating":
	default:
		return refreshDrop
	}
	if limits.MaxTasks > 0 && busy >= limits.MaxTasks || limits.MaxTasksPerRepo > 0 && repoBusy >= limits.MaxTasksPerRepo {
		return refreshWait
	}
	return refreshStart
}

// holdSlot reserves the next free slot in a repository for its first waiting
// refresh. Deliveries and advisory reviews count held slots as busy, so a PR
// that only needs bringing up to date doesn't wait behind every queued task.
// One per repository is enough to keep refreshes first, and it never holds
// more overall capacity than one running task.
func holdSlot(held map[int64]string, id int64, repo string) {
	for _, r := range held {
		if r == repo {
			return
		}
	}
	held[id] = repo
}

// recordRefreshOutcome saves the result of a finished refresh for the task
// page. The last refresh to finish wins. Only a status code is kept for a
// GitHub API error, because its text carries the response body.
func (s *Scheduler) recordRefreshOutcome(ctx context.Context, id int64, err error) {
	if ctx.Err() != nil {
		return
	}
	msg := ""
	var api *github.APIError
	switch {
	case errors.As(err, &api):
		msg = fmt.Sprintf("GitHub API error (%d)", api.Status)
	case err != nil:
		msg = redact.Scrub(err.Error())
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if serr := s.Store.SetRefreshOutcome(saveCtx, id, msg); serr != nil && s.Log != nil {
		s.Log.Warn("could not save PR refresh outcome", "task", id)
	}
}
