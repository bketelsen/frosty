package ci

import (
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
)

func snosiCI(repo string) bool {
	return strings.EqualFold(strings.TrimSpace(repo), "frostyard/snosi")
}

func snosiResult(head string, required []string, checks []github.CheckRunState, statuses []github.StatusState, workflows []github.WorkflowRun, elapsed time.Duration, apps []*github.App) (Result, []store.CheckFailure) {
	workflows = slices.DeleteFunc(workflows, func(r github.WorkflowRun) bool {
		return r.HeadSHA != head || r.Event != "pull_request"
	})
	checks = slices.DeleteFunc(checks, func(r github.CheckRunState) bool {
		if slices.ContainsFunc(apps, r.FromApp) {
			return true
		}
		if r.Event == "" && r.App != "github-actions" {
			return false // a third-party check without Actions event metadata
		}
		// Use Actions jobs only to satisfy named requirements. A workflow's
		// own result covers its optional jobs, regardless of job names, jobs
		// not yet reported, or stale jobs from earlier attempts. The run list
		// reports the current attempt of each run ID; reruns don't add a row.
		return r.Event != "pull_request" || !slices.Contains(required, r.Name)
	})
	result, failures := evaluate(required, checks, statuses, workflows, elapsed, apps)
	if result.State == "passed" {
		result.Summary = "CI passed on reported evidence"
	}
	return result, failures
}
