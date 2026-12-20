package humanapi

import (
	"context"
	"errors"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/store"
)

func (h *API) RerunPreview(ctx context.Context, id int64, binding string) (store.Rerun, error) {
	r, err := h.st.Rerun(ctx, id)
	if err != nil || r.Status != "requested" || r.Binding() != binding {
		return store.Rerun{}, refusal("rerun unavailable")
	}
	if h.gh == nil {
		return store.Rerun{}, errGitHub
	}
	return r, nil
}

func (h *API) ApproveRerun(ctx context.Context, id int64, binding string, by Approver) error {
	return h.decide(ctx, "approve_rerun", id, binding, by, func(int64) error {
		r, err := h.RerunPreview(ctx, id, binding)
		if err != nil {
			return err
		}
		err = delivery.ExecuteRerun(ctx, h.st, h.gh, r)
		switch {
		case errors.Is(err, delivery.ErrRerunIneligible):
			return refusal("no longer eligible")
		case errors.Is(err, delivery.ErrRunChanged):
			return refusal("run changed")
		case errors.Is(err, delivery.ErrRerunUnknown):
			return delivery.ErrRerunUnknown
		case errors.Is(err, store.ErrNotFound):
			return refusal("rerun unavailable")
		case err != nil:
			return errGitHub
		}
		return nil
	})
}

func (h *API) DismissRerun(ctx context.Context, id int64, by Approver) error {
	r, err := h.st.Rerun(ctx, id)
	return h.audit(ctx, "dismiss_rerun", id, r.Binding(), by, func(int64) error {
		if err == nil && r.Status == "unknown" {
			err = h.st.DismissUnknownRerun(ctx, id)
		} else if err == nil {
			err = h.st.TransitionRerun(ctx, id, "requested", "refused")
		}
		if err != nil {
			return refusal("rerun unavailable")
		}
		return nil
	})
}
