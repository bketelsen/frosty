package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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
	changes, unsubscribe := r.Store.Changes()
	defer unsubscribe()
	v, err := r.Store.PRReview(ctx, id)
	if err != nil {
		return err
	}
	if v.Status == "cancelling" {
		return r.finishStoppedReview(ctx, v)
	}
	if v.Status != "running" {
		return nil
	}

	// Interrupt fetch, capacity backoff and long polls on a durable Stop.
	// Shutdown alone leaves the review resumable.
	work, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-work.Done():
				return
			case <-changes:
				current, e := r.Store.PRReview(work, id)
				if e == nil && current.Status != "running" {
					cancel()
					return
				}
			}
		}
	}()
	err = r.reviewPR(work, &v)
	cancel()
	<-done
	if ctx.Err() != nil {
		return ctx.Err()
	}
	current, readErr := r.Store.PRReview(ctx, id)
	if readErr != nil {
		return readErr
	}
	if current.Status == "cancelling" {
		// A Stop can win the race to persist a start_run reply.
		if v.RunID != "" {
			current.RunID = v.RunID
		}
		return r.finishStoppedReview(ctx, current)
	}
	if err != nil {
		v.Error = reviewFailure(err)
		return r.finishStoppedReview(ctx, v)
	}
	return r.Store.FinishPRReview(ctx, v, "done")
}

// reviewFailure is the short, scrubbed reason shown on a failed review's page.
func reviewFailure(err error) string {
	var rejected *stageflow.Rejection
	reason := err.Error()
	if errors.As(err, &rejected) {
		reason = "Stageflow returned an error: " + reason
	}
	reason = redact.Scrub(reason)
	if len(reason) > 300 {
		reason = strings.ToValidUTF8(reason[:300], "") + "…"
	}
	return reason
}

func (r *Runner) cancelReviewRun(ctx context.Context, id, reason string) error {
	run, err := r.SF.GetRun(ctx, id)
	if err == nil && (run.Status == "succeeded" || run.Status == "failed" || run.Status == "cancelled") {
		return nil
	}
	err = r.SF.CancelRun(ctx, id, reason)
	var rejected *stageflow.Rejection
	if errors.As(err, &rejected) && (rejected.Status == 404 || rejected.Status == 409) {
		return nil
	}
	return err
}

func reviewStep(v store.PRReview) store.Step {
	return store.Step{
		Name: "pr_review", RunID: v.RunID, StartedAt: v.StartedAt,
		StageflowTaskID: fmt.Sprintf("frosty-%d-pr_review-1", v.ID),
		Checkout:        fmt.Sprintf(".frosty/%d/pr_review-1", v.ID),
	}
}

// Neither a Stop nor a verification error can release capacity while
// the Host still owns the run. Unconfirmed cancellation is retried by
// the scheduler, including after a restart.
func (r *Runner) finishStoppedReview(ctx context.Context, v store.PRReview) error {
	status, reason := "error", "advisory review failed"
	if v.Status == "cancelling" {
		status, reason = "cancelled", "advisory review stopped"
	} else {
		v.Summary = "Could not verify the advisory review."
		v.Verdict, v.Findings = "", ""
	}
	if v.RunID == "" && v.MergeBase != "" {
		// As for delivery steps, allow an in-flight start to appear after
		// the request was cancelled or the service restarted.
		id, found, err := r.findRun(ctx, reviewStep(v))
		if err != nil {
			return err
		}
		if !found && status == "cancelled" && time.Since(v.StopRequestedAt) < 2*time.Minute {
			return errors.New("waiting for advisory review dispatch to settle")
		}
		v.RunID = id
	}
	if v.RunID != "" {
		if err := r.cancelReviewRun(ctx, v.RunID, reason); err != nil {
			return err
		}
	}
	return r.Store.FinishPRReview(ctx, v, status)
}

func (r *Runner) reviewPR(ctx context.Context, v *store.PRReview) error {
	pipeline, err := pipelines.PRReview(v.Reviewer)
	if err != nil {
		return err
	}
	step := reviewStep(*v)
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
	req.Task.GitIdentity, err = r.gitIdentity(ctx, v.Repo)
	if err != nil {
		return err
	}
	if step.RunID == "" {
		if err = r.start(ctx, nil, &step, Plan{Repo: v.Repo, BaseSHA: v.BaseSHA}, req, "", resume); err != nil {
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
