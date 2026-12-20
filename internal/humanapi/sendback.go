package humanapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

func CanSendBack(task store.Task, pr store.PR, head string) bool {
	switch task.Status {
	case "your_review", "approved", "ci_failed":
		// Frosty never pushes to a branch it did not create.
		return !task.External && task.ID == pr.TaskID && task.Repo == pr.Repo && task.Candidate == head &&
			head != "" && pr.HeadSHA == head && pr.State == "open" && strings.HasPrefix(pr.Branch, "frosty/")
	}
	return false
}

func SendBackBinding(head, comments string) string {
	return fmt.Sprintf("%s:%x", head, sha256.Sum256([]byte(comments)))
}

func (h *API) checkSendBack(ctx context.Context, id int64, head, comments string) (store.PR, error) {
	if strings.TrimSpace(comments) == "" {
		return store.PR{}, refusal("enter comments for Frosty")
	}
	if redact.Scrub(comments) != comments {
		return store.PR{}, refusal("remove credentials from comments")
	}
	p, err := h.readPR(ctx, id, head, CanSendBack)
	return p.PR, err
}

func (h *API) SendBackPreview(ctx context.Context, id int64, head, comments string, by Approver) (store.PR, error) {
	pr, err := h.checkSendBack(ctx, id, head, comments)
	if err != nil {
		return store.PR{}, h.audit(ctx, "send_back", id, SendBackBinding(head, comments), by, func(int64) error { return err })
	}
	return pr, nil
}

func (h *API) SendBack(ctx context.Context, id int64, head, comments string, by Approver) error {
	return h.decide(ctx, "send_back", id, SendBackBinding(head, comments), by, func(int64) error {
		if _, err := h.checkSendBack(ctx, id, head, comments); err != nil {
			return err
		}
		err := h.st.SendBack(ctx, id, head, comments)
		if errors.Is(err, store.ErrNotFound) {
			return refusal("PR unavailable for review")
		}
		if err != nil {
			return errStore
		}
		return nil
	})
}

// RefuseChangedText records a verified assertion with a mismatched payload.
// The audit row identifies the original challenge, never the replacement text.
func (h *API) RefuseChangedText(ctx context.Context, kind string, id int64, binding string, by Approver) error {
	return h.audit(ctx, kind, id, binding, by, func(int64) error { return refusal("text changed") })
}
