package proof

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

var ErrEvidence = errors.New("stored evidence does not match the approved delivery")

// PublicationEvidence reconstructs the same requests and budget as Runner.
// Retired tries spend budget but are never used as evidence of success.
func PublicationEvidence(ctx context.Context, sf *stageflow.Client, t store.Task, p Plan, steps []store.Step) (string, error) {
	// Owner grants (ADR-0020) raise the bound by the attempts recorded in
	// grant steps, which must match the task's count.
	granted := GrantedTotal(steps)
	budget := p.Budget + granted
	if t.Round < 1 || t.Round > budget || t.Verdict != "approve" || t.AttemptsUsed > budget || granted != t.Granted {
		return "", ErrEvidence
	}
	remaining := p.Budget
	for _, s := range steps {
		if s.Name == "grant" && (s.Round < 1 || s.Round > t.Round || s.Attempts != 1 || s.Status != "succeeded") {
			return "", ErrEvidence
		}
		if s.Name != "implement" && s.Name != "review" {
			continue
		}
		if s.Round < 1 || s.Round > t.Round || s.Attempts < 0 {
			return "", ErrEvidence
		}
		if !Retired(s) && s.ID != FindStep(steps, s.Round, s.Name).ID {
			return "", ErrEvidence
		}
	}
	sha, previous, feedback, checkout, reviewed := p.BaseSHA, "", "", "", ""
	for round := 1; round <= t.Round; round++ {
		remaining += Granted(steps, round)
		for _, s := range steps {
			if s.Round == round && s.Name == "implement" && Retired(s) {
				remaining -= s.Attempts
			}
		}
		impl := FindStep(steps, round, "implement")
		extra := map[string]any{}
		if previous != "" {
			extra["feedback"] = feedback
		}
		work, err := Recheck(ctx, sf, t, p, impl, sha, remaining, extra)
		if err != nil {
			return "", err
		}
		acceptance := FindStep(steps, round, "acceptance")
		if work.Acceptance != "passed" || !commitID.MatchString(work.Candidate) || work.Candidate != work.Checked || acceptance.RunID != impl.RunID || acceptance.Status != "passed" || acceptance.Outcome != "passed" || acceptance.FinishedAt == nil {
			return "", ErrEvidence
		}
		remaining -= impl.Attempts
		if remaining < 0 {
			return "", ErrEvidence
		}
		sha = work.Candidate
		extra = map[string]any{"candidate": sha, "implementation_run": impl.RunID, "attempt": work.Attempt}
		if previous != "" {
			extra["previous_review"] = previous
			extra["implementer_claims"] = work.Summary
		}
		ReviewInput(p, extra, reviewed, feedback, remaining)
		review := FindStep(steps, round, "review")
		decision, err := Recheck(ctx, sf, t, p, review, sha, remaining, extra)
		if err != nil {
			return "", err
		}
		if decision.Reviewed != sha {
			return "", ErrEvidence
		}
		if round < t.Round {
			if decision.Verdict != "changes_requested" {
				return "", ErrEvidence
			}
		} else if decision.Verdict != t.Verdict || decision.Summary != t.Summary || decision.PRSummary != t.PRSummary || sha != t.Candidate || budget-remaining != t.AttemptsUsed {
			return "", ErrEvidence
		}
		previous, feedback, checkout, reviewed = review.RunID, decision.Summary, review.Checkout, sha
	}
	return checkout, nil
}

func Recheck(ctx context.Context, sf *stageflow.Client, t store.Task, p Plan, s store.Step, sha string, remaining int, extra map[string]any) (Receipt, error) {
	var saved Receipt
	suffix := fmt.Sprintf("%s-%d-%d", s.Name, s.Round, s.Try)
	if s.Status != "succeeded" || s.FinishedAt == nil || s.RunID == "" || s.Attempts < 1 ||
		s.StageflowTaskID != fmt.Sprintf("frosty-%d-%s", t.ID, suffix) || s.Checkout != fmt.Sprintf(".frosty/%d/%s", t.ID, suffix) ||
		json.Unmarshal([]byte(s.Outcome), &saved) != nil || saved.Attempt < 1 {
		return Receipt{}, ErrEvidence
	}
	// Recognize a missing run before retry sanitizes permanent rejections.
	missing := false
	run, err := stageflow.Retry(ctx, func() (stageflow.Run, error) {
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
		if s.Name == "replay_review" && saved.Approval == t.PlanDigest && saved.Reviewed == sha && saved.RunStatus == "failed" && saved.Acceptance == "failed" && (saved.Verdict == "changes_requested" || saved.Verdict == "needs_scope") {
			return saved, nil
		}
		if saved.Approval != t.PlanDigest || saved.RunStatus != "succeeded" || saved.Verification != "passed" || saved.EnvelopeStatus != "success" {
			return Receipt{}, ErrEvidence
		}
		if s.Name == "implement" {
			if s.Attempts > remaining || !commitID.MatchString(saved.Candidate) || saved.Candidate != saved.Checked || saved.Acceptance != "passed" {
				return Receipt{}, ErrEvidence
			}
		} else if saved.Reviewed != sha || s.Name == "replay_review" && saved.Acceptance != "passed" {
			return Receipt{}, ErrEvidence
		}
		return saved, nil
	}
	if err != nil {
		return Receipt{}, errors.New("could not re-read Stageflow run")
	}
	v, err := stageflow.Retry(ctx, func() (stageflow.Verification, error) {
		return sf.Verification(ctx, s.RunID, StageID(s.Name))
	})
	if err != nil {
		return Receipt{}, errors.New("could not re-read Stageflow verification")
	}
	if len(v.Attempts) != s.Attempts || run.Status != "succeeded" && s.Name != "replay_review" {
		return Receipt{}, ErrEvidence
	}
	req, err := Request(p, t.PlanDigest, run.ProjectRoot, s, sha, remaining, extra)
	if err != nil {
		return Receipt{}, ErrEvidence
	}
	if saved.GitIdentity != (stageflow.GitIdentity{}) {
		req.Task.GitIdentity = &saved.GitIdentity
	}
	live, err := verifiedReceipt(s, req, remaining, run, v)
	if err != nil {
		return Receipt{}, err
	}
	// Slice 4 receipts predate the explicit proof fields. Fill them only from a
	// successful, matching live run. The artifact was copied before Host cleanup.
	if saved.Approval == "" && saved.RunStatus == "" && saved.Checked == "" && saved.Reviewed == "" && saved.Verification == "" && saved.EnvelopeStatus == "" {
		saved.Approval, saved.RunStatus, saved.Verification, saved.EnvelopeStatus = live.Approval, live.RunStatus, live.Verification, live.EnvelopeStatus
		saved.Checked, saved.Reviewed = live.Checked, live.Reviewed
	}
	live.PRSummary = saved.PRSummary
	if saved != live {
		return Receipt{}, ErrEvidence
	}
	return saved, nil
}

func FindStep(steps []store.Step, round int, name string) store.Step {
	for i := len(steps) - 1; i >= 0; i-- {
		s := steps[i]
		if s.Round == round && s.Name == name {
			return s
		}
	}
	return store.Step{}
}

func Retired(step store.Step) bool {
	return step.FinishedAt != nil && step.Status == "failed" && step.Outcome == ""
}
