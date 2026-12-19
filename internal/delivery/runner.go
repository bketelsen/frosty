package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

type Runner struct {
	Store       *store.Store
	SF          *stageflow.Client
	Mirrors     *gitops.Mirrors
	Helper      gitops.Helper
	ProjectRoot string
	Log         *slog.Logger
	active      sync.Map
}

const WaitingForCapacity = "Waiting for Stageflow capacity"

func capacityError(err error) bool {
	var rejected *stageflow.Rejection
	return errors.As(err, &rejected) && (rejected.Code == "busy_capacity" || rejected.Code == "busy_caller_quota")
}

var errUnavailable = errors.New("Stageflow unavailable after 10 minutes")

// The retry window starts on failure. Healthy long polls can last for hours.
func retry[T any](ctx context.Context, call func() (T, error)) (T, error) {
	var zero T
	var deadline time.Time
	delay, capacityDelay := time.Second, 5*time.Second
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		v, err := call()
		if err == nil {
			return v, nil
		}
		if errors.Is(err, stageflow.ErrInvalidRequest) {
			return zero, err
		}
		var interrupted *stageflow.ErrInterrupted
		var rejected *stageflow.Rejection
		if errors.As(err, &interrupted) {
			return zero, errors.New("Stageflow was restarted and the run was interrupted")
		}
		if capacityError(err) {
			deadline, delay = time.Time{}, time.Second
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-time.After(capacityDelay):
			}
			capacityDelay = min(time.Minute, capacityDelay*2)
			continue
		}
		if errors.As(err, &rejected) && (rejected.Code == "busy_checkout" || rejected.Status < 500 && rejected.Status != 429) {
			return zero, errors.New("Stageflow rejected the request")
		}
		if deadline.IsZero() {
			deadline = time.Now().Add(10 * time.Minute)
		}
		left := time.Until(deadline)
		if left <= 0 {
			return zero, errUnavailable
		}
		select {
		case <-ctx.Done():
			return zero, ctx.Err()
		case <-time.After(min(left, delay)):
		}
		delay = min(30*time.Second, delay*2)
		if !time.Now().Before(deadline) {
			return zero, errUnavailable
		}
	}
}

func (r *Runner) Run(ctx context.Context, taskID int64) error {
	if _, busy := r.active.LoadOrStore(taskID, true); busy {
		return nil
	}
	defer r.active.Delete(taskID)
	changes, unsubscribe := r.Store.Changes()
	defer unsubscribe()
	t, err := r.Store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if t.Status == "queued" {
		now := time.Now().UTC()
		t.Status = "running"
		if t.StartedAt == nil {
			t.StartedAt = &now
		}
		if err = r.Store.UpdateTask(ctx, t); err != nil {
			return err
		}
	}
	if t.Status != "running" {
		return nil
	}
	// A worker shutdown leaves the remote run alone. Only persisted withdrawals
	// interrupt a long poll and request remote cancellation.
	work, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-work.Done():
				return
			case <-changes:
				current, err := r.Store.Task(work, taskID)
				if err == nil && current.Status == "withdrawn" {
					cancel()
					return
				}
			}
		}
	}()
	for {
		err = r.deliver(work, &t)
		if !errors.Is(err, errNewTry) {
			break
		}
	}
	cancel()
	<-stopped
	if ctx.Err() != nil {
		return ctx.Err()
	}
	current, readErr := r.Store.Task(ctx, taskID)
	if readErr != nil {
		return readErr
	}
	if current.Status == "withdrawn" {
		return r.cancelOpen(ctx, taskID)
	}
	if err != nil && current.Status == "running" {
		current.Status = "error"
		current.Error = redact.Scrub(err.Error())
		if saveErr := r.Store.UpdateTask(ctx, current); saveErr != nil {
			return saveErr
		}
	}
	return err
}

func (r *Runner) findRun(ctx context.Context, step store.Step) (string, bool, error) {
	var since time.Time
	if !step.StartedAt.IsZero() {
		since = step.StartedAt.Add(-5 * time.Minute)
	}
	pipeline := "frosty-dry-run"
	if step.Name == "review" {
		pipeline = "frosty-review"
	}
	return r.SF.FindRunByTaskID(ctx, step.StageflowTaskID, since, pipeline)
}

func (r *Runner) cancelOpen(ctx context.Context, id int64) error {
	steps, err := r.Store.Steps(ctx, id)
	if err != nil {
		return err
	}
	for _, step := range steps {
		if step.FinishedAt != nil {
			continue
		}
		if step.RunID == "" {
			step.RunID, _, err = r.findRun(ctx, step)
			if err != nil {
				return err
			}
		}
		if step.RunID == "" {
			// The cancelled start request may still be in flight on the Host.
			// Leave this step open so each scheduler pass checks again.
			if time.Since(step.StartedAt) < 2*time.Minute {
				continue
			}
			step.Outcome = "no run found after 2 minutes"
		} else {
			err = r.SF.CancelRun(ctx, step.RunID, "withdrawn by Brian")
			var rejected *stageflow.Rejection
			switch {
			case err == nil:
				step.Outcome = "Stageflow run cancelled"
			case errors.As(err, &rejected) && rejected.Status == 404:
				step.Outcome = "Stageflow run not found"
			case errors.As(err, &rejected) && rejected.Status == 409:
				step.Outcome = "Stageflow run already finished"
			default:
				return errors.New("Stageflow cancellation not confirmed")
			}
		}
		now := time.Now().UTC()
		step.Status = "withdrawn"
		step.FinishedAt = &now
		if _, err = r.Store.SaveStep(ctx, step); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) deliver(ctx context.Context, t *store.Task) error {
	p, err := StoredPlan(ctx, *t)
	if err != nil {
		return err
	}
	steps, err := r.Store.Steps(ctx, t.ID)
	if err != nil {
		return err
	}
	// Reconstruct the budget and checkout chain from completed steps, including
	// the case where Frosty stopped between saving a receipt and updating Task.
	remaining := p.Budget
	sha, source, feedback, previous := p.BaseSHA, "", "", ""
	for round := 1; remaining > 0; round++ {
		// A failed try without a receipt was retired on Retry. Only the
		// implementation history counts, never its acceptance copy or review.
		for _, step := range steps {
			if step.Round == round && step.Name == "implement" && retired(step) {
				remaining -= step.Attempts
			}
		}
		t.AttemptsUsed = p.Budget - remaining
		if remaining <= 0 {
			return r.finish(ctx, t, "budget_exhausted", "Implementation attempts exhausted")
		}
		extra := map[string]any{}
		if previous != "" {
			extra["feedback"] = feedback
		}
		impl, work, err := r.stage(ctx, t, p, steps, round, "implement", source, sha, remaining, extra)
		if err != nil {
			return err
		}
		remaining -= impl.Attempts
		t.Round, t.AttemptsUsed = round, p.Budget-remaining
		if findStep(steps, round, "acceptance").ID == 0 {
			t.Step = "acceptance"
			if err = r.Store.UpdateTask(ctx, *t); err != nil {
				return err
			}
			acceptance := impl
			acceptance.ID = 0
			acceptance.Name = "acceptance"
			acceptance.Outcome = work.Acceptance
			acceptance.Status = work.Acceptance
			if _, err = r.Store.SaveStep(ctx, acceptance); err != nil {
				return err
			}
		}
		if impl.Status == "failed" {
			return r.finish(ctx, t, "budget_exhausted", "Implementation verification failed")
		}
		sha, source = work.Candidate, impl.Checkout
		t.Candidate = sha
		extra = map[string]any{"candidate": sha, "implementation_run": impl.RunID, "attempt": work.Attempt}
		if previous != "" {
			extra["previous_review"] = previous
			extra["implementer_claims"] = work.Summary
		}
		review, decision, err := r.stage(ctx, t, p, steps, round, "review", source, sha, remaining, extra)
		if err != nil {
			return err
		}
		t.Verdict, t.Summary, t.PRSummary = decision.Verdict, decision.Summary, decision.PRSummary
		switch decision.Verdict {
		case "approve":
			return r.finish(ctx, t, "reviewed", "")
		case "needs_scope":
			return r.finish(ctx, t, "needs_scope", "")
		case "changes_requested":
			feedback, previous = decision.Summary, review.RunID
			t.Feedback = feedback
			if remaining == 0 {
				return r.finish(ctx, t, "budget_exhausted", "")
			}
		default:
			return errors.New("invalid saved review verdict")
		}
	}
	return errors.New("invalid implementation budget")
}

func (r *Runner) finish(ctx context.Context, t *store.Task, status, reason string) error {
	now := time.Now().UTC()
	t.Status, t.FinishedAt, t.Error = status, &now, reason
	return r.Store.UpdateTask(ctx, *t)
}

func findStep(steps []store.Step, round int, name string) store.Step {
	for i := len(steps) - 1; i >= 0; i-- {
		s := steps[i]
		if s.Round == round && s.Name == name {
			return s
		}
	}
	return store.Step{}
}

// Rebuild from persisted history after retiring a try. This is also the
// recovery path if the worker exits before creating its replacement.
var errNewTry = errors.New("start next try")

func retired(step store.Step) bool {
	return step.FinishedAt != nil && step.Status == "failed" && step.Outcome == ""
}

func (r *Runner) getRun(ctx context.Context, id string) (stageflow.Run, error) {
	return retry(ctx, func() (stageflow.Run, error) { return r.SF.GetRun(ctx, id) })
}

// A nil run means the current try is still active and should be waited on.
func (r *Runner) terminalOnRetry(ctx context.Context, step store.Step) (*stageflow.Run, error) {
	run, err := r.getRun(ctx, step.RunID)
	if err != nil {
		return nil, err
	}
	switch run.Status {
	case "succeeded", "failed", "cancelled":
		return &run, nil
	case "queued", "created", "running", "waiting", "interrupted":
	default:
		return nil, errors.New("unknown Stageflow run status")
	}
	interrupted := run.Status == "interrupted"
	for _, stage := range run.Stages {
		interrupted = interrupted || stage.Status == "interrupted"
	}
	if !interrupted {
		return nil, nil
	}
	_, err = retry(ctx, func() (struct{}, error) {
		err := r.SF.CancelRun(ctx, step.RunID, "interrupted; retried by Brian")
		var rejected *stageflow.Rejection
		if errors.As(err, &rejected) && rejected.Status == 409 {
			err = nil
		}
		return struct{}{}, err
	})
	if err != nil {
		return nil, err
	}
	run, err = r.getRun(ctx, step.RunID)
	return &run, err
}

func (r *Runner) stage(ctx context.Context, t *store.Task, p Plan, steps []store.Step, round int, name, source, sha string, remaining int, extra map[string]any) (store.Step, receipt, error) {
	step := findStep(steps, round, name)
	var out receipt
	nextTry := step.Try + 1
	if retired(step) {
		step = store.Step{}
	}
	if step.FinishedAt != nil {
		err := json.Unmarshal([]byte(step.Outcome), &out)
		return step, out, err
	}
	t.Step, t.Round, t.Error = name, round, ""
	if err := r.Store.UpdateTask(ctx, *t); err != nil {
		return step, out, err
	}
	resume := step.ID != 0
	if !resume {
		var err error
		step, err = r.Store.SaveStep(ctx, store.Step{TaskID: t.ID, Name: name, Round: round, Try: nextTry, Status: "starting",
			StageflowTaskID: fmt.Sprintf("frosty-%d-%s-%d-%d", t.ID, name, round, nextTry), Checkout: fmt.Sprintf(".frosty/%d/%s-%d-%d", t.ID, name, round, nextTry)})
		if err != nil {
			return step, out, err
		}
	}
	req, err := request(p, t.PlanDigest, r.ProjectRoot, step, sha, remaining, extra)
	if err != nil {
		return step, out, err
	}
	if step.RunID == "" {
		err = r.start(ctx, t, &step, p, req, source, resume)
		if err != nil {
			return step, out, err
		}
	}
	var terminal *stageflow.Run
	if step.Status == "retry_pending" {
		terminal, err = r.terminalOnRetry(ctx, step)
		if err != nil {
			return step, out, err
		}
	}
	retryingTerminal := terminal != nil
	if !retryingTerminal {
		step.Status = "running"
		step, err = r.Store.SaveStep(ctx, step)
		if err != nil {
			return step, out, err
		}
		if t.Step == WaitingForCapacity {
			t.Step = name
			if err = r.Store.UpdateTask(ctx, *t); err != nil {
				return step, out, err
			}
		}
		if err = r.wait(ctx, t, step, remaining); err != nil {
			return step, out, err
		}
		run, err := r.getRun(ctx, step.RunID)
		if err != nil {
			return step, out, err
		}
		terminal = &run
	}
	// An empty history costs zero attempts. An unreadable history leaves
	// the try open, so Retry cannot inadvertently restore spent attempts.
	v, err := retry(ctx, func() (stageflow.Verification, error) { return r.SF.Verification(ctx, step.RunID, step.Name) })
	if err != nil {
		return step, out, err
	}
	step.Attempts = len(v.Attempts)
	out, err = r.evidence(ctx, step, req, remaining, *terminal, v)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, errUnavailable) {
			return step, out, err
		}
		step.Status = "error"
		if retryingTerminal {
			now := time.Now().UTC()
			step.Status, step.FinishedAt = "failed", &now
		}
		if _, saveErr := r.Store.SaveStep(ctx, step); saveErr != nil {
			return step, out, saveErr
		}
		if retryingTerminal {
			return step, out, errNewTry
		}
		if name == "implement" {
			t.AttemptsUsed = t.Budget - remaining + step.Attempts
			if saveErr := r.Store.UpdateTask(ctx, *t); saveErr != nil {
				return step, out, saveErr
			}
		}
		return step, out, err
	}
	data, err := json.Marshal(out)
	if err != nil {
		return step, out, err
	}
	now := time.Now().UTC()
	step.Outcome, step.FinishedAt, step.Status = string(data), &now, "succeeded"
	if name == "implement" && out.Candidate == "" {
		step.Status = "failed"
	}
	step, err = r.Store.SaveStep(ctx, step)
	return step, out, err
}

// The Host includes acceptance in the implement run. Sample verification while
// waiting to expose repairs and the clean check, without charging the budget
// until we have the terminal verification history.
func (r *Runner) wait(ctx context.Context, t *store.Task, step store.Step, remaining int) error {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		for {
			result, err := retry(waitCtx, func() (stageflow.WaitResult, error) { return r.SF.PollRun(waitCtx, step.RunID, "terminal") })
			if err != nil || result.Reason != "timeout" {
				done <- err
				return
			}
		}
	}()
	if step.Name != "implement" {
		return <-done
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			poll, stop := context.WithTimeout(ctx, 5*time.Second)
			v, err := r.SF.Verification(poll, step.RunID, step.Name)
			stop()
			if err != nil {
				continue
			}
			name, used := implementationProgress(v, t.Budget-remaining, t.Budget)
			if name != t.Step || used != t.AttemptsUsed {
				t.Step, t.AttemptsUsed = name, used
				if err := r.Store.UpdateTask(ctx, *t); err != nil {
					cancel()
					<-done
					return err
				}
			}
		}
	}
}

func implementationProgress(v stageflow.Verification, prior, budget int) (string, int) {
	a, ok := v.Latest()
	if !ok {
		return "implement", prior
	}
	count := prior + len(v.Attempts)
	for _, c := range a.Checks {
		if c.ID == "acceptance" && (c.Status == "running" || c.Status == "passed" && a.Outcome != "failed") {
			return "acceptance", min(count, budget)
		}
	}
	if a.Outcome != "failed" {
		count--
	}
	return "implement", min(count, budget-1)
}

// Every retry after an uncertain start begins with a successful lookup. Never
// remove the checkout while the Host might still be using it.
func (r *Runner) start(ctx context.Context, t *store.Task, step *store.Step, p Plan, req stageflow.StartRequest, source string, resume bool) error {
	var localErr error
	prepared := false
	id, err := retry(ctx, func() (string, error) {
		if resume {
			id, found, err := r.findRun(ctx, *step)
			if err != nil || found {
				return id, err
			}
			// Consume the retry before dispatch so even a fast failure
			// needs a new Retry.
			if step.Status == "retry_pending" {
				step.Status = "starting"
				if _, localErr = r.Store.SaveStep(ctx, *step); localErr != nil {
					return "", nil
				}
			}
			if err = r.Helper.Remove(ctx, req.Checkout); err != nil {
				localErr = errors.New("could not recreate stage checkout")
				return "", nil
			}
		}
		if !prepared {
			if err := r.prepare(ctx, p, req, source); err != nil {
				localErr = err
				return "", nil
			}
			prepared, resume = true, false
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		result, err := r.SF.StartRun(ctx, req)
		if capacityError(err) && t.Step != WaitingForCapacity {
			t.Step = WaitingForCapacity
			if localErr = r.Store.UpdateTask(ctx, *t); localErr != nil {
				return "", nil
			}
		}
		if errors.Is(err, stageflow.ErrUncertain) && !errors.Is(err, stageflow.ErrInvalidRequest) {
			resume, prepared = true, false
		}
		return result.RunID, err
	})
	if localErr != nil {
		return localErr
	}
	step.RunID = id
	return err
}

func (r *Runner) prepare(ctx context.Context, p Plan, req stageflow.StartRequest, source string) error {
	if source != "" {
		if err := r.Helper.CloneLocal(ctx, req.Checkout, source, req.GitSHA); err != nil {
			return errors.New("could not clone candidate checkout")
		}
		return nil
	}
	if err := r.Mirrors.Fetch(ctx, p.Repo, p.BaseSHA); err != nil {
		return errors.New("could not fetch approved base")
	}
	bundle, err := r.Mirrors.Bundle(ctx, p.Repo, p.BaseSHA)
	if err != nil {
		return errors.New("could not bundle approved base")
	}
	defer bundle.Close()
	if err = r.Helper.Create(ctx, req.Checkout, p.BaseSHA, bundle); err != nil {
		return errors.New("could not create stage checkout")
	}
	return nil
}
