package delivery

import (
	"context"
	"errors"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

var errQuestion = errors.New("waiting for an operator answer")

func waiting(w stageflow.WaitResult) bool {
	if w.Reason == "waiting" || w.Run.Status == "waiting" || w.Run.WaitingStageID != "" || w.Run.WaitingPromptID != "" {
		return true
	}
	for _, s := range w.Run.Stages {
		if s.Status == "waiting_for_input" {
			return true
		}
	}
	return false
}

// These pipelines have a single stage. Leave its step open so answering
// resumes the same run without preparing a checkout or spending another try.
func (r *Runner) recordQuestion(ctx context.Context, step store.Step) error {
	gates, err := stageflow.Retry(ctx, func() ([]stageflow.Gate, error) { return r.SF.ListWaiting(ctx, step.RunID) })
	if err != nil {
		return err
	}
	if len(gates) != 1 || gates[0].StageID != proof.StageID(step.Name) {
		return errors.New("unexpected Stageflow gate")
	}
	g := gates[0]
	p := g.Prompt
	q := store.Question{RunID: g.RunID, TaskID: step.TaskID, StageID: g.StageID, PromptID: p.ID, Kind: p.Kind, Message: p.Message}
	switch q.Kind {
	case "free_text", "confirm", "artifact_backed":
	case "multi_question":
		if len(p.Questions) == 0 {
			return errors.New("empty stage question")
		}
		seen := map[string]bool{}
		for _, sub := range p.Questions {
			if sub.ID == "" || seen[sub.ID] || sub.Kind != "free_text" && sub.Kind != "confirm" {
				return errors.New("invalid stage sub-question")
			}
			seen[sub.ID] = true
			q.SubQuestions = append(q.SubQuestions, store.SubQuestion{ID: sub.ID, Kind: sub.Kind, Message: sub.Message})
		}
	default:
		return errors.New("unsupported Stageflow gate")
	}
	if err = r.Store.RecordQuestion(ctx, q); err != nil {
		return err
	}
	return errQuestion
}
