package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

// Resolve the immutable review input with a read-only client. The worker
// never receives a GitHub mutation client or any fork-supplied remote URL.
func RequestPRReview(ctx context.Context, st *store.Store, gh ghread.Reader, repo string, n int, focus string) (int64, error) {
	repo, err := ghread.ValidRepo(repo)
	if err != nil || n < 1 || gh == nil || redact.Scrub(focus) != focus {
		return 0, errors.New("invalid advisory review request")
	}
	var pr struct {
		Number      int
		Title, Body string
		Head, Base  struct{ SHA, Ref string }
	}
	if _, err = gh.JSON(ctx, repo, fmt.Sprintf("/pulls/%d", n), nil, &pr); err != nil || pr.Number != n || !gitSHA.MatchString(pr.Head.SHA) || !gitSHA.MatchString(pr.Base.SHA) {
		return 0, errors.New("cannot resolve pull request")
	}
	target, _, err := st.Target(ctx, repo)
	if err != nil {
		return 0, err
	}
	return st.QueuePRReview(ctx, store.PRReview{
		Repo: repo, Number: n, Focus: focus, Reviewer: target.Reviewer,
		Title: redact.Scrub(pr.Title), Body: redact.Scrub(pr.Body), Branch: redact.Scrub(pr.Head.Ref),
		HeadSHA: pr.Head.SHA, BaseSHA: pr.Base.SHA,
	})
}

func (r *Runner) RunPRReview(ctx context.Context, id int64) error {
	v, err := r.Store.PRReview(ctx, id)
	if err != nil || v.Status != "running" {
		return err
	}
	err = r.reviewPR(ctx, &v)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		v.Summary = "Could not verify the advisory review."
		v.Verdict, v.Findings = "", ""
		return r.Store.FinishPRReview(ctx, v, "error")
	}
	return r.Store.FinishPRReview(ctx, v, "done")
}

func (r *Runner) reviewPR(ctx context.Context, v *store.PRReview) error {
	pipeline, err := pipelines.PRReview(v.Reviewer)
	if err != nil {
		return err
	}
	step := store.Step{Name: "pr_review", RunID: v.RunID, StartedAt: v.StartedAt,
		StageflowTaskID: fmt.Sprintf("frosty-%d-pr_review-1", v.ID), Checkout: fmt.Sprintf(".frosty/%d/pr_review-1", v.ID)}
	resume := v.MergeBase != ""
	if !resume {
		v.MergeBase, err = r.Mirrors.FetchPull(ctx, v.Repo, v.Number, v.BaseSHA, v.HeadSHA)
		if err != nil {
			return err
		}
		// Persist the input before start_run, so a lost reply or restart can
		// recover the same Host run even after the remote ref has moved.
		if err = r.Store.SavePRReviewRun(ctx, *v); err != nil {
			return err
		}
	}
	req := stageflow.StartRequest{
		ProjectRoot: r.ProjectRoot, Pipeline: pipeline, Checkout: step.Checkout, GitSHA: v.HeadSHA,
		Task: stageflow.Task{
			ID:   step.StageflowTaskID,
			Goal: fmt.Sprintf("Independently review %s#%d", v.Repo, v.Number),
			Input: map[string]any{
				"repo": v.Repo, "number": v.Number, "focus": v.Focus,
				"head": v.HeadSHA, "merge_base": v.MergeBase,
				"branch": redact.Untrusted(fmt.Sprintf("github:%s/pulls/%d", v.Repo, v.Number), v.Branch),
			},
		},
	}
	if step.RunID == "" {
		if err = r.start(ctx, nil, &step, Plan{Repo: v.Repo}, req, "", resume); err != nil {
			return err
		}
		v.RunID = step.RunID
		if err = r.Store.SavePRReviewRun(ctx, *v); err != nil {
			return err
		}
	}
	for {
		result, err := stageflow.Retry(ctx, func() (stageflow.WaitResult, error) { return r.SF.PollRun(ctx, v.RunID, "terminal") })
		if err != nil {
			return err
		}
		if result.Reason != "timeout" {
			break
		}
	}
	run, err := r.getRun(ctx, v.RunID)
	if err != nil {
		return err
	}
	checks, err := stageflow.Retry(ctx, func() (stageflow.Verification, error) { return r.SF.Verification(ctx, v.RunID, "review") })
	if err != nil {
		return err
	}
	receipt, err := proof.Evidence(ctx, r.SF, step, req, 0, run, checks)
	if err != nil {
		return err
	}
	v.Verdict, v.Summary = receipt.Verdict, receipt.Summary
	// The reference prompt asks for findings in summary. Preserve any
	// separately supplied structured findings as well.
	if findings := run.Stages[0].Envelope.Payload["findings"]; findings != nil {
		raw, err := json.Marshal(findings)
		if err != nil {
			return err
		}
		v.Findings, _, err = redact.ScrubJSON(raw)
		return err
	}
	v.Findings = v.Summary
	return nil
}
