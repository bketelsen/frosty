package humanapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

type Answer = stageflow.Answer

func validPart(kind, text, decision string) bool {
	if redact.Scrub(text) != text {
		return false
	}
	switch kind {
	case "free_text":
		return decision == "" && strings.TrimSpace(text) != ""
	case "confirm":
		return decision == "accept" || decision == "reject"
	}
	return false
}

func validAnswer(q store.Question, a Answer) bool {
	if q.Kind != a.Kind || a.PromptID != q.PromptID {
		return false
	}
	if a.Kind != "multi_question" {
		return a.Answers == nil && validPart(a.Kind, a.Text, a.Decision)
	}
	if a.Text != "" || a.Decision != "" || len(a.Answers) == 0 || len(a.Answers) != len(q.SubQuestions) {
		return false
	}
	for _, sub := range q.SubQuestions {
		v, ok := a.Answers[sub.ID]
		if !ok || v.Kind != sub.Kind || !validPart(v.Kind, v.Text, v.Decision) {
			return false
		}
	}
	return true
}

func AnswerBinding(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

// AnswerPreview builds the exact answer_gate payload using the stored prompt ID.
// Only the pending challenge retains this text, never the approval audit.
func (h *API) AnswerPreview(ctx context.Context, id int64, a Answer) (store.Question, string, error) {
	q, err := h.st.Question(ctx, id)
	if a.PromptID == "" {
		a.PromptID = q.PromptID
	}
	b, encodeErr := digest.Canonical(a)
	if err != nil || q.Status != "open" || h.sf == nil {
		// A previously issued challenge still has its original prompt ID.
		// Preserve its digest in the refusal even after withdrawal.
		return q, string(b), refusal("question unavailable")
	}
	if encodeErr != nil || len(b) > stageflow.MaxAnswerBytes {
		return q, "", refusal("answer must fit in 64 KiB of JSON")
	}
	if !validAnswer(q, a) {
		return q, "", refusal("provide a valid answer without credentials")
	}
	return q, string(b), nil
}

func (h *API) AnswerQuestion(ctx context.Context, id int64, answer Answer, by Approver) error {
	// Concurrent assertions for one prompt cannot both act on an open row.
	h.answers.Lock()
	defer h.answers.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	q, text, err := h.AnswerPreview(ctx, id, answer)
	return h.decide(ctx, "answer_question", id, AnswerBinding(text), by, func(int64) error {
		if err != nil {
			return err
		}
		answer.PromptID = q.PromptID
		answerErr := h.sf.AnswerGate(ctx, q.RunID, q.StageID, answer)
		if answerErr != nil {
			waiting, _, checkErr := h.sf.CheckPrompt(ctx, q.RunID, q.StageID, q.PromptID)
			if checkErr != nil || waiting {
				return errors.New("could not confirm the answer with Stageflow")
			}
		}
		if err := h.st.CompleteQuestion(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
			return errStore
		}
		if answerErr != nil {
			return errors.New("the prompt closed, but Stageflow did not confirm this answer")
		}
		return nil
	})
}
