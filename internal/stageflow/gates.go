package stageflow

import (
	"context"
	"errors"
	"strings"

	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/redact"
)

type Prompt struct {
	ID, Kind, Message string
	Questions         []Prompt
	Artifacts         []string
}

type Gate struct {
	RunID     string   `json:"runId"`
	StageID   string   `json:"stageId"`
	Prompt    Prompt   `json:"pending_prompt"`
	PromptID  string   `json:"waiting_prompt_id"`
	Kind      string   `json:"waiting_kind"`
	Summary   string   `json:"waiting_summary"`
	Questions []Prompt `json:"waiting_questions"`
}

func (c *Client) ListWaiting(ctx context.Context, id string) ([]Gate, error) {
	var out struct{ Waiting []Gate }
	if err := c.call(ctx, "list_waiting", map[string]string{"runId": id, "detail": "full"}, &out); err != nil {
		return nil, err
	}
	for i := range out.Waiting {
		g := &out.Waiting[i]
		p := &g.Prompt
		if p.ID == "" {
			p.ID = g.PromptID
		}
		if p.Kind == "" {
			p.Kind = g.Kind
		}
		if p.Message == "" {
			p.Message = g.Summary
		}
		if len(p.Questions) == 0 {
			p.Questions = g.Questions
		}
		if g.RunID != id || g.StageID == "" || p.ID == "" || p.ID != redact.Scrub(c.redact(p.ID)) || g.PromptID != "" && g.PromptID != p.ID || g.Kind != "" && g.Kind != p.Kind {
			return nil, errors.New("inconsistent waiting prompt")
		}
		if len(p.Artifacts) > 0 {
			p.Message += "\n" + strings.Join(p.Artifacts, "\n")
		}
		p.Message = redact.Scrub(c.redact(p.Message))
		for j := range p.Questions {
			sub := &p.Questions[j]
			sub.Message = redact.Scrub(c.redact(sub.Message))
			if sub.ID != redact.Scrub(c.redact(sub.ID)) {
				return nil, errors.New("invalid sub-question ID")
			}
		}
	}
	return out.Waiting, nil
}

type SubAnswer struct {
	Kind     string `json:"kind"`
	Text     string `json:"text,omitempty"`
	Decision string `json:"decision,omitempty"`
}

type Answer struct {
	PromptID string               `json:"promptId"`
	Kind     string               `json:"kind"`
	Text     string               `json:"text,omitempty"`
	Decision string               `json:"decision,omitempty"`
	Answers  map[string]SubAnswer `json:"answers,omitempty"`
}

const MaxAnswerBytes = 64 << 10

func (c *Client) AnswerGate(ctx context.Context, run, stage string, answer Answer) error {
	b, err := digest.Canonical(answer)
	if err != nil || len(b) > MaxAnswerBytes {
		return errors.New("invalid or oversized answer")
	}
	var reply struct{ OK bool }
	if err = c.call(ctx, "answer_gate", map[string]any{"runId": run, "stageId": stage, "answer": answer}, &reply); err != nil {
		return err
	}
	if !reply.OK {
		return errors.New("unconfirmed gate answer")
	}
	return nil
}

// CheckPrompt is read-only. A failed lookup is not evidence that an
// operator answered. A terminal run may still project its old gate.
func (c *Client) CheckPrompt(ctx context.Context, runID, stageID, promptID string) (waiting bool, stopped string, err error) {
	run, err := c.GetRun(ctx, runID)
	if err != nil {
		var rejected *Rejection
		if errors.As(err, &rejected) && rejected.Status == 404 {
			return false, "gone", nil
		}
		return false, "", err
	}
	if run.ID != runID {
		return false, "", errors.New("unexpected Stageflow run")
	}
	switch run.Status {
	case "succeeded", "failed", "cancelled", "interrupted":
		return false, run.Status, nil
	case "running", "waiting", "queued", "created":
	default:
		return false, "", errors.New("unknown Stageflow run status")
	}
	for _, stage := range run.Stages {
		if stage.Status == "interrupted" {
			return false, "interrupted", nil
		}
	}
	gates, err := c.ListWaiting(ctx, runID)
	if err != nil {
		return false, "", err
	}
	for _, g := range gates {
		if g.StageID == stageID && g.Prompt.ID == promptID {
			return true, "", nil
		}
	}
	return false, "", nil
}
