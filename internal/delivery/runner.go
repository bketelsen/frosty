package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

type Runner struct {
	BotIdentity func(context.Context, string) (name, email string, err error)
	Store       *store.Store
	SF          *stageflow.Client
	Mirrors     *gitops.Mirrors
	Helper      gitops.Helper
	ProjectRoot string
	Log         *slog.Logger
	// MinFreeBytes is the free space ProjectRoot's filesystem needs before a
	// run starts. Zero turns the check off. FreeDisk reads it; nil means
	// the filesystem's real free space.
	MinFreeBytes uint64
	FreeDisk     func() (uint64, error)
	removed      sync.Map // task IDs whose checkouts are gone
	active       sync.Map
}

const WaitingForCapacity = "Waiting for Stageflow capacity"

// WaitingForDisk: the Stageflow host has less free space than MinFreeBytes,
// so Frosty holds the run instead of letting its checks fail (ADR-0022).
const WaitingForDisk = "Waiting for disk space on the Stageflow host"

// diskDelay is the first wait between free space checks; it doubles to a minute.
var diskDelay = 5 * time.Second

func (r *Runner) Run(ctx context.Context, taskID int64) error {
	if _, busy := r.active.LoadOrStore(taskID, true); busy {
		return nil
	}
	defer r.active.Delete(taskID)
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
	return r.runWorker(ctx, t, func(work context.Context) error { return r.deliver(work, &t) })
}

// Both initial delivery and updates honor withdrawals and resume after shutdown.
func (r *Runner) runWorker(ctx context.Context, t store.Task, run func(context.Context) error) error {
	taskID := t.ID
	changes, unsubscribe := r.Store.Changes()
	defer unsubscribe()
	current, err := r.Store.Task(ctx, taskID)
	if err != nil || current.Status != t.Status {
		return err
	}
	// Interrupt the long poll as soon as the task leaves this worker's
	// starting state. Shutdown alone leaves the remote run resumable.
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
				if err == nil && current.Status != t.Status {
					cancel()
					return
				}
			}
		}
	}()
	for {
		err = run(work)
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
	if errors.Is(err, errQuestion) && !needsCancellation(current) {
		// The worker itself parked this run for an answer.
		return nil
	}
	if current.Status != t.Status {
		if err == nil && !needsCancellation(current) {
			return nil
		}
		if cancelErr := r.cancelOpen(ctx, taskID); cancelErr != nil {
			return cancelErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, store.ErrNotFound) || errors.Is(err, errQuestion) {
			return nil
		}
		return err
	}
	if err != nil {
		current.Status = "error"
		current.Error = redact.Scrub(err.Error())
		if saveErr := r.Store.UpdateTask(ctx, current); saveErr != nil {
			return saveErr
		}
		if errors.Is(err, errArtifactQuestion) {
			return errors.Join(err, r.cancelOpen(ctx, taskID))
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
	if step.Name == "pr_review" {
		pipeline = "frosty-pr-review"
	} else if proof.StageID(step.Name) == "review" {
		pipeline = "frosty-review"
	}
	return r.SF.FindRunByTaskID(ctx, step.StageflowTaskID, since, pipeline)
}

// Recover cancellations even if the worker stopped during dispatch.
func needsCancellation(t store.Task) bool {
	switch t.Status {
	case "withdrawn", "closed", "merged", "error", "denied", "needs_scope", "budget_exhausted", "publish_refused", "reviewed":
		return true
	}
	return false
}

func (r *Runner) cancelOpen(ctx context.Context, id int64) error {
	task, err := r.Store.Task(ctx, id)
	if err != nil || !needsCancellation(task) {
		return err
	}
	status, reason := "cancelled", "task is no longer active"
	if task.Status == "withdrawn" {
		status, reason = "withdrawn", "withdrawn by Brian"
	}
	steps, err := r.Store.Steps(ctx, id)
	if err != nil {
		return err
	}
	for _, step := range steps {
		if step.FinishedAt != nil || step.StageflowTaskID == "" && step.RunID == "" {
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
			err = r.SF.CancelRun(ctx, step.RunID, reason)
			var rejected *stageflow.Rejection
			switch {
			case err == nil:
				step.Outcome = "Stageflow run cancelled"
			case errors.As(err, &rejected) && rejected.Status == 404:
				step.Outcome = "Stageflow run not found"
			case errors.As(err, &rejected) && rejected.Status == 409:
				step.Outcome = "Stageflow run already finished"
			default:
				return errors.New("could not confirm cancellation of the Stageflow run")
			}
		}
		if task.Status == "error" && task.Error != store.HeadChanged && task.Error != store.BranchChanged {
			if err = r.Store.MarkRunCancelled(ctx, step); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			continue
		}
		now := time.Now().UTC()
		step.Status, step.FinishedAt = status, &now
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
	return r.rounds(ctx, t, p, steps, 1, p.Budget, p.Budget, 0, p.BaseSHA, "", nil)
}

// rounds runs implement and review rounds from first. budget is the number of
// attempts allowed before first (the approved budget plus earlier grants) and
// remaining is what is left of it. Attempts the owner granted for a round
// become available when that round starts (ADR-0020). free of the remaining
// attempts are a conflict allowance (ADR-0021): they are spent first and never
// count as attempts used.
func (r *Runner) rounds(ctx context.Context, t *store.Task, p Plan, steps []store.Step, first, budget, remaining, free int, sha, feedback string, update map[string]any) error {
	source, previous, reviewed := "", "", ""
	start := budget - remaining
	for round := first; ; round++ {
		granted := proof.Granted(steps, round)
		budget, remaining = budget+granted, remaining+granted
		// A failed try without a receipt was retired on Retry. Only the
		// implementation history counts, never its acceptance copy or review.
		for _, step := range steps {
			if step.Round == round && step.Name == "implement" && proof.Retired(step) {
				remaining -= step.Attempts
			}
		}
		t.AttemptsUsed = proof.Charged(start, free, budget, remaining)
		if remaining <= 0 {
			return r.finish(ctx, t, "budget_exhausted", store.AttemptsExhausted)
		}
		extra := map[string]any{}
		maps.Copy(extra, update)
		delete(extra, "owner_feedback")
		if previous != "" || feedback != "" {
			extra["feedback"] = feedback
		}
		impl, work, err := r.stage(ctx, t, p, steps, round, "implement", source, sha, remaining, extra)
		if err != nil {
			return err
		}
		remaining -= impl.Attempts
		t.Round, t.AttemptsUsed = round, proof.Charged(start, free, budget, remaining)
		// A retired try leaves its acceptance record; a new try records its own.
		if acceptance := proof.FindStep(steps, round, "acceptance"); acceptance.ID == 0 || acceptance.RunID != impl.RunID {
			t.Step = "acceptance"
			if err = r.Store.UpdateTask(ctx, *t); err != nil {
				return err
			}
			acceptance := impl
			acceptance.ID = 0
			acceptance.Name = "acceptance"
			acceptance.Usage = nil // Same run; the implementation step owns its usage.
			acceptance.Outcome = work.Acceptance
			acceptance.Status = work.Acceptance
			acceptance.Excerpt = ""
			if work.Acceptance == "failed" {
				acceptance.Excerpt = r.failureExcerpt(ctx, impl)
			}
			if _, err = r.Store.SaveStep(ctx, acceptance); err != nil {
				return err
			}
		}
		if impl.Status == "failed" {
			return r.failedImplementation(ctx, t, impl, round)
		}
		sha, source = work.Candidate, impl.Checkout
		t.Candidate, t.Verdict = sha, ""
		if work.Workflows != "" {
			// Stop before review spends budget on a change Frosty will not
			// publish (ADR-0018).
			return r.finish(ctx, t, "publish_refused", proof.WorkflowRefusal(strings.Split(work.Workflows, "\n")))
		}
		extra = map[string]any{"candidate": sha, "implementation_run": impl.RunID, "attempt": work.Attempt}
		maps.Copy(extra, update)
		delete(extra, "conflict_paths")
		delete(extra, "conflict_paths_omitted")
		if previous != "" {
			extra["previous_review"] = previous
		}
		if previous != "" || feedback != "" {
			extra["implementer_claims"] = work.Summary
		}
		proof.ReviewInput(p, extra, reviewed, feedback, remaining)
		review, decision, err := r.stage(ctx, t, p, steps, round, "review", source, sha, remaining, extra)
		if err != nil {
			return err
		}
		t.Verdict, t.Summary, t.PRSummary = decision.Verdict, decision.Summary, decision.PRSummary
		switch decision.Verdict {
		case "approve":
			if t.Status == "updating" {
				return nil
			}
			return r.finish(ctx, t, "reviewed", "")
		case "needs_scope":
			return r.finish(ctx, t, "needs_scope", "")
		case "changes_requested":
			feedback, previous, reviewed = decision.Summary, review.RunID, sha
			t.Feedback = feedback
			if remaining+proof.Granted(steps, round+1) == 0 {
				return r.finish(ctx, t, "budget_exhausted", "")
			}
		default:
			return errors.New("invalid saved review verdict")
		}
	}
}

// failureExcerpt is the scrubbed tail of the failing acceptance check's
// output. It is best effort: an unreadable verification leaves no excerpt.
func (r *Runner) failureExcerpt(ctx context.Context, impl store.Step) string {
	v, err := stageflow.Retry(ctx, func() (stageflow.Verification, error) {
		return r.SF.Verification(ctx, impl.RunID, proof.StageID("implement"))
	})
	if err != nil {
		return ""
	}
	latest, ok := v.Latest()
	if !ok {
		return ""
	}
	for _, check := range latest.Checks {
		if check.ID != "acceptance" {
			continue
		}
		text := redact.Scrub(check.Stderr + "\n" + check.Stdout)
		if len(text) > maxExcerpt {
			start := len(text) - maxExcerpt
			for start < len(text) && !utf8.RuneStart(text[start]) {
				start++
			}
			text = text[start:]
		}
		return text
	}
	return ""
}

const maxExcerpt = 4096

// A failed implementation run is the coder's unless its checks failed on a
// known host problem. Frosty gives those attempts back, up to
// store.MaxHostRefunds per task, and starts a new try (ADR-0022). Past that,
// the task stops and the owner can give it more.
func (r *Runner) failedImplementation(ctx context.Context, t *store.Task, impl store.Step, round int) error {
	v, err := stageflow.Retry(ctx, func() (stageflow.Verification, error) {
		return r.SF.Verification(ctx, impl.RunID, proof.StageID(impl.Name))
	})
	if err != nil {
		return err
	}
	host, reason := proof.HostFailures(v)
	if host == 0 {
		return r.finish(ctx, t, "budget_exhausted", store.VerificationFailed)
	}
	given, err := r.Store.RefundHostAttempts(ctx, t.ID, round, host, reason)
	if err != nil {
		return err
	}
	if given == 0 {
		return r.finish(ctx, t, "budget_exhausted", store.HostFailure)
	}
	t.Granted += given
	if r.Log != nil {
		r.Log.Info("gave back attempts lost to a host problem", "task", t.ID, "attempts", given, "reason", reason)
	}
	return errNewTry
}

func (r *Runner) finish(ctx context.Context, t *store.Task, status, reason string) error {
	if t.Status == "updating" && status == "budget_exhausted" {
		status = "needs_scope"
	}
	now := time.Now().UTC()
	t.Status, t.FinishedAt, t.Error = status, &now, reason
	return r.Store.UpdateTask(ctx, *t)
}

// Rebuild from persisted history after retiring a try. This is also the
// recovery path if the worker exits before creating its replacement.
var errNewTry = errors.New("start next try")

func (r *Runner) getRun(ctx context.Context, id string) (stageflow.Run, error) {
	return stageflow.Retry(ctx, func() (stageflow.Run, error) { return r.SF.GetRun(ctx, id) })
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
	_, err = stageflow.Retry(ctx, func() (struct{}, error) {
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

func (r *Runner) stage(ctx context.Context, t *store.Task, p Plan, steps []store.Step, round int, name, source, sha string, remaining int, extra map[string]any) (store.Step, proof.Receipt, error) {
	step := proof.FindStep(steps, round, name)
	var out proof.Receipt
	nextTry := step.Try + 1
	if proof.Retired(step) {
		step = store.Step{}
	}
	if step.FinishedAt != nil {
		if t.Status == "updating" && step.Status == "succeeded" {
			out, err := proof.Recheck(ctx, r.SF, *t, p, step, sha, remaining, extra)
			return step, out, err
		}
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
	req, err := proof.Request(p, t.PlanDigest, r.ProjectRoot, step, sha, remaining, extra)
	if err != nil {
		return step, out, err
	}
	req.Task.GitIdentity, err = r.gitIdentity(ctx, p.Repo)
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
		if t.Step == WaitingForCapacity || t.Step == WaitingForDisk {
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
	v, err := stageflow.Retry(ctx, func() (stageflow.Verification, error) {
		return r.SF.Verification(ctx, step.RunID, proof.StageID(step.Name))
	})
	if err != nil {
		return step, out, err
	}
	step.Attempts = len(v.Attempts)
	out, err = proof.Evidence(ctx, r.SF, step, req, remaining, *terminal, v)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, stageflow.ErrUnavailable) {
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
			t.AttemptsUsed = t.Allowed() - remaining + step.Attempts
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
	step.Usage = reportedUsage(step, *terminal)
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
			result, err := stageflow.Retry(waitCtx, func() (stageflow.WaitResult, error) { return r.SF.PollRun(waitCtx, step.RunID, "any") })
			if err == nil && waiting(result) {
				err = r.recordQuestion(waitCtx, step)
				if err == nil || errors.Is(err, store.ErrQuestionAnswered) {
					// wait_run can lag list_waiting or repeat a just-answered prompt.
					select {
					case <-time.After(time.Second):
						continue
					case <-waitCtx.Done():
						err = waitCtx.Err()
					}
				}
			}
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
			name, used := implementationProgress(v, t.Allowed()-remaining, t.Allowed())
			if name != t.Step || used != t.AttemptsUsed {
				t.Step, t.AttemptsUsed = name, used
				if err := r.Store.UpdateTask(ctx, *t); err != nil {
					cancel()
					if pollErr := <-done; pollErr != nil && !errors.Is(pollErr, context.Canceled) && r.Log != nil {
						r.Log.Debug("poll ended after task update failed", "task", t.ID, "error", redact.Scrub(pollErr.Error()))
					}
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

// Use the same backoff as start_run. A transient lookup failure must never
// dispatch a stage with the Host's default identity.
func (r *Runner) gitIdentity(ctx context.Context, repo string) (*stageflow.GitIdentity, error) {
	if r.BotIdentity == nil {
		return nil, errors.New("GitHub App bot lookup is not configured")
	}
	id, err := stageflow.Retry(ctx, func() (*stageflow.GitIdentity, error) {
		name, email, err := r.BotIdentity(ctx, repo)
		if err != nil {
			return nil, err
		}
		if name == "" || email == "" {
			return nil, errors.New("missing GitHub App bot identity")
		}
		return &stageflow.GitIdentity{Name: name, Email: email}, nil
	})
	if errors.Is(err, stageflow.ErrUnavailable) {
		return nil, errors.New("could not resolve GitHub App bot identity after 10 minutes")
	}
	return id, err
}

// Every retry after an uncertain start begins with a successful lookup. Never
// remove the checkout while the Host might still be using it.
// RemoveFinishedCheckouts deletes the stage checkouts of tasks that will
// never run again (ADR-0022). An open PR's correction needs its review
// checkout, so only merged, closed, withdrawn, denied and expired tasks
// qualify. It remembers what it removed until Frosty restarts.
func (r *Runner) RemoveFinishedCheckouts(ctx context.Context) error {
	ids, err := r.Store.FinishedTaskIDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, done := r.removed.Load(id); done {
			continue
		}
		if err = r.Helper.Remove(ctx, fmt.Sprintf(".frosty/%d", id)); err != nil {
			return err
		}
		r.removed.Store(id, true)
	}
	return nil
}

// CleanupLoop removes finished checkouts now and then every interval.
func (r *Runner) CleanupLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := r.RemoveFinishedCheckouts(ctx); err != nil && ctx.Err() == nil && r.Log != nil {
			r.Log.Warn("could not remove finished checkouts", "error", redact.Scrub(err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// waitForDisk holds a run until the Stageflow host has MinFreeBytes free.
// A filesystem it can't read doesn't block work.
func (r *Runner) waitForDisk(ctx context.Context, t *store.Task) error {
	if r.MinFreeBytes == 0 {
		return nil
	}
	free := r.FreeDisk
	if free == nil {
		free = func() (uint64, error) { return freeBytes(r.ProjectRoot) }
	}
	delay := diskDelay
	for {
		n, err := free()
		if err != nil || n >= r.MinFreeBytes {
			if err != nil && r.Log != nil {
				r.Log.Warn("could not read free disk space", "error", redact.Scrub(err.Error()))
			}
			return nil
		}
		if t != nil && t.Step != WaitingForDisk {
			t.Step = WaitingForDisk
			if err = r.Store.UpdateTask(ctx, *t); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(time.Minute, delay*2)
	}
}

func (r *Runner) start(ctx context.Context, t *store.Task, step *store.Step, p Plan, req stageflow.StartRequest, source string, resume bool) error {
	if err := r.waitForDisk(ctx, t); err != nil {
		return err
	}
	var localErr error
	prepared := false
	id, err := stageflow.Retry(ctx, func() (string, error) {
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
		if stageflow.CapacityError(err) && t != nil && t.Step != WaitingForCapacity {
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
	var additional []string
	if req.Pipeline["id"] == "frosty-pr-review" {
		// FetchPull already pinned both inputs. A normal fetch would mirror every branch.
		if p.BaseSHA != req.GitSHA {
			additional = append(additional, p.BaseSHA)
		}
	} else if req.GitSHA == p.BaseSHA {
		if err := r.Mirrors.Fetch(ctx, p.Repo, p.BaseSHA); err != nil {
			return errors.New("could not fetch approved base")
		}
	}
	if _, conflict := req.Task.Input["conflict_paths"]; conflict {
		old, _ := req.Task.Input["original_candidate"].(string)
		additional = append(additional, old)
	}
	bundle, err := r.Mirrors.Bundle(ctx, p.Repo, req.GitSHA, additional...)
	if err != nil {
		return errors.New("could not bundle approved base")
	}
	defer bundle.Close()
	if err = r.Helper.Create(ctx, req.Checkout, req.GitSHA, bundle); err != nil {
		return errors.New("could not create stage checkout")
	}
	return nil
}
