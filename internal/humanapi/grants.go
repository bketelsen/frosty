package humanapi

import (
	"context"
	"errors"

	"github.com/bketelsen/frosty/internal/store"
)

// KindGrantAttempt gives a task that stopped with no attempts left one more
// attempt (ADR-0020). Only the owner can do it, with a passkey.
const KindGrantAttempt = "grant_attempt"

// GrantPreview returns the stopped task, if it still matches the state the
// owner saw.
func (h *API) GrantPreview(ctx context.Context, id int64, binding string) (store.Task, error) {
	t, err := h.st.Task(ctx, id)
	if err != nil || !store.CanGrantAttempt(t) || store.GrantBinding(t) != binding {
		return store.Task{}, refusal("task changed")
	}
	return t, nil
}

func (h *API) GrantAttempt(ctx context.Context, id int64, binding string, by Approver) error {
	return h.decide(ctx, KindGrantAttempt, id, binding, by, func(int64) error {
		if _, err := h.GrantPreview(ctx, id, binding); err != nil {
			return err
		}
		err := h.st.GrantAttempt(ctx, id, binding)
		if errors.Is(err, store.ErrNotFound) {
			return refusal("task changed")
		}
		if err != nil {
			return errStore
		}
		return nil
	})
}
