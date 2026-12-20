package ci

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
)

// Labeler keeps github.ReadyLabel on Frosty's open PRs in step with their
// state (ADR-0016). A PR carries it while every gate has passed: in Your
// review, approved, or merging. Frosty records what it last set, so a label
// someone else removes stays off until the PR's state changes.
type Labeler struct {
	Store  *store.Store
	GitHub *github.Client
	Log    *slog.Logger
}

// Loop syncs labels now and then every interval until ctx ends.
func (l *Labeler) Loop(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		_ = l.Sync(ctx) // Sync logs each failure.
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sync adds or removes the label wherever a PR's state and the label Frosty
// last set differ. A PR that fails is retried on the next call.
func (l *Labeler) Sync(ctx context.Context) error {
	work, err := l.Store.ReadyLabelWork(ctx)
	if err != nil {
		if ctx.Err() == nil && l.Log != nil {
			l.Log.Warn("could not list PRs for the ready-for-human label")
		}
		return err
	}
	var errs []error
	for _, w := range work {
		if err := l.sync(ctx, w); err != nil {
			errs = append(errs, err)
			if l.Log != nil {
				// APIError.Error includes the response message; log only the status.
				status := 0
				var api *github.APIError
				if errors.As(err, &api) {
					status = api.Status
				}
				l.Log.Warn("could not update the ready-for-human label", "repo", w.Repo, "number", w.Number, "add", w.Want, "status", status)
			}
		}
	}
	return errors.Join(errs...)
}

func (l *Labeler) sync(ctx context.Context, w store.ReadyLabel) error {
	if w.Want {
		green, err := l.headGreen(ctx, w)
		if err != nil || !green {
			return err
		}
	}
	tok, err := l.GitHub.RepoToken(ctx, w.Repo, github.PublishPermissions)
	if err != nil {
		return err
	}
	if w.Want {
		err = l.GitHub.AddLabel(ctx, tok, w.Repo, w.Number, github.ReadyLabel)
	} else {
		err = l.GitHub.RemoveLabel(ctx, tok, w.Repo, w.Number, github.ReadyLabel)
	}
	if err != nil {
		return err
	}
	return l.Store.SetReadyLabel(ctx, w.TaskID, w.Want)
}

// headGreen applies core's triage rule before adding the label, because the
// triage workflow removes a label added while its rule says the head is not
// green.
func (l *Labeler) headGreen(ctx context.Context, w store.ReadyLabel) (bool, error) {
	tok, err := l.GitHub.RepoToken(ctx, w.Repo, github.ReadPermissions)
	if err != nil {
		return false, err
	}
	runs, err := l.GitHub.CheckRuns(ctx, tok, w.Repo, w.HeadSHA)
	if err != nil {
		return false, err
	}
	statuses, err := l.GitHub.CombinedStatus(ctx, tok, w.Repo, w.HeadSHA)
	if err != nil {
		return false, err
	}
	return triageGreen(runs, statuses), nil
}

// triageGreen is the readiness rule of core's pr-triage workflow
// (evaluateChecks and newestCheckRuns in .github/workflows/pr-triage.yml,
// core ADR-0077), the same at every core commit the fleet pins. It counts
// check runs from every event and App, keeps the newest run of each name per
// App, and leaves out the triage job's own runs (names starting with
// "pr-triage"). Each must be completed with success, neutral or skipped, and
// no commit status may be pending, failure or error. A head without checks is
// green to triage.
func triageGreen(runs []github.CheckRunState, statuses []github.StatusState) bool {
	type key struct{ app, name string }
	groups := make(map[key][]github.CheckRunState)
	for _, r := range runs {
		if strings.HasPrefix(r.Name, "pr-triage") {
			continue
		}
		app := r.App
		if r.AppID != 0 {
			app = strconv.FormatInt(r.AppID, 10)
		}
		k := key{app, r.Name}
		groups[k] = append(groups[k], r)
	}
	for _, group := range groups {
		if !slices.ContainsFunc(group, func(r github.CheckRunState) bool { return r.ID <= 0 }) {
			group = []github.CheckRunState{slices.MaxFunc(group, func(a, b github.CheckRunState) int { return cmp.Compare(a.ID, b.ID) })}
		}
		for _, r := range group {
			if r.Status != "completed" {
				return false
			}
			switch r.Conclusion {
			case "success", "neutral", "skipped":
			default:
				return false
			}
		}
	}
	for _, s := range statuses {
		switch s.State {
		case "pending", "failure", "error":
			return false
		}
	}
	return true
}
