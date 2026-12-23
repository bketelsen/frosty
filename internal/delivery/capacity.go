package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

// CapacityObservation is a read-only view of the scheduler's slots: the
// effective limits and what admission would count against them. Slots are
// Frosty's own admission budget, not Stageflow Host availability.
type CapacityObservation struct {
	MaxTasks, MaxTasksPerRepo int
	store.Capacity
}

// capacityTimeout bounds the whole observation, including the wait for the
// admission lock, so a slow store cannot stall admission for long.
const capacityTimeout = 3 * time.Second

// ObserveCapacity reports slot use under the same lock and occupancy rule as
// admission. It only reads: it holds the admission lock for one SELECT, never
// opens a write transaction, never calls a remote service and never claims
// work. Effective limits are read first, as admission does.
func (s *Scheduler) ObserveCapacity(ctx context.Context) (CapacityObservation, error) {
	if s == nil || s.Store == nil {
		return CapacityObservation{}, errors.New("scheduler is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, capacityTimeout)
	defer cancel()
	limits, err := s.Store.Limits(ctx, s.Defaults)
	if err != nil {
		return CapacityObservation{}, err
	}
	if err := s.admission.LockContext(ctx); err != nil {
		return CapacityObservation{}, err
	}
	c, err := s.Store.ObserveCapacity(ctx, s.reservedLocked())
	s.admission.Unlock()
	if err != nil {
		return CapacityObservation{}, err
	}
	return CapacityObservation{MaxTasks: limits.MaxTasks, MaxTasksPerRepo: limits.MaxTasksPerRepo, Capacity: c}, nil
}
