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
