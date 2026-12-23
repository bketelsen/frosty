package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type workPage struct {
	pageLayout
	Questions                          []store.Question
	Configured                         bool
	NeedCount, OpenPRs, MergedThisWeek int
	PRs                                map[int64]*store.PRDetails
	Batches                            []pendingBatch
	Reruns                             []store.Rerun
	Needs, Queued, Finished            []store.Task
	Running                            []runningRow
	Events                             []store.Event
	ActiveRuns                         map[int64]bool
	// Outside counts open pull requests from outside Frosty (ADR-0033).
	OutsideContributors, OutsideAutomation, OutsideDependabot int
}

// OutsideTotal is every open pull request from outside Frosty.
func (p workPage) OutsideTotal() int {
	return p.OutsideContributors + p.OutsideAutomation + p.OutsideDependabot
}

func (workPage) CanRetry(task store.Task) bool {
	return canRetry(task)
}

type runningRow struct {
	store.Task
	Attempt  int
	Elapsed  string
	Segments []segment
}

type segment struct{ Label, State string }

func progress(t store.Task) runningRow {
	row := runningRow{Task: t, Attempt: min(t.Allowed(), max(0, t.AttemptsUsed))}
	row.Round = max(1, t.Round)
	if t.StartedAt != nil {
		row.Elapsed = max(0, time.Since(*t.StartedAt).Truncate(time.Second)).String()
	} else {
		row.Elapsed = "0s"
	}
	steps, labels := []string{"implement", "acceptance", "review", "publish", "ci"}, []string{"Implement", "Acceptance", "Review", "Publish", "CI"}
	switch t.Status {
	case "updating":
		// The replay review is free; only a correction's implement step is charged.
		steps, labels = []string{"replay", "replay_review", "publish"}, []string{"Replay", "Review", "Publish"}
	case "merging":
		steps, labels = []string{"merging"}, []string{"Merging"}
		t.Step = "merging"
	}
	current := max(0, slices.Index(steps, t.Step))
	if t.Status == "updating" && slices.Contains([]string{"implement", "acceptance", "review"}, t.Step) {
		current = 1
	}
	for i, label := range labels {
		state := ""
		if i < current {
			state = "done"
		} else if i == current {
			state = "now"
		}
		row.Segments = append(row.Segments, segment{label, state})
	}
	return row
}

func (s *Server) readWork(ctx context.Context) (workPage, error) {
	id, _ := tsauth.FromContext(ctx)
	p := workPage{pageLayout: pageLayout{Identity: id, GitHubConfigured: s.github != nil}, Configured: s.stageflow}
	var err error
	if p.Events, err = s.st.RecentEvents(ctx, activityLimit); err != nil {
		return p, err
	}
	awaiting, err := s.st.BatchesAwaiting(ctx)
	if err != nil {
		return p, err
	}
	if p.Batches, err = s.pendingBatches(ctx, awaiting); err != nil {
		return p, err
	}
	if p.Questions, err = s.st.OpenQuestions(ctx); err != nil {
		return p, err
	}
	if p.Reruns, err = s.st.RequestedReruns(ctx); err != nil {
		return p, err
	}
	tasks, err := s.st.TasksByStatus(ctx)
	if err != nil {
		return p, err
	}
	prs, err := s.st.PRs(ctx)
	if err != nil {
		return p, err
	}
	p.PRs = make(map[int64]*store.PRDetails, len(prs))
	for i := range prs {
		pr := &prs[i]
		p.PRs[pr.TaskID] = pr
		if pr.State == "open" {
			p.OpenPRs++
		}
	}
	open, err := s.st.OpenSteps(ctx)
	if err != nil {
		return p, err
	}
	p.ActiveRuns = make(map[int64]bool)
	stages := make(map[int64]string)
	for _, step := range open {
		p.ActiveRuns[step.TaskID] = step.Status == "running" && step.RunID != ""
		stages[step.TaskID] = step.Name
	}
	year, week := time.Now().UTC().ISOWeek()
	for _, task := range tasks {
		switch task.Status {
		case "needs_scope", "budget_exhausted", "error", "your_review", "ci_failed", "publish_refused", "stale_base":
			p.Needs = append(p.Needs, task)
		case "approved":
			p.Needs = append(p.Needs, task)
		case "running", "publishing", "ci", "updating", "merging":
			if task.Step == delivery.WaitingForCapacity {
				task.Step = stages[task.ID]
				row := progress(task)
				row.Segments = []segment{{delivery.WaitingForCapacity, "now"}}
				p.Running = append(p.Running, row)
			} else {
				p.Running = append(p.Running, progress(task))
			}
		case "queued", "reviewed":
			p.Queued = append(p.Queued, task)
		case "merged", "closed", "withdrawn", "denied":
			if task.Status == "merged" && task.FinishedAt != nil {
				if y, w := task.FinishedAt.UTC().ISOWeek(); y == year && w == week {
					p.MergedThisWeek++
				}
			}
			p.Finished = append(p.Finished, task)
		}
	}
	counts, err := s.st.ExternalPRCounts(ctx)
	if err != nil {
		return p, err
	}
	p.OutsideContributors, p.OutsideAutomation, p.OutsideDependabot = counts[store.ClassContributor], counts[store.ClassAutomation], counts[store.ClassDependabot]
	p.NeedCount = len(p.Batches) + len(p.Needs) + len(p.Reruns) + len(p.Questions)
	if p.OutsideContributors > 0 {
		p.NeedCount++
	}
	slices.SortStableFunc(p.Finished, func(a, b store.Task) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	p.Finished = p.Finished[:min(10, len(p.Finished))]
	// Show the queue in the order it runs (ADR-0023).
	slices.SortStableFunc(p.Queued, func(a, b store.Task) int { return b.Priority - a.Priority })
	return p, nil
}

func (s *Server) workAction(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "invalid task", 400)
		return
	}
	if r.PathValue("action") == "retry" {
		err = s.st.RetryTask(r.Context(), id)
	} else if r.PathValue("action") == "stop" || r.PathValue("action") == "withdraw" {
		err = s.st.WithdrawTask(r.Context(), id)
	} else if r.PathValue("action") == "recheck" {
		err = s.st.RecheckCI(r.Context(), id)
	} else if r.PathValue("action") == "prioritize" {
		err = s.st.PrioritizeTask(r.Context(), id)
	} else {
		http.NotFound(w, r)
		return
	}
	switch {
	case errors.Is(err, store.ErrUpdatingPR):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "task unavailable for this action", http.StatusConflict)
	case err != nil:
		http.Error(w, "failed to update task", 500)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
