package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

var errEvidence = errors.New("stored evidence does not match the approved delivery")

// PublicationEvidence reconstructs the same requests and budget as Runner.
// Retired tries spend budget but are never used as evidence of success.
func PublicationEvidence(ctx context.Context, sf *stageflow.Client, t store.Task, p Plan, steps []store.Step) (string, error) {
	if t.Round < 1 || t.Round > p.Budget || t.Verdict != "approve" || t.AttemptsUsed > p.Budget {
		return "", errEvidence
	}
	remaining := p.Budget
	for _, s := range steps {
		if s.Name != "implement" && s.Name != "review" {
			continue
		}
		if s.Round < 1 || s.Round > t.Round || s.Attempts < 0 {
			return "", errEvidence
		}
		if !retired(s) && s.ID != findStep(steps, s.Round, s.Name).ID {
			return "", errEvidence
		}
	}
	sha, previous, feedback, checkout := p.BaseSHA, "", "", ""
	for round := 1; round <= t.Round; round++ {
		for _, s := range steps {
			if s.Round == round && s.Name == "implement" && retired(s) {
				remaining -= s.Attempts
			}
		}
		impl := findStep(steps, round, "implement")
		extra := map[string]any{}
		if previous != "" {
			extra["feedback"] = feedback
		}
		work, err := recheck(ctx, sf, t, p, impl, sha, remaining, extra)
		if err != nil {
			return "", err
		}
		acceptance := findStep(steps, round, "acceptance")
		if work.Acceptance != "passed" || !commitID.MatchString(work.Candidate) || work.Candidate != work.Checked || acceptance.RunID != impl.RunID || acceptance.Status != "passed" || acceptance.Outcome != "passed" || acceptance.FinishedAt == nil {
			return "", errEvidence
		}
		remaining -= impl.Attempts
		if remaining < 0 {
			return "", errEvidence
		}
		sha = work.Candidate
		extra = map[string]any{"candidate": sha, "implementation_run": impl.RunID, "attempt": work.Attempt}
		if previous != "" {
			extra["previous_review"] = previous
			extra["implementer_claims"] = work.Summary
		}
		review := findStep(steps, round, "review")
		decision, err := recheck(ctx, sf, t, p, review, sha, remaining, extra)
		if err != nil {
			return "", err
		}
		if decision.Reviewed != sha {
			return "", errEvidence
		}
		if round < t.Round {
			if decision.Verdict != "changes_requested" {
				return "", errEvidence
			}
		} else if decision.Verdict != t.Verdict || decision.Summary != t.Summary || decision.PRSummary != t.PRSummary || sha != t.Candidate || p.Budget-remaining != t.AttemptsUsed {
			return "", errEvidence
		}
		previous, feedback, checkout = review.RunID, decision.Summary, review.Checkout
	}
	return checkout, nil
}

func recheck(ctx context.Context, sf *stageflow.Client, t store.Task, p Plan, s store.Step, sha string, remaining int, extra map[string]any) (receipt, error) {
	var saved receipt
	suffix := fmt.Sprintf("%s-%d-%d", s.Name, s.Round, s.Try)
	if s.Status != "succeeded" || s.FinishedAt == nil || s.RunID == "" || s.Attempts < 1 ||
		s.StageflowTaskID != fmt.Sprintf("frosty-%d-%s", t.ID, suffix) || s.Checkout != fmt.Sprintf(".frosty/%d/%s", t.ID, suffix) ||
		json.Unmarshal([]byte(s.Outcome), &saved) != nil || saved.Attempt < 1 {
		return receipt{}, errEvidence
	}
	// Recognize a missing run before retry sanitizes permanent rejections.
	missing := false
	run, err := retry(ctx, func() (stageflow.Run, error) {
		run, err := sf.GetRun(ctx, s.RunID)
		var rejected *stageflow.Rejection
		if errors.As(err, &rejected) && rejected.Status == 404 {
			missing = true
			return stageflow.Run{}, nil
		}
		return run, err
	})
	if missing {
		// Only receipts that recorded the full proof can outlive their runs.
		if saved.Approval != t.PlanDigest || saved.RunStatus != "succeeded" || saved.Verification != "passed" || saved.EnvelopeStatus != "success" {
			return receipt{}, errEvidence
		}
		return saved, nil
	}
	if err != nil {
		return receipt{}, errors.New("could not re-read Stageflow run")
	}
	v, err := retry(ctx, func() (stageflow.Verification, error) {
		return sf.Verification(ctx, s.RunID, s.Name)
	})
	if err != nil {
		return receipt{}, errors.New("could not re-read Stageflow verification")
	}
	if len(v.Attempts) != s.Attempts || run.Status != "succeeded" {
		return receipt{}, errEvidence
	}
	req, err := request(p, t.PlanDigest, run.ProjectRoot, s, sha, remaining, extra)
	if err != nil {
		return receipt{}, errEvidence
	}
	live, err := verifiedReceipt(s, req, remaining, run, v)
	if err != nil {
		return receipt{}, err
	}
	// Slice 4 receipts predate the explicit proof fields. Fill them only from a
	// successful, matching live run. The artifact was copied before Host cleanup.
	if saved.Approval == "" && saved.RunStatus == "" && saved.Checked == "" && saved.Reviewed == "" && saved.Verification == "" && saved.EnvelopeStatus == "" {
		saved.Approval, saved.RunStatus, saved.Verification, saved.EnvelopeStatus = live.Approval, live.RunStatus, live.Verification, live.EnvelopeStatus
		saved.Checked, saved.Reviewed = live.Checked, live.Reviewed
	}
	live.PRSummary = saved.PRSummary
	if saved != live {
		return receipt{}, errEvidence
	}
	return saved, nil
}
