package web

import "github.com/bketelsen/frosty/internal/store"

// taskActions is what the "task-actions" template renders. The Work page rows
// and the task page both build it with actionsFor, so they offer the same
// actions for the same task.
type taskActions struct {
	ID                    int64
	PR                    *store.PRDetails
	Review, Approve       bool
	Retry, Withdraw, Stop bool
	Updating              bool
	StopTitle             string
}

func canRetry(task store.Task) bool {
	return task.Status == "error" && task.Error != store.HeadChanged && task.Error != store.BranchChanged
}

// actionsFor decides which actions a task offers. activeRun reports a
// Stageflow run that Stop can cancel.
func actionsFor(task store.Task, pr *store.PRDetails, activeRun bool) taskActions {
	a := taskActions{ID: task.ID, PR: pr}
	prOpen := pr != nil && pr.State == "open"
	switch task.Status {
	case "your_review":
		if pr != nil {
			a.Review = true
			a.Approve = prOpen && pr.CIState == "passed" && pr.HeadSHA != ""
		}
	case "error":
		a.Retry, a.Withdraw, a.Stop = canRetry(task), true, activeRun
		if a.Stop {
			a.StopTitle = "Stop the Stageflow run and withdraw this task"
		}
	case "budget_exhausted", "publish_refused", "needs_scope":
		a.Withdraw = !prOpen
	case "running", "updating":
		if task.Status == "updating" && task.Step == "publish" {
			a.Updating = true
		} else {
			a.Stop = true
		}
	case "queued":
		a.Withdraw = true
	}
	return a
}
