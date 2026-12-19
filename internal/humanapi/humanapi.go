// Package humanapi contains decisions reserved for the dashboard owner.
package humanapi

import (
	"context"
	"errors"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/store"
)

type API struct {
	st    *store.Store
	sched *delivery.Scheduler
}

type Approver struct{ Login, Node string }

func New(st *store.Store, sched *delivery.Scheduler) *API { return &API{st: st, sched: sched} }

func (h *API) ApproveBatch(ctx context.Context, id int64, digest string, by Approver) error {
	b, tasks, err := h.st.Batch(ctx, id)
	if err != nil {
		return err
	}
	plans := make([]delivery.Plan, len(tasks))
	for i, t := range tasks {
		plans[i], err = delivery.StoredPlan(ctx, t)
		if err != nil {
			return err
		}
	}
	current, err := delivery.BatchDigest(plans)
	if err != nil {
		return err
	}
	if len(plans) == 0 || current != digest || current != b.Digest {
		return errors.New("batch fingerprint changed")
	}
	// DecideBatch wakes the scheduler only after all tasks have been queued.
	return h.st.DecideBatch(ctx, id, current, "approved", by.Login+"@"+by.Node)
}

func (h *API) DenyBatch(ctx context.Context, id int64, by Approver) error {
	b, _, err := h.st.Batch(ctx, id)
	if err != nil {
		return err
	}
	return h.st.DecideBatch(ctx, id, b.Digest, "denied", by.Login+"@"+by.Node)
}
