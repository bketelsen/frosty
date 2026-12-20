package proof

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

func Request(p Plan, approval, root string, step store.Step, sha string, remaining int, extra map[string]any) (stageflow.StartRequest, error) {
	var req stageflow.StartRequest
	body, err := digest.Canonical(p)
	if err != nil {
		return req, err
	}
	var input map[string]any
	if err = json.Unmarshal(body, &input); err != nil {
		return req, err
	}
	input["approval"] = approval
	for k, v := range extra {
		input[k] = v
	}
	req = stageflow.StartRequest{ProjectRoot: root, Checkout: step.Checkout, GitSHA: sha, Task: stageflow.Task{ID: step.StageflowTaskID, Input: input}}
	params := p.Params(remaining)
	params.UpdatePR = input["mode"] == "update-pr"
	if step.Name == "implement" {
		req.Task.Goal = "Implement the approved specification."
		req.Pipeline, err = pipelines.Implement(params)
	} else {
		req.Task.Goal = "Review the candidate against the approved spec."
		if step.Name == "replay_review" {
			req.Pipeline, err = pipelines.ReplayReview(params)
		} else {
			req.Pipeline, err = pipelines.Review(params)
		}
	}
	return req, err
}

func matches(a, b any) bool {
	left, err := digest.Canonical(a)
	if err != nil {
		return false
	}
	right, err := digest.Canonical(b)
	return err == nil && bytes.Equal(left, right)
}

func verifyManifest(run stageflow.Run, id string, req stageflow.StartRequest) error {
	if run.ID != id || run.TaskID != req.Task.ID || run.ProjectRoot != req.ProjectRoot || !matches(run.Manifest.PipelineBody, req.Pipeline) {
		return errors.New("the Stageflow run or pipeline differs from the approved request")
	}
	body := []byte(run.Manifest.TaskBody)
	var task map[string]any
	if fmt.Sprintf("%x", sha256.Sum256(body)) != run.Manifest.TaskSHA256 || yaml.Unmarshal(body, &task) != nil || !matches(task, req.Task) {
		return errors.New("the Stageflow task differs from the approved request or was redacted")
	}
	return nil
}

var commitID = regexp.MustCompile("^[0-9a-f]{40}$")

func candidate(a stageflow.Attempt) (string, error) {
	sha, ok := a.PassedStdout("candidate")
	checked, passed := a.PassedStdout("checked")
	if !ok || !passed || !commitID.MatchString(sha) || sha != checked {
		return "", errors.New("candidate and checked commit do not match")
	}
	for _, id := range []string{"changes", "acceptance"} {
		if _, ok := a.PassedStdout(id); !ok {
			return "", errors.New("missing passed " + id + " check")
		}
	}
	return sha, nil
}

// Stored in Step.Outcome before advancing the task. Replaying these receipts
// after a restart doesn't depend on the Host retaining old artifacts.
type Receipt struct {
	// Preserve the exact task for pre-push manifest checks across restarts.
	GitIdentity    stageflow.GitIdentity `json:"git_identity,omitzero"`
	Approval       string                `json:"approval,omitempty"`
	Checked        string                `json:"checked,omitempty"`
	Reviewed       string                `json:"reviewed,omitempty"`
	RunStatus      string                `json:"run_status,omitempty"`
	Verification   string                `json:"verification,omitempty"`
	EnvelopeStatus string                `json:"envelope_status,omitempty"`

	Attempt    int    `json:"attempt"`
	Candidate  string `json:"candidate,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	PRSummary  string `json:"pr_summary,omitempty"`
	Acceptance string `json:"acceptance,omitempty"`
	// Workflows lists the candidate's changes under .github/workflows, one
	// per line, read from the implement pipeline's changes check (ADR-0018).
	// A string keeps Receipt comparable.
	Workflows string `json:"workflows,omitempty"`
}

// verifiedReceipt is shared by the runner and the pre-push recheck. It only
// needs the run projection and verification, never an expiring artifact.
func verifiedReceipt(step store.Step, req stageflow.StartRequest, remaining int, run stageflow.Run, v stageflow.Verification) (Receipt, error) {
	var out Receipt
	if err := verifyManifest(run, step.RunID, req); err != nil {
		return out, err
	}
	if req.Task.GitIdentity != nil {
		out.GitIdentity = *req.Task.GitIdentity
	}
	a, ok := v.Latest()
	if !ok || a.Attempt < 1 {
		return out, errors.New("missing Stageflow verification attempts")
	}
	out.Attempt = a.Attempt
	if step.Name == "replay_review" {
		decision, err := ReplayDecision(a, req.GitSHA, run.Status)
		if err != nil {
			return out, err
		}
		if run.Status == "failed" {
			decision.GitIdentity = out.GitIdentity
			decision.Approval, _ = req.Task.Input["approval"].(string)
			return decision, nil
		}
		out.Acceptance = decision.Acceptance
	}
	if step.Name == "implement" {
		if step.Attempts > remaining {
			return out, errors.New("implementation attempts exceed the approved budget")
		}
		for _, check := range a.Checks {
			if check.ID == "acceptance" {
				out.Acceptance = check.Status
			}
		}
		if run.Status == "failed" && a.Outcome == "failed" && step.Attempts == remaining {
			return out, nil // Retain failed acceptance and account for every repair.
		}
	}
	if run.Status != "succeeded" || a.Outcome != "passed" || len(run.Stages) != 1 || run.Stages[0].ID != StageID(step.Name) || run.Stages[0].Envelope == nil || run.Stages[0].Envelope.Status != "success" {
		return out, errors.New("the Stageflow run, verification or envelope did not succeed")
	}
	env := run.Stages[0].Envelope
	out.Approval, _ = req.Task.Input["approval"].(string)
	out.RunStatus, out.Verification, out.EnvelopeStatus = run.Status, a.Outcome, env.Status
	out.Summary = redact.Scrub(env.Summary)
	if step.Name == "implement" {
		sha, err := candidate(a)
		out.Candidate, out.Checked = sha, sha
		changes, _ := a.PassedStdout("changes")
		out.Workflows = strings.Join(WorkflowPaths(changes), "\n")
		return out, err
	}
	reviewed, ok := a.PassedStdout("reviewed")
	if !ok || reviewed != req.GitSHA {
		return out, errors.New("reviewed commit differs from candidate")
	}
	out.Reviewed = reviewed
	out.Verdict, _ = env.Payload["verdict"].(string)
	if step.Name == "pr_review" {
		switch out.Verdict {
		case "approve", "changes_requested", "needs_context":
			return out, nil
		default:
			return out, errors.New("invalid advisory verdict")
		}
	}
	switch out.Verdict {
	case "approve", "changes_requested", "needs_scope":
	default:
		return out, errors.New("invalid review verdict")
	}
	return out, nil
}

func Evidence(ctx context.Context, sf *stageflow.Client, step store.Step, req stageflow.StartRequest, remaining int, run stageflow.Run, v stageflow.Verification) (Receipt, error) {
	out, err := verifiedReceipt(step, req, remaining, run, v)
	if err != nil || run.Status != "succeeded" {
		return out, err
	}
	env, err := stageflow.Retry(ctx, func() (stageflow.Envelope, error) {
		return sf.Envelope(ctx, step.RunID, StageID(step.Name), out.Attempt)
	})
	if err != nil {
		return out, err
	}
	if env.Status != "success" || !matches(env, run.Stages[0].Envelope) {
		return out, errors.New("latest attempt does not match the successful envelope")
	}
	if step.Name == "implement" || step.Name == "pr_review" {
		return out, nil
	}
	path := fmt.Sprintf("stages/review/attempts/%d/artifacts/pr-summary.md", out.Attempt)
	if slices.Contains(env.Artifacts, path) {
		summary, err := stageflow.Retry(ctx, func() (string, error) { return sf.Artifact(ctx, step.RunID, path) })
		if err != nil {
			return out, err
		}
		out.PRSummary = redact.Scrub(summary)
	}
	return out, nil
}

func StageID(name string) string {
	if name == "replay_review" || name == "pr_review" {
		return "review"
	}
	return name
}

// A failed clean check leaves no stored envelope. Only recover feedback,
// never an approval, from the decision check in that same attempt.
func ReplayDecision(a stageflow.Attempt, sha, status string) (Receipt, error) {
	var out Receipt
	reviewed, ok := a.PassedStdout("reviewed")
	if !ok || reviewed != sha {
		return out, errors.New("replay review does not match candidate")
	}
	out.Reviewed, out.Attempt, out.RunStatus, out.Verification = reviewed, a.Attempt, status, a.Outcome
	for _, c := range a.Checks {
		if c.ID != "acceptance" {
			continue
		}
		out.Acceptance = c.Status
		if status == "succeeded" && c.Status == "passed" {
			return out, nil
		}
		if status != "failed" || c.Status != "failed" || a.Outcome != "failed" {
			break
		}
		raw, passed := a.PassedStdout("decision")
		var env stageflow.Envelope
		if !passed || json.Unmarshal([]byte(raw), &env) != nil || env.Status != "success" {
			break
		}
		out.Verdict = "changes_requested"
		if env.Payload["verdict"] == "needs_scope" {
			out.Verdict = "needs_scope"
		}
		out.Summary = redact.Scrub(strings.Join([]string{env.Summary, "Clean acceptance failed.", c.Stderr, c.Stdout}, "\n"))
		return out, nil
	}
	return out, errors.New("invalid replay acceptance evidence")
}
