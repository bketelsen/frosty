package ci

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
)

const readyRecheck = 5 * time.Minute

// Labeler reconciles a GitHub signal, not an approval or CI decision
// (ADR-0031). Only its worker calls Sync; the marker in the store, not the
// probe cache, prevents re-adding a withdrawn label after a restart.
type Labeler struct {
	Store  *store.Store
	GitHub *github.Client
	Log    *slog.Logger
	Now    func() time.Time

	probes map[store.ReadyLabel]readyProbe
}

type readyProbe struct {
	next    time.Time
	unknown bool // the preceding probe could not verify the label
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

// Sync reconciles pending adds and state exits every pass, and paces reads
// for PRs that already had an add claimed in this ready period.
func (l *Labeler) Sync(ctx context.Context) error {
	work, err := l.Store.ReadyLabelWork(ctx)
	if err != nil {
		if ctx.Err() == nil && l.Log != nil {
			l.Log.Warn("could not list PRs for the ready-for-human label")
		}
		return err
	}
	now := time.Now
	if l.Now != nil {
		now = l.Now
	}
	probes := make(map[store.ReadyLabel]readyProbe)
	var errs []error
	for _, w := range work {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		if w.Merging && w.Claim == store.ReadyLabelIssued {
			continue // The merge wait owns check drift here.
		}
		probe := l.probes[w]
		if now().Before(probe.next) {
			probes[w] = probe
			continue
		}
		err := l.sync(ctx, w, &probe)
		if err != nil {
			errs = append(errs, err)
			if l.Log != nil && ctx.Err() == nil {
				// APIError.Error includes the response message; log only the status.
				status := 0
				var api *github.APIError
				if errors.As(err, &api) {
					status = api.Status
				}
				l.Log.Warn("could not reconcile the ready-for-human label", "repo", w.Repo, "number", w.Number, "status", status)
			}
		}
		if err != nil || w.Claim == store.ReadyLabelUnconfirmed || (w.Want && w.Claim == store.ReadyLabelIssued) {
			probe.next = now().Add(readyRecheck)
			probes[w] = probe
		}
	}
	l.probes = probes
	return errors.Join(errs...)
}

func (l *Labeler) sync(ctx context.Context, w store.ReadyLabel, probe *readyProbe) error {
	tok, err := l.GitHub.RepoToken(ctx, w.Repo, github.ReadPermissions)
	if err != nil {
		probe.unknown = true
		return err
	}
	live, err := l.livePull(ctx, tok, w)
	if err != nil {
		probe.unknown = true
		return err // Never delete if we cannot confirm an open PR and the label.
	}
	if live.State != "open" {
		probe.unknown = false
		return nil // The Reconciler records the close.
	}
	if w.Claim == store.ReadyLabelUnconfirmed {
		// Absence is not completion: an ambiguous POST could still land
		// after this read, including after the replay has changed the head.
		if !live.HasReadyLabel {
			return nil
		}
		return l.withdraw(ctx, w)
	}
	if !w.Want {
		if live.HasReadyLabel {
			return l.withdraw(ctx, w)
		}
		_, err := l.Store.RecordReadyLabel(ctx, w, store.ReadyLabelUnclaimed)
		return err
	}
	if w.Claim == store.ReadyLabelIssued && !live.HasReadyLabel {
		probe.unknown = false
		return nil // Do not re-arm the add, regardless of who removed the label.
	}
	green := readyTarget(w, live)
	if green {
		green, err = l.headGreen(ctx, tok, w)
	}
	if w.Claim == store.ReadyLabelUnclaimed {
		if err != nil || !green {
			return err
		}
		// Reread the live head after the check queries. GitHub's label write
		// does not support an expected head, so this cannot be atomic.
		alreadyLabeled := live.HasReadyLabel
		live, err = l.livePull(ctx, tok, w)
		if err != nil || !readyTarget(w, live) {
			return err
		}
		return l.add(ctx, w, alreadyLabeled || live.HasReadyLabel)
	}
	withdraw := !green && (err == nil || probe.unknown)
	probe.unknown = err != nil
	if withdraw {
		if err != nil && l.Log != nil {
			l.Log.Warn("withdrawing ready-for-human after consecutive unreadable probes", "repo", w.Repo, "number", w.Number)
		}
		return errors.Join(err, l.withdraw(ctx, w))
	}
	return err
}

func (l *Labeler) livePull(ctx context.Context, tok github.Token, w store.ReadyLabel) (github.Pull, error) {
	live, err := l.GitHub.GetPull(ctx, tok, w.Repo, w.Number)
	if err == nil && live.State == "open" && !live.ReadyLabelKnown {
		err = errors.New("github: PR response omitted labels")
	}
	return live, err
}

func readyTarget(w store.ReadyLabel, live github.Pull) bool {
	return live.State == "open" && live.HeadSHA == w.HeadSHA && live.BaseRef == w.BaseBranch
}

func (l *Labeler) add(ctx context.Context, w store.ReadyLabel, present bool) error {
	if present {
		_, err := l.Store.RecordReadyLabel(ctx, w, store.ReadyLabelIssued)
		return err
	}
	tok, err := l.GitHub.RepoToken(ctx, w.Repo, github.PublishPermissions)
	if err != nil {
		return err
	}
	claimed, err := l.Store.RecordReadyLabel(ctx, w, store.ReadyLabelUnconfirmed)
	if err != nil || !claimed {
		return err
	}
	w.Claim = store.ReadyLabelUnconfirmed
	err = l.GitHub.AddLabel(ctx, tok, w.Repo, w.Number, github.ReadyLabel)
	if err == nil {
		// If a replay or other state change won, the snapshot no longer
		// matches. Leave the unconfirmed claim for cleanup, not adoption.
		_, err = l.Store.RecordReadyLabel(ctx, w, store.ReadyLabelIssued)
		return err
	}
	var api *github.APIError
	if errors.As(err, &api) {
		switch api.Status {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
			// GitHub explicitly refused the write; only then re-arm the add.
			_, releaseErr := l.Store.RecordReadyLabel(ctx, w, store.ReadyLabelUnclaimed)
			return errors.Join(err, releaseErr)
		}
	}
	return err // A lost reply may still have written a label; keep the claim.
}

func (l *Labeler) withdraw(ctx context.Context, w store.ReadyLabel) error {
	tok, err := l.GitHub.RepoToken(ctx, w.Repo, github.PublishPermissions)
	if err != nil {
		return err
	}
	current, err := l.Store.ReadyLabelCurrent(ctx, w)
	if err != nil || !current {
		return err
	}
	err = l.GitHub.RemoveLabel(ctx, tok, w.Repo, w.Number, github.ReadyLabel)
	// Keep an issued claim if still eligible: a green rerun cannot add it
	// again. An unconfirmed claim becomes issued only after cleanup.
	if err == nil {
		if !w.Want {
			_, err = l.Store.RecordReadyLabel(ctx, w, store.ReadyLabelUnclaimed)
		} else if w.Claim == store.ReadyLabelUnconfirmed {
			_, err = l.Store.RecordReadyLabel(ctx, w, store.ReadyLabelIssued)
		}
	}
	return err
}

// headGreen combines core triage with current CI evidence without changing
// the watcher's result. A known non-green report can end the probe early;
// a read error or missing required evidence never justifies adding a label.
func (l *Labeler) headGreen(ctx context.Context, tok github.Token, w store.ReadyLabel) (bool, error) {
	snosi := snosiCI(w.Repo)
	runs, workflows, runsErr := l.GitHub.ReadyLabelRuns(ctx, tok, w.Repo, w.HeadSHA)
	if !triageGreen(runs, nil) {
		return false, nil
	}
	if snosi {
		for _, r := range workflows {
			if r.HeadSHA == w.HeadSHA && r.Event == "pull_request" && !triageRunGreen(r.Status, r.Conclusion) {
				return false, nil
			}
		}
	}
	statuses, statusErr := l.GitHub.ReadyLabelStatuses(ctx, tok, w.Repo, w.HeadSHA)
	if !triageGreen(nil, statuses) {
		return false, nil
	}
	readErr := errors.Join(runsErr, statusErr)
	required, err := l.GitHub.RequiredChecks(ctx, tok, w.Repo, w.BaseBranch)
	if err != nil {
		return false, errors.Join(readErr, err)
	}
	if len(required.Warnings) > 0 {
		return false, errors.Join(readErr, errors.New("github: required checks unavailable for ready label"))
	}
	apps := l.GitHub.Apps()
	if readErr != nil {
		// An incomplete read can disprove green but never establish it.
		// Keep snosi's exact-head filtering. Elsewhere only joined PR
		// jobs can establish an additional blocker: a job with no event
		// on a partial snapshot might be a push.
		var observed Result
		if snosi {
			observed, _ = snosiResult(w.HeadSHA, required.Names, runs, statuses, workflows, time.Minute, apps)
		} else {
			joinedPR := slices.DeleteFunc(runs, func(r github.CheckRunState) bool { return r.Event != "pull_request" })
			observed = Evaluate(required.Names, joinedPR, nil, time.Minute, apps)
		}
		if len(observed.Failing) > 0 || observed.hasPendingReport {
			return false, nil
		}
		return false, readErr
	}
	if snosi {
		result, _ := snosiResult(w.HeadSHA, required.Names, runs, statuses, workflows, time.Minute, apps)
		return result.State == "passed", nil
	}
	// Triage's newest run may be from a push while an older PR job is
	// pending or failed. Like the watcher, evaluate all joined check runs
	// under the PR rules, without collapsing by name or counting workflows.
	if Evaluate(required.Names, runs, statuses, time.Minute, apps).State != "passed" {
		return false, nil
	}
	// Keep the label's stricter newest-job requirement for PR CI. An older
	// success alone cannot satisfy a required name after the job is skipped.
	prRuns := slices.DeleteFunc(runs, func(r github.CheckRunState) bool {
		return r.Event != "" && r.Event != "pull_request"
	})
	return Evaluate(required.Names, triageRuns(prRuns), statuses, time.Minute, apps).State == "passed", nil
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
	for _, r := range triageRuns(runs) {
		if !triageRunGreen(r.Status, r.Conclusion) {
			return false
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

func triageRunGreen(status, conclusion string) bool {
	return status == "completed" && (conclusion == "success" || conclusion == "neutral" || conclusion == "skipped")
}

func triageRuns(runs []github.CheckRunState) []github.CheckRunState {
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
	var newest []github.CheckRunState
	for _, group := range groups {
		if slices.ContainsFunc(group, func(r github.CheckRunState) bool { return r.ID <= 0 }) {
			newest = append(newest, group...)
		} else {
			newest = append(newest, slices.MaxFunc(group, func(a, b github.CheckRunState) int { return cmp.Compare(a.ID, b.ID) }))
		}
	}
	return newest
}
