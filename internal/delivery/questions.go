package delivery

import (
	"context"
	"errors"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

var errArtifactQuestion = errors.New("the stage asked an artifact-backed question, which Frosty cannot show yet")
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
	if len(gates) == 0 {
		return nil
	}
	if len(gates) != 1 || gates[0].StageID != proof.StageID(step.Name) {
		return errors.New("unexpected Stageflow gate")
	}
	g := gates[0]
	p := g.Prompt
	q := store.Question{RunID: g.RunID, TaskID: step.TaskID, StageID: g.StageID, PromptID: p.ID, Kind: p.Kind, Message: questionMessage(p.Message)}
	switch q.Kind {
	case "artifact_backed":
		return errArtifactQuestion
	case "free_text", "confirm":
	case "multi_question":
		if len(p.Questions) == 0 {
			return errors.New("empty stage question")
		}
		seen := map[string]bool{}
		for _, sub := range p.Questions {
			if sub.Kind == "artifact_backed" {
				return errArtifactQuestion
			}
			if sub.ID == "" || seen[sub.ID] || sub.Kind != "free_text" && sub.Kind != "confirm" {
				return errors.New("invalid stage sub-question")
			}
			seen[sub.ID] = true
			q.SubQuestions = append(q.SubQuestions, store.SubQuestion{ID: sub.ID, Kind: sub.Kind, Message: questionMessage(sub.Message)})
		}
	default:
		return errors.New("unsupported Stageflow gate")
	}
	if err = r.Store.RecordQuestion(ctx, q); err != nil {
		return err
	}
	return errQuestion
}

func (s *Scheduler) watchQuestions(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		questions, err := s.Store.OpenQuestions(ctx)
		if err != nil && s.Log != nil {
			s.Log.Warn("could not list stage questions")
		}
		var checks sync.WaitGroup
		for _, q := range questions {
			checks.Go(func() {
				check, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				err := s.reconcileQuestion(check, q)
				if err != nil && !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil && s.Log != nil {
					s.Log.Warn("could not reconcile stage question", "question", q.ID)
				}
			})
		}
		checks.Wait()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) reconcileQuestion(ctx context.Context, q store.Question) error {
	// A previous version may already have parked an unsupported gate.
	if q.Kind == "artifact_backed" {
		return s.Store.FailQuestion(ctx, q.ID, errArtifactQuestion.Error())
	}
	waiting, stopped, err := s.Runner.SF.CheckPrompt(ctx, q.RunID, q.StageID, q.PromptID)
	if err != nil || waiting {
		return err
	}
	if stopped != "" {
		return s.Store.FailQuestion(ctx, q.ID, "Stageflow run "+stopped+" while waiting for an answer")
	}
	return s.Store.CompleteQuestion(ctx, q.ID)
}

func questionMessage(message string) string {
	const limit = 16 << 10
	const marker = "\n[truncated]"
	if len(message) <= limit {
		return message
	}
	end := limit - len(marker)
	for !utf8.RuneStart(message[end]) {
		end--
	}
	return message[:end] + marker
}
