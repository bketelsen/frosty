package ci

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
)

// ReconcileInterval is how often the Reconciler reads PRs from GitHub.
// Webhooks normally report a change within seconds; this bounds the delay
// when one is missed.
const ReconcileInterval = 5 * time.Minute

// Reconciler is the fallback for a missed pull_request webhook. For each open
// PR whatever its task's status (store.OwnerWaitPRs; tasks in ci or merging
// are left to the CI watcher) it reads the PR from
// GitHub and applies what a webhook would have: a merge, a close, or a push
// to the branch outside Frosty. It never writes to GitHub.
type Reconciler struct {
	Store  *store.Store
	GitHub *github.Client
	Log    *slog.Logger
}

// Loop reconciles now and then every interval until ctx ends.
func (r *Reconciler) Loop(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		_ = r.Sync(ctx) // Sync logs each failure.
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sync reconciles every waiting PR once. A PR that fails is retried on the
// next call.
func (r *Reconciler) Sync(ctx context.Context) error {
	prs, err := r.Store.OwnerWaitPRs(ctx)
	if err != nil {
		if ctx.Err() == nil && r.Log != nil {
			r.Log.Warn("could not list PRs to reconcile")
		}
		return err
	}
	var errs []error
	for _, p := range prs {
		if err := r.sync(ctx, p); err != nil {
			errs = append(errs, err)
			if r.Log != nil && ctx.Err() == nil {
				// APIError.Error includes the response message; log only the status.
				status := 0
				var api *github.APIError
				if errors.As(err, &api) {
					status = api.Status
				}
				r.Log.Warn("could not reconcile PR", "repo", p.Repo, "number", p.Number, "status", status)
			}
		}
	}
	return errors.Join(errs...)
}

func (r *Reconciler) sync(ctx context.Context, p store.PR) error {
	tok, err := r.GitHub.RepoToken(ctx, p.Repo, github.ReadPermissions)
	if err != nil {
		return err
	}
	live, err := r.GitHub.GetPull(ctx, tok, p.Repo, p.Number)
	if err != nil {
		return err
	}
	switch {
	case live.State == "closed":
		return r.Store.ApplyPRNotice(ctx, p.Repo, p.Number, "closed", live.HeadSHA, live.Merged)
	case live.HeadSHA != "" && live.HeadSHA != p.HeadSHA:
		return r.Store.ApplyPRNotice(ctx, p.Repo, p.Number, "synchronize", live.HeadSHA, false)
	}
	return nil
}
