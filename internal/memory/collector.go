// Package memory refreshes watch snapshots from GitHub.
package memory

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/bketelsen/frosty/internal/extprs"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

type Collector struct {
	Store  *store.Store
	Reader ghread.Reader
	Now    func() time.Time
	Log    *slog.Logger
	// External, when set, reads outside pull requests on every watch pass
	// (ADR-0033). It shares the watch schedule; there is no second poller.
	External *extprs.Scanner
	active   singleflight.Group
}

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

func (c *Collector) Refresh(ctx context.Context, repo string) (store.Snapshot, error) {
	return c.refresh(ctx, repo, false)
}

func (c *Collector) refresh(ctx context.Context, repo string, dueOnly bool) (store.Snapshot, error) {
	repo, err := ghread.ValidRepo(repo)
	if err != nil {
		return store.Snapshot{}, err
	}
	// A save and the periodic scan can both notice the same new watch.
	v, err, _ := c.active.Do(repo, func() (any, error) {
		current, err := c.Store.GetMemory(ctx, "watch:"+repo)
		if err != nil {
			return store.Snapshot{}, err
		}
		w := current.(store.Watch)
		if dueOnly && (!w.Enabled || w.NextDue.After(c.now())) {
			return store.Snapshot{}, nil
		}
		return c.observe(ctx, w)
	})
	return v.(store.Snapshot), err
}

const retryPrefix = ". Retrying at "

func failureReason(message string) string {
	reason, _, _ := strings.Cut(message, retryPrefix)
	return reason
}

func (c *Collector) observe(ctx context.Context, w store.Watch) (store.Snapshot, error) {
	snap, items, err := c.fetch(ctx, w.Repo)
	var next time.Time
	last, attention, errText := w.LastSuccess, w.Attention, ""
	var outside extprs.Result
	if c.External != nil {
		// Pull discovery does not depend on the legacy snapshot endpoints.
		var outsideErr error
		outside, outsideErr = c.External.Run(ctx, w.Repo)
		// The failure is stored with the scan and shown on /prs, where its
		// rows are marked stale; the watch itself is not failed by it.
		if outsideErr != nil && c.Log != nil {
			c.Log.Warn("outside pull request read failed", "repo", w.Repo)
		}
	}
	if err != nil {
		next = c.now().Add(15 * time.Minute)
		errText = "Collection failed: " + err.Error() + retryPrefix + next.Local().Format("15:04") + "."
	} else {
		if err := c.Store.SaveSnapshot(ctx, snap, items); err != nil {
			return store.Snapshot{}, err
		}
		last = snap.ObservedAt
		next = last.Truncate(time.Hour).Add(time.Duration(w.EveryHours) * time.Hour)
		var flags []string
		if w.MinPRs > 0 && snap.PullRequests >= w.MinPRs {
			flags = append(flags, "Open PRs: "+strconv.Itoa(snap.PullRequests))
		}
		if w.MinFailures > 0 && snap.FailedWorkflows >= w.MinFailures {
			flags = append(flags, "Failing workflows: "+strconv.Itoa(snap.FailedWorkflows))
		}
		if outside.Open > 0 {
			flags = append(flags, "Outside PRs: "+strconv.Itoa(outside.Open))
		}
		if snap.State == "archived" {
			flags = append(flags, "Archived")
		}
		attention = strings.Join(flags, ", ")
	}
	if saveErr := c.Store.UpdateWatchResult(ctx, w.Repo, last, next, attention, errText); saveErr != nil {
		return snap, errors.Join(err, saveErr)
	}
	if attention != w.Attention || failureReason(errText) != failureReason(w.Error) {
		summary := errText
		if summary == "" {
			summary = attention
		}
		if summary == "" {
			summary = "Attention cleared"
		}
		_, eventErr := c.Store.AppendEvent(ctx, store.Event{Kind: "memory.watch", Subject: w.Repo, Summary: w.Repo + ": " + summary})
		err = errors.Join(err, eventErr)
	}
	return snap, err
}

type issue struct {
	Number       int
	Title, State string
	URL          string    `json:"html_url"`
	PullRequest  *struct{} `json:"pull_request"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type run struct {
	ID                       int64
	WorkflowID               int64 `json:"workflow_id"`
	Number                   int64 `json:"run_number"`
	Name, Status, Conclusion string
	Title                    string    `json:"display_title"`
	URL                      string    `json:"html_url"`
	Branch                   string    `json:"head_branch"`
	SHA                      string    `json:"head_sha"`
	UpdatedAt                time.Time `json:"updated_at"`
}

// Only local diagnostics and status codes may enter the watch or event log.
func readError(err error) error {
	var e *ghread.HTTPError
	if errors.As(err, &e) {
		switch e.Status {
		case 301, 302, 307, 308:
			return errors.New("repository renamed or moved")
		case 404:
			return errors.New("repository or resource unavailable (private or deleted, HTTP 404)")
		default:
			return errors.New(e.Error())
		}
	}
	return errors.New("GitHub request failed")
}

func (c *Collector) fetch(ctx context.Context, repo string) (store.Snapshot, []store.SnapshotItem, error) {
	var meta struct {
		Name          string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
		URL           string `json:"html_url"`
		Archived      bool
	}
	var snap store.Snapshot
	if _, err := c.Reader.JSON(ctx, repo, "", nil, &meta); err != nil {
		return snap, nil, readError(err)
	}
	if strings.ToLower(meta.Name) != repo {
		return snap, nil, errors.New("repository renamed or moved")
	}
	var issues []issue
	moreOpen, err := c.Reader.JSON(ctx, repo, "/issues", url.Values{"state": {"open"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {"100"}}, &issues)
	if err != nil {
		return snap, nil, readError(err)
	}
	var runs struct {
		Runs []run `json:"workflow_runs"`
	}
	moreRuns, err := c.Reader.JSON(ctx, repo, "/actions/runs", url.Values{"per_page": {"10"}, "branch": {meta.DefaultBranch}}, &runs)
	if err != nil {
		return snap, nil, readError(err)
	}
	snap = store.Snapshot{ID: rand.Text(), Repo: repo, URL: redact.Scrub(meta.URL), DefaultBranch: redact.Scrub(meta.DefaultBranch), State: "active", ObservedAt: c.now(), Runs: len(runs.Runs), MoreOpen: moreOpen, MoreRuns: moreRuns}
	if meta.Archived {
		snap.State = "archived"
	}
	items := make([]store.SnapshotItem, 0, len(issues)+snap.Runs)
	for _, i := range issues {
		kind, prefix := "issue", "issue:"
		if i.PullRequest != nil {
			kind, prefix = "pull_request", "pr:"
			snap.PullRequests++
		} else {
			snap.Issues++
		}
		items = append(items, store.SnapshotItem{Kind: kind, Ref: prefix + repo + "#" + strconv.Itoa(i.Number), URL: redact.Scrub(i.URL), Title: redact.Scrub(i.Title), State: i.State, UpdatedAt: i.UpdatedAt})
	}
	latest := make(map[int64]run)
	for _, r := range runs.Runs {
		title := r.Title
		if title == "" {
			title = r.Name
		}
		items = append(items, store.SnapshotItem{Kind: "run", Ref: "run:" + repo + "#" + strconv.FormatInt(r.ID, 10), URL: redact.Scrub(r.URL), Title: redact.Scrub(title), State: r.Status, Branch: redact.Scrub(r.Branch), SHA: r.SHA, Conclusion: r.Conclusion, UpdatedAt: r.UpdatedAt})
		if prev, ok := latest[r.WorkflowID]; r.Status == "completed" && (!ok || prev.Number < r.Number) {
			latest[r.WorkflowID] = r
		}
	}
	for _, r := range latest {
		switch r.Conclusion {
		case "failure", "startup_failure", "timed_out":
			snap.FailedWorkflows++
		}
	}
	return snap, items, nil
}

func (c *Collector) RunDue(ctx context.Context) error {
	watches, err := c.Store.DueWatches(ctx, c.now())
	if err != nil {
		return err
	}
	var failures []error
	for _, w := range watches {
		if ctx.Err() != nil {
			return errors.Join(ctx.Err(), errors.Join(failures...))
		}
		if _, err := c.refresh(ctx, w.Repo, true); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (c *Collector) Loop(ctx context.Context, tick time.Duration) {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		if err := c.RunDue(ctx); err != nil && ctx.Err() == nil && c.Log != nil {
			c.Log.Warn("watch collection failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
