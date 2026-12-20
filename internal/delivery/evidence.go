package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

func request(p Plan, approval, root string, step store.Step, sha string, remaining int, extra map[string]any) (stageflow.StartRequest, error) {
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
	if step.Name == "implement" {
		req.Task.Goal = "Implement the approved specification."
		req.Pipeline, err = pipelines.Implement(p.params(remaining))
	} else {
		req.Task.Goal = "Review the candidate against the approved spec."
		req.Pipeline, err = pipelines.Review(p.params(remaining))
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
		return errors.New("Stageflow run or pipeline differs from the approved request")
	}
	body := []byte(run.Manifest.TaskBody)
	var task map[string]any
	if fmt.Sprintf("%x", sha256.Sum256(body)) != run.Manifest.TaskSHA256 || yaml.Unmarshal(body, &task) != nil || !matches(task, req.Task) {
		return errors.New("Stageflow task differs from the approved request or was redacted")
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
type receipt struct {
	Approval       string `json:"approval,omitempty"`
	Checked        string `json:"checked,omitempty"`
	Reviewed       string `json:"reviewed,omitempty"`
	RunStatus      string `json:"run_status,omitempty"`
	Verification   string `json:"verification,omitempty"`
	EnvelopeStatus string `json:"envelope_status,omitempty"`

	Attempt    int    `json:"attempt"`
	Candidate  string `json:"candidate,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	PRSummary  string `json:"pr_summary,omitempty"`
	Acceptance string `json:"acceptance,omitempty"`
}

// verifiedReceipt is shared by the runner and the pre-push recheck. It only
// needs the run projection and verification, never an expiring artifact.
func verifiedReceipt(step store.Step, req stageflow.StartRequest, remaining int, run stageflow.Run, v stageflow.Verification) (receipt, error) {
	var out receipt
	if err := verifyManifest(run, step.RunID, req); err != nil {
		return out, err
	}
	a, ok := v.Latest()
	if !ok || a.Attempt < 1 {
		return out, errors.New("missing Stageflow verification attempts")
	}
	out.Attempt = a.Attempt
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
	if run.Status != "succeeded" || a.Outcome != "passed" || len(run.Stages) != 1 || run.Stages[0].ID != step.Name || run.Stages[0].Envelope == nil || run.Stages[0].Envelope.Status != "success" {
		return out, errors.New("Stageflow run, verification or envelope did not succeed")
	}
	env := run.Stages[0].Envelope
	out.Approval, _ = req.Task.Input["approval"].(string)
	out.RunStatus, out.Verification, out.EnvelopeStatus = run.Status, a.Outcome, env.Status
	out.Summary = redact.Scrub(env.Summary)
	if step.Name == "implement" {
		sha, err := candidate(a)
		out.Candidate, out.Checked = sha, sha
		return out, err
	}
	reviewed, ok := a.PassedStdout("reviewed")
	if !ok || reviewed != req.GitSHA {
		return out, errors.New("reviewed commit differs from candidate")
	}
	out.Reviewed = reviewed
	out.Verdict, _ = env.Payload["verdict"].(string)
	switch out.Verdict {
	case "approve", "changes_requested", "needs_scope":
	default:
		return out, errors.New("invalid review verdict")
	}
	return out, nil
}

func (r *Runner) evidence(ctx context.Context, step store.Step, req stageflow.StartRequest, remaining int, run stageflow.Run, v stageflow.Verification) (receipt, error) {
	out, err := verifiedReceipt(step, req, remaining, run, v)
	if err != nil || run.Status != "succeeded" {
		return out, err
	}
	env, err := retry(ctx, func() (stageflow.Envelope, error) { return r.SF.Envelope(ctx, step.RunID, step.Name, out.Attempt) })
	if err != nil {
		return out, err
	}
	if env.Status != "success" || !matches(env, run.Stages[0].Envelope) {
		return out, errors.New("latest attempt does not match the successful envelope")
	}
	if step.Name == "implement" {
		return out, nil
	}
	path := fmt.Sprintf("stages/review/attempts/%d/artifacts/pr-summary.md", out.Attempt)
	if slices.Contains(env.Artifacts, path) {
		summary, err := retry(ctx, func() (string, error) { return r.SF.Artifact(ctx, step.RunID, path) })
		if err != nil {
			return out, err
		}
		out.PRSummary = redact.Scrub(summary)
	}
	return out, nil
}
