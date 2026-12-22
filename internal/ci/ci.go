// Package ci watches the exact commit published to a draft pull request.
package ci

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/webhook"
)

type Result struct {
	State            string
	Missing, Failing []string
	Summary          string
	hasPendingReport bool // observed pending evidence, not a wait for missing reports
}

// Evaluate applies the pull request registration and readiness rules to one
// snapshot. A passing report cannot hide another pending or failed job of the
// same name, even when one is a check run and the other is a commit status.
func Evaluate(required []string, runs []github.CheckRunState, statuses []github.StatusState, elapsed time.Duration, frostyApps []*github.App) Result {
	result, _ := evaluate(required, runs, statuses, nil, elapsed, frostyApps)
	return result
}

func evaluate(required []string, runs []github.CheckRunState, statuses []github.StatusState, workflows []github.WorkflowRun, elapsed time.Duration, frostyApps []*github.App) (Result, []store.CheckFailure) {
	result := Result{State: "pending", Summary: "Waiting for pull request checks"}
	var failures []store.CheckFailure
	fail := func(name, url string) {
		if !slices.Contains(result.Failing, name) {
			result.Failing = append(result.Failing, name)
			failures = append(failures, store.CheckFailure{Name: name, URL: url})
		}
	}
	registered := elapsed >= time.Minute
	passed := make(map[string]bool)
	pending := false
	report := func(name, event, state, url string) {
		if event != "" && event != "pull_request" || len(required) > 0 && !slices.Contains(required, name) {
			return
		}
		registered = registered || event == "pull_request"
		switch state {
		case "success":
			passed[name] = true
		case "skipped", "neutral":
		case "failure", "error", "cancelled", "timed_out", "action_required", "startup_failure", "stale":
			fail(name, url)
		default:
			pending = true
		}
	}
	for _, run := range runs {
		// A required Frosty check counts, but our publication checks alone
		// must not make a repository without CI appear green.
		if len(required) == 0 && slices.ContainsFunc(frostyApps, run.FromApp) {
			continue
		}
		state := run.Conclusion
		if run.Status != "" && run.Status != "completed" {
			state = "pending"
		}
		report(run.Name, run.Event, state, run.HTMLURL)
	}
	for _, status := range statuses {
		report(status.Context, "", status.State, status.TargetURL)
	}
	// Workflows are additional evidence, not required check contexts. Inspect
	// the run's current outcome even if its jobs have not registered yet.
	var active []string
	workflowPassed := false
	for _, run := range workflows {
		registered = true
		name := run.Name
		if name == "" {
			name = "GitHub Actions workflow"
		}
		switch {
		case run.Status != "completed" || run.Conclusion == "":
			active = append(active, name)
		case run.Conclusion == "success":
			workflowPassed = true
		case run.Conclusion == "skipped" || run.Conclusion == "neutral":
		default:
			fail(name, run.HTMLURL)
		}
	}
	pending = pending || len(active) > 0
	result.hasPendingReport = pending
	hasSuccess := len(passed) > 0 || workflowPassed
	for _, name := range required {
		if !passed[name] {
			result.Missing = append(result.Missing, name)
		}
	}
	switch {
	case len(result.Failing) > 0:
		result.State, result.Summary = "failed", "CI did not pass: "+strings.Join(result.Failing, ", ")
	case registered && hasSuccess && len(result.Missing) == 0 && !pending:
		result.State, result.Summary = "passed", "CI passed"
	case !hasSuccess && !pending && elapsed >= 2*time.Minute:
		result.State, result.Summary = "failed", "No checks reported"
		if len(workflows) > 0 {
			result.Summary = "No successful checks or workflows reported"
		}
	case len(result.Missing) > 0:
		result.Summary = "Awaiting " + strings.Join(result.Missing, ", ")
	case len(active) > 0:
		result.Summary = "Waiting for pull request workflows: " + strings.Join(active, ", ")
	}
	return result, failures
}

const DefaultTimeout = 45 * time.Minute

type Watcher struct {
	Store   *store.Store
	GitHub  *github.Client
	Users   *github.UserTokens
	Timeout time.Duration
	// DraftTimeouts replaces Timeout for the draft wait, by lowercase
	// repository. It never applies to a merge wait (see MergeTimeout).
	DraftTimeouts map[string]time.Duration
	Log           *slog.Logger
	Now           func() time.Time

	mu          sync.Mutex
	wake        chan struct{}
	pending     []int64
	apiFailures sync.Map // task ID to first consecutive API failure time
	// mergeSlots holds one single-slot channel per lowercase repository,
	// so that Frosty's own merges in a repository run one at a time.
	mergeSlots map[string]chan struct{}
}

// mergeSlot returns the repository's merge slot. Send to take it, receive
// to give it back.
func (w *Watcher) mergeSlot(repo string) chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	repo = strings.ToLower(repo)
	slot, ok := w.mergeSlots[repo]
	if !ok {
		if w.mergeSlots == nil {
			w.mergeSlots = make(map[string]chan struct{})
		}
		slot = make(chan struct{}, 1)
		w.mergeSlots[repo] = slot
	}
	return slot
}

// DraftTimeout is how long a draft PR's head may wait for CI. Check enforces
// it and the scheduler plans its last poll with it.
func (w *Watcher) DraftTimeout(repo string) time.Duration {
	if timeout := w.DraftTimeouts[strings.ToLower(repo)]; timeout > 0 {
		return timeout
	}
	if w.Timeout == 0 {
		return DefaultTimeout
	}
	return w.Timeout
}

// Check runs one poll. The original creation time survives restarts and is
// unaffected by pending updates or webhook deliveries.
func (w *Watcher) Check(ctx context.Context, taskID int64) (bool, error) {
	task, err := w.Store.Task(ctx, taskID)
	if err != nil {
		return false, err
	}
	if task.Status == "merging" {
		return w.checkMerge(ctx, task)
	}
	if task.Status != "ci" {
		return true, nil
	}
	pr, ok, err := w.Store.PRByTask(ctx, taskID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, errors.New("ci: no recorded PR")
	}
	if pr.State != "open" {
		return true, nil
	}
	if pr.Repo != task.Repo || pr.HeadSHA == "" || task.Candidate != "" && pr.HeadSHA != task.Candidate {
		err := errors.New("ci: PR does not match the published candidate")
		if w.recordRetry(ctx, pr, err) {
			return true, nil
		}
		return false, err
	}

	now := w.now
	timeout := w.DraftTimeout(pr.Repo)
	elapsed := now().Sub(pr.CreatedAt)
	poll, cancel := context.WithTimeout(ctx, timeout-elapsed)
	defer cancel()
	var d decision
	if elapsed < timeout {
		d, err = w.checkHead(poll, task, pr, elapsed)
	}
	var api *github.APIError
	if !errors.As(err, &api) || poll.Err() != nil {
		w.apiFailures.Delete(taskID)
	}
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case poll.Err() != nil || now().Sub(pr.CreatedAt) >= timeout:
		d = decision{status: "ci_failed", state: "failed", summary: "Timed out waiting for CI"}
	case api != nil:
		// APIError.Error includes the response message. Keep it out of
		// both logs and persisted poll diagnostics.
		if w.Log != nil {
			w.Log.Warn("GitHub CI poll failed", "task", taskID, "status", api.Status)
		}
		first, _ := w.apiFailures.LoadOrStore(taskID, now())
		if now().Sub(first.(time.Time)) < 10*time.Minute {
			return false, nil
		}
		d = decision{status: "ci", state: "pending", summary: fmt.Sprintf("GitHub API error (%d) polling CI for at least 10 minutes. Retrying.", api.Status)}
	case err != nil:
		if w.recordRetry(ctx, pr, err) {
			return true, nil
		}
		return false, err
	case d.status == "stopped":
		return true, nil
	}

	pr.CIState = d.state
	err = w.Store.RecordCI(ctx, pr, d.status, d.summary, d.failures)
	if errors.Is(err, store.ErrNotFound) {
		// A concurrent close, merge or head change won the guarded update.
		return true, nil
	}
	if err == nil && d.status == "your_review" {
		// The scheduler cancels ctx once the task leaves ci, which this
		// write just did. Give the carry its own bounded context.
		carryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if cerr := w.carryApproval(carryCtx, task, pr); cerr != nil && w.Log != nil {
			w.Log.Warn("could not carry the merge approval", "task", taskID)
		}
	}
	return err == nil && d.status != "ci", err
}

// recordRetry shows a poll error on the PR at once. redact.Scrub replaces
// GitHub token formats. Any other write failure is left to the next poll.
// It reports whether a concurrent close, merge or head change won, so the
// caller stops polling as it does for any other guarded write.
func (w *Watcher) recordRetry(ctx context.Context, pr store.PR, cause error) bool {
	pr.CIState = "pending"
	err := w.Store.RecordCI(ctx, pr, "ci", "Retrying CI poll: "+redact.Scrub(cause.Error()), nil)
	return errors.Is(err, store.ErrNotFound)
}

type decision struct {
	status, state, summary string
	failures               []store.CheckFailure
}

// headResult checks the base requirements and reported evidence for one head.
func headResult(ctx context.Context, gh *github.Client, tok github.Token, repo, base, head string, elapsed time.Duration) (Result, []store.CheckFailure, github.Requirements, error) {
	required, err := gh.RequiredChecks(ctx, tok, repo, base)
	if err != nil {
		return Result{}, nil, required, err
	}
	result, failures, err := readHeadResult(ctx, gh, tok, repo, head, elapsed, required.Names)
	return result, failures, required, err
}

func readHeadResult(ctx context.Context, gh *github.Client, tok github.Token, repo, head string, elapsed time.Duration, required []string) (Result, []store.CheckFailure, error) {
	runs, workflows, err := gh.CIRuns(ctx, tok, repo, head)
	if err != nil {
		return Result{}, nil, err
	}
	statuses, err := gh.CombinedStatus(ctx, tok, repo, head)
	if err != nil {
		return Result{}, nil, err
	}
	apps := gh.Apps()
	if snosiCI(repo) {
		result, failures := snosiResult(head, required, runs, statuses, workflows, elapsed, apps)
		return result, failures, nil
	}
	result, failures := evaluate(required, runs, statuses, nil, elapsed, apps)
	return result, failures, nil
}

// HeadResult reports whether CI is green at head, by the same rules the
// watcher applies to Frosty's own pull requests.
func HeadResult(ctx context.Context, gh *github.Client, tok github.Token, repo, base, head string, elapsed time.Duration) (Result, error) {
	result, _, _, err := headResult(ctx, gh, tok, repo, base, head, elapsed)
	return result, err
}

func (w *Watcher) checkHead(ctx context.Context, task store.Task, pr store.PR, elapsed time.Duration) (decision, error) {
	tok, err := w.GitHub.RepoToken(ctx, pr.Repo, github.ReadPermissions)
	if err != nil {
		return decision{}, err
	}
	// A close or synchronize during publication or downtime could precede
	// registration of the PR in the local store. Reconcile it before polling.
	current, err := w.GitHub.GetPull(ctx, tok, pr.Repo, pr.Number)
	if err != nil {
		return decision{}, err
	}
	switch {
	case current.State == "closed":
		return decision{status: "stopped"}, w.Store.ApplyPRNotice(ctx, pr.Repo, pr.Number, "closed", current.HeadSHA, current.Merged)
	case current.HeadSHA != pr.HeadSHA:
		return decision{status: "stopped"}, w.Store.ApplyPRNotice(ctx, pr.Repo, pr.Number, "synchronize", current.HeadSHA, false)
	case current.BaseRef != pr.BaseBranch:
		return decision{state: "failed", status: "stale_base", summary: "The PR target differs from the approved base branch"}, nil
	case current.Conflicting && !task.External:
		// GitHub runs no pull_request workflows for a conflicting PR, so
		// replay it onto the current base rather than wait for checks.
		return decision{state: "failed", status: "stale_base", summary: "The PR conflicts with its base branch"}, nil
	}
	result, failures, required, err := headResult(ctx, w.GitHub, tok, pr.Repo, pr.BaseBranch, pr.HeadSHA, elapsed)
	if err != nil {
		return decision{}, err
	}
	status := "ci"
	switch result.State {
	case "failed":
		status = "ci_failed"
	case "passed":
		var plan struct {
			BaseSHA string `json:"base_sha"`
		}
		if json.Unmarshal([]byte(task.PlanJSON), &plan) != nil || plan.BaseSHA == "" {
			return decision{}, errors.New("ci: missing approved base")
		}
		if task.UpdateBase != "" {
			plan.BaseSHA = task.UpdateBase
		}
		comparison, err := w.GitHub.Compare(ctx, tok, pr.Repo, plan.BaseSHA, pr.BaseBranch)
		if err != nil {
			return decision{}, err
		}
		status = "your_review"
		if comparison != "identical" && comparison != "ahead" {
			status = "stale_base"
			result.Summary = "The target branch no longer contains the approved base"
		}
	}
	for _, warning := range required.Warnings {
		result.Summary += ". " + warning
	}
	// Names and links are supplied by external jobs.
	scrub := func(s string) string { return redact.Scrub(strings.ReplaceAll(s, tok.Value, "[redacted]")) }
	result.Summary = scrub(result.Summary)
	for i := range failures {
		failures[i].Name = scrub(failures[i].Name)
		if scrub(failures[i].URL) != failures[i].URL {
			failures[i].URL = ""
		}
	}
	return decision{status: status, state: result.State, summary: result.Summary, failures: failures}, nil
}

// Notice coalesces deliveries for the same task. The scheduler handles the
// network work and polls periodically even if a notice is lost.
func (w *Watcher) Notice(n webhook.Notice) {
	switch n.Event {
	case "check_run", "check_suite", "status", "workflow_run", "pull_request":
	default:
		return
	}
	if n.HeadSHA == "" || n.Repo == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	prs, err := w.Store.PendingCI(ctx)
	if err != nil {
		if w.Log != nil {
			w.Log.Warn("could not match CI webhook to open PRs")
		}
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, pr := range prs {
		if pr.Repo != n.Repo || pr.HeadSHA != n.HeadSHA || n.Event == "pull_request" && n.Number != pr.Number {
			continue
		}
		if !slices.Contains(w.pending, pr.TaskID) {
			w.pending = append(w.pending, pr.TaskID)
			select {
			case w.wakeLocked() <- struct{}{}:
			default:
			}
		}
	}
}

func (w *Watcher) wakeLocked() chan struct{} {
	if w.wake == nil {
		w.wake = make(chan struct{}, 1)
	}
	return w.wake
}

func (w *Watcher) Wake() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.wakeLocked()
}

func (w *Watcher) TakePending() []int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	ids := w.pending
	w.pending = nil
	return ids
}
