package web

import (
	"fmt"

	"github.com/bketelsen/frosty/internal/store"
)

// taskActions is what the "task-actions" template renders. The Work page rows
// and the task page both build it with actionsFor, so they offer the same
// actions for the same task.
type taskActions struct {
	ID                    int64
	PR                    *store.PRDetails
	Review, Approve       bool
	Retry, Withdraw, Stop bool
	// Recheck puts a ci_failed task back into ci.
	Recheck  bool
	Updating bool
	// RunNext moves a queued task to the front of the queue (ADR-0023).
	RunNext   bool
	StopTitle string
	// Grant is the passkey summary for giving the task one more attempt
	// (ADR-0020), set only when passkeys are on and the task is eligible.
	Grant, GrantBinding string
}

func grantSummary(t store.Task) string {
	return fmt.Sprintf("Give task %d (%s) one more attempt: %d of %d used, %d allowed after this", t.ID, t.Name, t.AttemptsUsed, t.Allowed(), t.Allowed()+1)
}

// actionsWithGrant adds the passkey grant to actionsFor when the server can
// take passkey actions.
func (s *Server) actionsWithGrant(task store.Task, pr *store.PRDetails, activeRun bool) taskActions {
	a := actionsFor(task, pr, activeRun)
	if s.keys != nil && store.CanGrantAttempt(task) {
		a.Grant, a.GrantBinding = grantSummary(task), store.GrantBinding(task)
	}
	return a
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
	case "ci_failed":
		a.Recheck = prOpen && !task.External
		a.Review = pr != nil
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
		a.Withdraw, a.RunNext = true, task.Priority == 0
	}
	return a
}
