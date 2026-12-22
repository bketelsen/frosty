package ci

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

type workflowReport struct {
	github.WorkflowRun
	ID      int `json:"id"`
	Attempt int `json:"run_attempt"`
}

func prWorkflow(name, status, conclusion string) workflowReport {
	return workflowReport{WorkflowRun: github.WorkflowRun{
		Name: name, HeadSHA: prtest.Head, SuiteID: 90, Event: "pull_request", Status: status, Conclusion: conclusion,
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), HTMLURL: "https://example.org/actions/runs/9",
	}, ID: 9, Attempt: 1}
}

func setWorkflows(t *testing.T, f *prtest.Fixture, runs ...workflowReport) {
	t.Helper()
	f.Mu.Lock()
	defer f.Mu.Unlock()
	var reports []string
	for _, run := range runs {
		body, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		reports = append(reports, string(body))
	}
	f.Workflows = strings.Join(reports, ",")
}

func TestSnosiHeadResult(t *testing.T) {
	queued := prWorkflow("build", "queued", "")
	red := prWorkflow("build-forky", "completed", "failure")
	green := red
	green.ID, green.SuiteID, green.Conclusion = 10, 91, "success"
	push, wrongHead := red, red
	push.Event = "push"
	wrongHead.HeadSHA = prtest.Moved
	for _, tc := range []struct {
		name, repo, state string
		reports           []workflowReport
		failing           []string
	}{
		{name: "path-filtered absence", repo: "SNOSI", state: "passed"},
		{name: "queued before jobs register", repo: "snosi", state: "pending", reports: []workflowReport{queued}},
		{name: "image red", repo: "snosi", state: "failed", reports: []workflowReport{red}, failing: []string{"build-forky"}},
		{name: "same name independent run cannot mask red", repo: "snosi", state: "failed", reports: []workflowReport{red, green}, failing: []string{"build-forky"}},
		{name: "skipped workflow", repo: "snosi", state: "passed", reports: []workflowReport{prWorkflow("forky-mechanics", "completed", "skipped")}},
		{name: "non-PR event", repo: "snosi", state: "passed", reports: []workflowReport{push}},
		{name: "wrong head", repo: "snosi", state: "passed", reports: []workflowReport{wrongHead}},
		{name: "other repo", repo: "sled", state: "passed", reports: []workflowReport{queued, red}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := prtest.NewRepo(t, "frostyard", strings.ToLower(tc.repo), false, "ci")
			f.Green = true
			setWorkflows(t, f, tc.reports...)
			r, err := HeadResult(t.Context(), f.Client, github.Token{Value: "read-only"}, "frostyard/"+tc.repo, "main", prtest.Head, time.Minute)
			if err != nil || r.State != tc.state || !slices.Equal(r.Failing, tc.failing) {
				t.Fatal(r, err)
			}
			if r.State == "pending" && !strings.Contains(r.Summary, "build") {
				t.Fatal(r.Summary)
			}
		})
	}
}

func TestSnosiWorkflowDoesNotReplaceRequiredCheck(t *testing.T) {
	f := prtest.NewRepo(t, "frostyard", "snosi", false, "ci")
	// Even a same-named successful workflow cannot provide the missing check;
	// neither can a check sent by Frosty's App or by a push workflow.
	f.Checks = `{"name":"ready-check","status":"completed","conclusion":"success","app":{"id":1}},{"name":"ready-check","status":"completed","conclusion":"success","app":{"slug":"github-actions"},"check_suite":{"id":91}}`
	push := prWorkflow("push build", "completed", "success")
	push.Event, push.ID, push.SuiteID = "push", 10, 91
	setWorkflows(t, f, prWorkflow("ready-check", "completed", "success"), push)
	r, err := HeadResult(t.Context(), f.Client, github.Token{Value: "read-only"}, f.PR.Repo, "main", prtest.Head, 2*time.Minute)
	if err != nil || r.State != "pending" || !slices.Equal(r.Missing, []string{"ready-check"}) {
		t.Fatal(r, err)
	}
}

func TestSnosiFrostyAndSkippedRunsAreNotCI(t *testing.T) {
	f := prtest.NewRepo(t, "frostyard", "snosi", false, "ci")
	f.NoRequired = true
	f.Checks = `{"name":"Frosty review","status":"completed","conclusion":"success","app":{"id":1}}`
	setWorkflows(t, f, prWorkflow("build-forky", "completed", "skipped"))
	r, err := HeadResult(t.Context(), f.Client, github.Token{Value: "read-only"}, f.PR.Repo, "main", prtest.Head, 2*time.Minute)
	if err != nil || r.State != "failed" || r.Summary != "No successful checks or workflows reported" || len(r.Failing) != 0 {
		t.Fatal(r, err)
	}
}

func TestSnosiWatcherRecheckUsesCurrentAttempt(t *testing.T) {
	f := prtest.NewRepo(t, "frostyard", "snosi", false, "ci")
	f.Green = true
	// A stale check from the first attempt is not a separate workflow run.
	f.Checks = `{"name":"ready-check","status":"completed","conclusion":"success"},{"name":"snow","status":"completed","conclusion":"failure","app":{"slug":"github-actions"},"check_suite":{"id":90}}`
	run := prWorkflow("forky-mechanics", "completed", "failure")
	setWorkflows(t, f, run)
	w := &Watcher{Store: f.Store, GitHub: f.Client, Now: func() time.Time { return f.PR.CreatedAt.Add(time.Minute) }}
	p := checkState(t, w, f.PR.TaskID, "ci_failed", "failed")
	if !slices.Equal(p.Failures, []store.CheckFailure{{Name: run.Name, URL: run.HTMLURL}}) {
		t.Fatal(p.Failures)
	}
	if err := f.RecheckCI(t.Context(), f.PR.TaskID); err != nil {
		t.Fatal(err)
	}
	start := prSummary(t, f.Store, f.PR.TaskID).CreatedAt
	w.Now = func() time.Time { return start.Add(time.Minute) }
	// GitHub keeps the same ID and creation time and advances run_attempt.
	run.Attempt, run.Status, run.Conclusion = 2, "in_progress", ""
	setWorkflows(t, f, run)
	checkState(t, w, f.PR.TaskID, "ci", "pending")
	run.Status, run.Conclusion = "completed", "success"
	setWorkflows(t, f, run)
	checkState(t, w, f.PR.TaskID, "your_review", "passed")
}

func TestSnosiMergeUsesWorkflowRunsOutsideReadyWindow(t *testing.T) {
	for _, tc := range []struct {
		name, repo, event, head, status, conclusion, result string
	}{
		{"rerun still active", "snosi", "pull_request", prtest.Head, "in_progress", "", "merging"},
		{"rerun failed", "snosi", "pull_request", prtest.Head, "completed", "failure", "ci_failed"},
		{"rerun cancelled", "snosi", "pull_request", prtest.Head, "completed", "cancelled", "ci_failed"},
		{"rerun passed", "snosi", "pull_request", prtest.Head, "completed", "success", "merged"},
		{"unrelated push", "snosi", "push", prtest.Head, "completed", "failure", "merged"},
		{"old head", "snosi", "pull_request", prtest.Moved, "completed", "failure", "merged"},
		{"other repo", "sled", "pull_request", prtest.Head, "completed", "failure", "merged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, w, task := mergingRepoTask(t, tc.repo)
			m, ok, err := f.MergeWait(t.Context(), task.ID)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			run := prWorkflow("build-forky", tc.status, tc.conclusion)
			run.Attempt, run.Event, run.HeadSHA = 2, tc.event, tc.head
			run.CreatedAt = m.WorkflowSince.Add(-time.Minute)
			if tc.event == "push" || tc.head != prtest.Head {
				run.CreatedAt = m.WorkflowSince.Add(time.Second)
			}
			setWorkflows(t, f, run)
			if done, err := w.Check(t.Context(), task.ID); err != nil || done != (tc.result != "merging") {
				t.Fatal(done, err)
			}
			got, err := f.Task(t.Context(), task.ID)
			if err != nil || got.Status != tc.result || (f.Operations() == "merge") != (tc.result == "merged") {
				t.Fatal(got.Status, f.Operations(), err)
			}
			if tc.result == "ci_failed" && got.Error != "CI did not pass: build-forky" {
				t.Fatal(got.Error)
			}
		})
	}
}
