package ci

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

func (w *Watcher) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// MergeTimeout bounds how long an approval may wait to merge (ADR-0012). It
// ignores DraftTimeouts, so a slow draft never extends merge authority.
func (w *Watcher) MergeTimeout() time.Duration {
	if w.Timeout > 0 && w.Timeout < DefaultTimeout {
		return w.Timeout
	}
	return DefaultTimeout
}

// Only a durable wait created after a head-bound human approval authorizes
// the watcher to merge. Never infer permission from task status or green CI.
func (w *Watcher) checkMerge(ctx context.Context, t store.Task) (bool, error) {
	m, authorized, err := w.Store.MergeWait(ctx, t.ID)
	if err != nil {
		return false, err
	}
	p, ok, err := w.Store.PRByTask(ctx, t.ID)
	if err != nil || !ok || p.State != "open" || p.Repo != t.Repo {
		return true, err
	}
	if !authorized {
		// An interrupted or legacy merge can still receive a close notification.
		// Poll for it, but never synthesize an authorization.
		m.StartedAt = t.UpdatedAt
		m.Head = p.HeadSHA
	} else if p.HeadSHA != m.Head {
		return true, w.Store.ApplyPRNotice(ctx, p.Repo, p.Number, "synchronize", p.HeadSHA, false)
	}
	elapsed := w.now().Sub(m.StartedAt)
	left := w.MergeTimeout() - elapsed
	if left > 0 {
		poll, cancel := context.WithTimeout(ctx, left)
		defer cancel()
		done, err := w.pollMerge(poll, p, m, elapsed, squashHeadline(t, p), t.External)
		if errors.Is(err, github.ErrUserNotLinked) && ctx.Err() == nil {
			return true, w.Store.EndMergeWait(ctx, p, m.ApprovalID, "GitHub link expired: link your GitHub account again in Settings")
		}
		if done || ctx.Err() != nil || poll.Err() == nil && w.now().Before(m.StartedAt.Add(w.MergeTimeout())) {
			return done, err
		}
	}
	return true, w.Store.EndMergeWait(ctx, p, m.ApprovalID, "Timed out waiting for required merge checks")
}

// squashHeadline is the approved title with GitHub's " (#N)" suffix. Tasks
// from before titles keep GitHub's default message.
func squashHeadline(t store.Task, p store.PR) string {
	if t.Title == "" {
		return ""
	}
	return fmt.Sprintf("%s (#%d)", t.Title, p.Number)
}

func (w *Watcher) pollMerge(ctx context.Context, p store.PR, m store.MergeWait, elapsed time.Duration, headline string, external bool) (bool, error) {
	tok, err := w.GitHub.RepoToken(ctx, p.Repo, github.ReadPermissions)
	if err != nil {
		return false, err
	}
	// Reconcile even during the registration window. Repeat immediately before
	// merging, since a push or close can arrive during checks or OAuth.
	var node string
	reconcile := func() (bool, error) {
		live, err := w.GitHub.GetPull(ctx, tok, p.Repo, p.Number)
		if err != nil {
			return false, err
		}
		switch {
		case live.State == "closed" || live.Merged:
			return true, w.Store.ApplyPRNotice(ctx, p.Repo, p.Number, "closed", live.HeadSHA, live.Merged)
		case live.HeadSHA != m.Head:
			return true, w.Store.ApplyPRNotice(ctx, p.Repo, p.Number, "synchronize", live.HeadSHA, false)
		case live.BaseRef != p.BaseBranch || m.BaseSHA != "" && live.BaseSHA != m.BaseSHA || live.BaseRepo != "" && live.BaseRepo != p.Repo:
			return true, w.Store.ApplyPRNotice(ctx, p.Repo, p.Number, "base_changed", live.HeadSHA, false)
		case m.ApprovalID == 0:
			return false, nil
		case live.Draft || live.HeadRef != p.Branch || !external && live.HeadRepo != "" && live.HeadRepo != p.Repo || live.NodeID == "" || node != "" && node != live.NodeID:
			return true, w.Store.EndMergeWait(ctx, p, m.ApprovalID, "PR changed while waiting to merge")
		}
		// Like GitHub's "require branches to be up to date": merge only a
		// head that contains the base branch's current tip. Compare with the
		// branch, not a recorded SHA, since GitHub can report base.sha late.
		current, err := w.GitHub.ContainsBase(ctx, tok, p.Repo, p.BaseBranch, m.Head)
		if err != nil {
			return false, err
		}
		if !current {
			return true, w.Store.ApplyPRNotice(ctx, p.Repo, p.Number, "base_changed", live.HeadSHA, false)
		}
		node = live.NodeID
		return false, nil
	}
	if done, err := reconcile(); done || err != nil {
		return done, err
	}
	if m.ApprovalID == 0 || elapsed < time.Minute {
		return false, nil
	}
	required, err := w.GitHub.RequiredChecks(ctx, tok, p.Repo, p.BaseBranch)
	waiting := "Waiting for required merge checks"
	scrub := func(s string) string { return redact.Scrub(strings.ReplaceAll(s, tok.Value, "[redacted]")) }
	switch {
	case err != nil:
		// APIError.Error includes the response body: report only the status.
		var api *github.APIError
		if errors.As(err, &api) {
			waiting += fmt.Sprintf(": could not read the required checks (GitHub API error %d)", api.Status)
		} else {
			waiting += ": could not read the required checks"
		}
	case len(required.Warnings) > 0:
		waiting += ": " + scrub(strings.Join(required.Warnings, ". "))
	}
	if p.CISummary != waiting {
		if serr := w.Store.SetMergeWaitSummary(ctx, p, m.ApprovalID, waiting); serr != nil && w.Log != nil {
			w.Log.Warn("could not record merge wait summary", "task", p.TaskID, "error", serr)
		}
	}
	if err != nil || len(required.Warnings) > 0 {
		return false, err
	}
	green, failing, err := w.mergeCI(ctx, tok, p, m, elapsed, required.Names)
	if len(failing) > 0 {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err := w.Store.EndMergeWait(saveCtx, p, m.ApprovalID, scrub("CI did not pass: "+strings.Join(failing, ", ")))
		if errors.Is(err, store.ErrNotFound) {
			err = nil
		}
		return true, err
	}
	if err != nil || !green {
		return false, err
	}
	if w.Users == nil {
		return false, errors.New("ci: missing user authorization")
	}
	app, _, err := w.GitHub.InstallationForRepo(ctx, p.Repo)
	if err != nil {
		return false, err
	}
	access, err := w.Users.Access(ctx, app)
	if err != nil {
		return false, err
	}
	// Two waits in one repository must not both pass the final reconcile
	// before either merges: the second must see the tip the first made.
	slot := w.mergeSlot(p.Repo)
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-slot }()
	if done, err := reconcile(); done || err != nil {
		return done, err
	}
	if active, ok, err := w.Store.MergeWait(ctx, p.TaskID); err != nil || !ok || active != m {
		return !ok, err
	}
	if ctx.Err() != nil || w.now().Sub(m.StartedAt) >= w.MergeTimeout() {
		return false, context.DeadlineExceeded
	}
	merged, _, err := w.GitHub.MergePull(ctx, github.Token{Value: access}, node, m.Head, m.Method, headline)
	if err != nil || !merged {
		return false, err
	}
	return true, w.Store.EndMergeWait(ctx, p, m.ApprovalID, "")
}

func (w *Watcher) mergeCI(ctx context.Context, tok github.Token, p store.PR, m store.MergeWait, elapsed time.Duration, required []string) (bool, []string, error) {
	if snosiCI(p.Repo) {
		// The ready-time window can't hide an earlier workflow or a rerun of
		// one: a rerun keeps the original creation time on the run record.
		r, _, err := readHeadResult(ctx, w.GitHub, tok, p.Repo, m.Head, elapsed, required)
		return r.State == "passed", r.Failing, err
	}
	apps := w.GitHub.Apps()
	runs, err := w.GitHub.CheckRuns(ctx, tok, p.Repo, m.Head)
	if err != nil {
		return false, nil, err
	}
	checks := latestChecks(runs, apps)
	// Only failures of named required checks end the wait. With no required
	// names, Evaluate also reports optional failures and "No checks reported".
	if failing := requiredFailing(required, Evaluate(required, checks, nil, elapsed, apps).Failing); len(failing) > 0 {
		return false, failing, nil
	}
	statuses, err := w.GitHub.CombinedStatus(ctx, tok, p.Repo, m.Head)
	if err != nil {
		return false, nil, err
	}
	final := Evaluate(required, checks, statuses, elapsed, apps)
	if failing := requiredFailing(required, final.Failing); len(failing) > 0 {
		return false, failing, nil
	}
	workflows, err := w.GitHub.WorkflowRuns(ctx, tok, p.Repo, m.Head)
	if err != nil {
		return false, nil, err
	}
	for _, run := range workflows {
		if run.CreatedAt.IsZero() {
			return false, nil, errors.New("ci: workflow missing creation time")
		}
		if run.CreatedAt.Before(m.WorkflowSince) {
			continue
		}
		if run.Status != "completed" {
			return false, nil, nil
		}
		switch run.Conclusion {
		case "success", "skipped", "neutral":
		default:
			return false, nil, nil
		}
	}
	return final.State == "passed", nil, nil
}

// CarryWindow is how old the owner's passkey approval may be when it carries
// to a same-patch replay (ADR-0024).
const CarryWindow = 24 * time.Hour

// carryApproval turns an approval carried across a base change into a merge
// wait for the replayed head, after CI passed on it (ADR-0024). It runs right
// after the task moved to your_review. Every guard failure drops the carry and
// leaves the task in your_review, as if there had been no carry.
func (w *Watcher) carryApproval(ctx context.Context, task store.Task, pr store.PR) error {
	// As in actPR: take the lock before reading the carry and the task, so a
	// send-back or replay cannot start between these reads, the GitHub
	// approval and the recorded wait.
	unlock := w.Store.LockPRDecision()
	defer unlock()
	c, ok, err := w.Store.CarriedApproval(ctx, task.ID)
	if err != nil || !ok {
		return err
	}
	// drop logs only the reason and an API status: an error can hold a
	// response body or a token.
	drop := func(reason string, cause error) error {
		if w.Log != nil {
			args := []any{"task", task.ID, "reason", reason}
			var api *github.APIError
			if errors.As(cause, &api) {
				args = append(args, "status", api.Status)
			}
			w.Log.Warn("merge approval not carried", args...)
		}
		return w.Store.DropCarriedApproval(ctx, c)
	}
	if c.ReplayCommit == "" || c.ReplayCommit != pr.HeadSHA {
		return drop("head is not the same-patch replay", nil)
	}
	t, err := w.Store.Task(ctx, task.ID)
	if err != nil {
		return err
	}
	if t.Status != "your_review" || t.Candidate != pr.HeadSHA || t.Verdict != "approve" || t.External {
		return drop("task is not waiting for review of the replay", nil)
	}
	if w.now().Sub(c.ApprovedAt) > CarryWindow {
		return drop("approval is older than 24 hours", nil)
	}
	tok, err := w.GitHub.RepoToken(ctx, pr.Repo, github.ReadPermissions)
	if err != nil {
		return drop("could not read the PR", err)
	}
	live, err := w.GitHub.GetPull(ctx, tok, pr.Repo, pr.Number)
	if err != nil {
		return drop("could not read the PR", err)
	}
	if live.State != "open" || live.Merged || live.HeadSHA != pr.HeadSHA || live.BaseRef != pr.BaseBranch || live.HeadRef != pr.Branch || live.NodeID == "" {
		return drop("PR changed", nil)
	}
	current, err := w.GitHub.ContainsBase(ctx, tok, pr.Repo, pr.BaseBranch, pr.HeadSHA)
	if err != nil {
		return drop("could not compare the head with the base branch", err)
	}
	if !current {
		return drop("head lacks the base branch tip", nil)
	}
	if w.Users == nil {
		return drop("no user authorization", nil)
	}
	app, _, err := w.GitHub.InstallationForRepo(ctx, pr.Repo)
	if err != nil {
		return drop("no user token", err)
	}
	access, err := w.Users.Access(ctx, app)
	if err != nil {
		// Covers github.ErrUserNotLinked. Never log the error itself.
		return drop("no user token", nil)
	}
	user := github.Token{Value: access}
	if err = w.GitHub.ApprovePull(ctx, user, pr.Repo, pr.Number, pr.HeadSHA); err != nil {
		return drop("could not approve the replayed head", err)
	}
	// As in actPR: count workflows from the second the ready request begins.
	since := w.now().Truncate(time.Second)
	if live.Draft {
		if err = w.GitHub.MarkReady(ctx, user, live.NodeID); err != nil {
			return drop("could not mark the PR ready", err)
		}
		if live, err = w.GitHub.GetPull(ctx, tok, pr.Repo, pr.Number); err != nil {
			return drop("could not read the PR", err)
		}
		if live.Draft {
			return drop("PR is still a draft", nil)
		}
	}
	wait := store.MergeWait{ApprovalID: c.ApprovalID, Head: pr.HeadSHA, BaseSHA: live.BaseSHA, Method: c.Method, WorkflowSince: since, StartedAt: w.now()}
	if err = w.Store.CarryToMergeWait(ctx, pr, c, wait); err != nil {
		if derr := drop("could not record the merge wait", nil); derr != nil || errors.Is(err, store.ErrNotFound) {
			return derr
		}
		return err
	}
	return nil
}

// requiredFailing keeps the failing names that are named required checks.
func requiredFailing(required, failing []string) []string {
	var out []string
	for _, name := range failing {
		if slices.Contains(required, name) {
			out = append(out, name)
		}
	}
	return out
}

// A re-run supersedes its draft job. Exclude Frosty before grouping, even
// when a required context has the same name as one of our checks.
func latestChecks(runs []github.CheckRunState, apps []*github.App) []github.CheckRunState {
	latest := make(map[string]github.CheckRunState)
	for _, r := range runs {
		if slices.ContainsFunc(apps, r.FromApp) {
			continue
		}
		prev, ok := latest[r.Name]
		if !ok || newer(r, prev) {
			latest[r.Name] = r
		}
	}
	// If the response cannot establish an order, keep both reports so that
	// an ambiguous success cannot mask a pending or failed run.
	return slices.DeleteFunc(runs, func(r github.CheckRunState) bool {
		return slices.ContainsFunc(apps, r.FromApp) || newer(latest[r.Name], r)
	})
}
func newer(a, b github.CheckRunState) bool {
	if !a.StartedAt.IsZero() && !b.StartedAt.IsZero() && !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.After(b.StartedAt)
	}
	return a.ID > b.ID
}
