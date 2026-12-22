package ci

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/webhook"
)

func TestEvaluate(t *testing.T) {
	type run = github.CheckRunState
	type status = github.StatusState
	client := fakeGitHub(t, nil, greenRun+`,{"name":"build","status":"completed","conclusion":"success","check_suite":{"id":101}},{"name":"build","status":"completed","conclusion":"failure","check_suite":{"id":102}}`, nil, "")
	jobs, _, err := client.CIRuns(t.Context(), github.Token{Value: "fixture"}, "o/r", headSHA)
	if err != nil || len(jobs) != 3 {
		t.Fatal(jobs, err)
	}
	pass, prPass, pushFail := jobs[0], jobs[1], jobs[2]
	skip := run{Name: "lint", Status: "completed", Conclusion: "skipped"}
	required := []string{"build", "lint"}
	for _, tc := range []struct {
		name             string
		required         []string
		runs             []run
		statuses         []status
		elapsed          time.Duration
		state            string
		missing, failing []string
		summary          string
	}{
		{name: "registration wait", runs: []run{pass}, elapsed: 59 * time.Second, state: "pending"},
		{name: "registered by time", runs: []run{pass}, elapsed: time.Minute, state: "passed"},
		{name: "registered by event with skipped job", runs: []run{prPass, skip}, state: "passed"},
		{name: "fail and cancel immediately", runs: []run{{Name: "test", Status: "completed", Conclusion: "failure"}, {Name: "lint", Status: "completed", Conclusion: "cancelled"}}, state: "failed", failing: []string{"test", "lint"}},
		{name: "status error immediately", statuses: []status{{Context: "lint", State: "error"}}, state: "failed", failing: []string{"lint"}},
		{name: "missing required name", required: required, runs: []run{prPass}, elapsed: 3 * time.Minute, state: "pending", missing: []string{"lint"}},
		{name: "skipped required name", required: required, runs: []run{prPass, skip}, state: "pending", missing: []string{"lint"}},
		{name: "status satisfies required name", required: required, runs: []run{prPass}, statuses: []status{{Context: "lint", State: "success"}}, state: "passed"},
		{name: "status alone waits for registration", required: []string{"lint"}, statuses: []status{{Context: "lint", State: "success"}}, state: "pending"},
		{name: "active status waits", statuses: []status{{Context: "lint", State: "pending"}}, elapsed: 2 * time.Minute, state: "pending"},
		{name: "same name pending blocks", runs: []run{prPass}, statuses: []status{{Context: "build", State: "pending"}}, state: "pending"},
		{name: "same name failure wins", runs: []run{prPass}, statuses: []status{{Context: "build", State: "failure"}}, state: "failed", failing: []string{"build"}},
		{name: "push event ignored", runs: []run{prPass, pushFail}, state: "passed"},
		{name: "push alone waits", runs: []run{pushFail}, elapsed: 119 * time.Second, state: "pending"},
		{name: "push alone no active checks", runs: []run{pushFail}, elapsed: 120 * time.Second, state: "failed", summary: "No checks reported"},
		{name: "optional failure ignored", required: []string{"build"}, runs: []run{prPass, {Name: "optional", Status: "completed", Conclusion: "failure"}}, state: "passed"},
		{name: "waiting for first job", elapsed: 119 * time.Second, state: "pending"},
		{name: "no active jobs", elapsed: 2 * time.Minute, state: "failed", summary: "No checks reported"},
		{name: "skipped only", runs: []run{skip}, elapsed: 2 * time.Minute, state: "failed", summary: "No checks reported"},
		{name: "running job blocks", runs: []run{prPass, {Name: "lint", Status: "in_progress"}}, elapsed: 2 * time.Minute, state: "pending"},
		{name: "own runs ignored", runs: []run{
			{Name: "Frosty acceptance", AppID: 7, Status: "completed", Conclusion: "success"},
			{Name: "Frosty review", AppID: 7, Status: "completed", Conclusion: "success"},
			{Name: "other", AppID: 8, Status: "completed", Conclusion: "success"},
		}, elapsed: 2 * time.Minute, state: "failed", summary: "No checks reported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(tc.required, tc.runs, tc.statuses, tc.elapsed, []*github.App{{AppID: 7}, {AppID: 8}})
			if got.State != tc.state || !slices.Equal(got.Missing, tc.missing) || !slices.Equal(got.Failing, tc.failing) || got.Summary == "" || tc.summary != "" && got.Summary != tc.summary {
				t.Errorf("got %+v, want state %s, missing %v, failing %v, summary %q", got, tc.state, tc.missing, tc.failing, tc.summary)
			}
		})
	}
}

const (
	headSHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	baseSHA  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	greenRun = `{"name":"build","status":"completed","conclusion":"success"}`
)

func watchTask(t *testing.T, elapsed time.Duration) (*Watcher, store.PR) {
	t.Helper()
	ctx := t.Context()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "ci.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	b, err := s.CreateBatch(ctx, "batch", []store.Task{{Repo: "o/r", Name: "test", PlanJSON: `{"base_sha":"` + baseSHA + `"}`}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	task, ok, err := s.NextQueued(ctx, 1, 1)
	if err != nil || !ok {
		t.Fatal("claim", err)
	}
	task.Status, task.Step, task.Candidate = "ci", "ci", headSHA
	if err = s.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	pr := store.PR{TaskID: task.ID, Repo: "o/r", Number: 7, Branch: "frosty/abc", BaseBranch: "main", HeadSHA: headSHA, State: "open", Draft: true, CIState: "pending", CreatedAt: now.Add(-elapsed)}
	if err = s.SavePR(ctx, pr); err != nil {
		t.Fatal(err)
	}
	return &Watcher{Store: s, Now: func() time.Time { return now }}, pr
}

// Only read endpoints on the tracked head and base are served. Any attempt to
// mark the PR ready for review or to check a branch tip fails the test.
func fakeGitHub(t *testing.T, contexts []string, runs string, statuses func() string, comparison string, current ...string) *github.Client {
	t.Helper()
	return fakeGitHubWithErrors(t, nil, contexts, runs, statuses, comparison, current...)
}

func fakeGitHubWithErrors(t *testing.T, statusCode func(string) int, contexts []string, runs string, statuses func() string, comparison string, current ...string) *github.Client {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app := github.NewApp("frosty-personal", "o", "client", 7, key, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if statusCode != nil {
			if code := statusCode(r.URL.Path); code != 0 {
				w.WriteHeader(code)
				fmt.Fprint(w, `{"message":"private response body"}`)
				return
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/o/r/installation":
			fmt.Fprint(w, `{"id":42}`)
		case "POST /app/installations/42/access_tokens":
			var scope struct {
				Repositories []string
				Permissions  github.Permissions
			}
			if json.NewDecoder(r.Body).Decode(&scope) != nil || !maps.Equal(scope.Permissions, github.ReadPermissions) || !slices.Equal(scope.Repositories, []string{"r"}) {
				t.Error("wrong CI token scope")
			}
			json.NewEncoder(w).Encode(map[string]any{"token": "fixture-installation-token", "expires_at": time.Now().Add(time.Hour)})
		case "GET /repos/o/r/pulls/7":
			if len(current) > 0 {
				fmt.Fprint(w, current[0])
				return
			}
			fmt.Fprintf(w, `{"number":7,"state":"open","draft":true,"head":{"sha":%q},"base":{"ref":"main"}}`, headSHA)
		case "GET /repos/o/r/branches/main":
			names, _ := json.Marshal(contexts)
			fmt.Fprintf(w, `{"protection":{"required_status_checks":{"contexts":%s}}}`, names)
		case "GET /repos/o/r/rules/branches/main":
			fmt.Fprint(w, "[]")
		case "GET /repos/o/r/actions/runs":
			q := r.URL.Query()
			if q.Get("head_sha") != headSHA || q.Get("per_page") != "100" {
				t.Errorf("wrong workflow query %v", q)
			}
			if q.Get("page") == "2" {
				fmt.Fprint(w, `{"workflow_runs":[{"event":"push","check_suite_id":102}]}`)
				return
			}
			w.Header().Set("Link", `</repositories/123/actions/runs?per_page=100&page=2>; rel="next"`)
			fmt.Fprint(w, `{"workflow_runs":[{"event":"pull_request","check_suite_id":101}]}`)
		case "GET /repos/o/r/commits/" + headSHA + "/check-runs":
			fmt.Fprintf(w, `{"check_runs":[%s]}`, runs)
		case "GET /repos/o/r/commits/" + headSHA + "/status":
			var body string
			if statuses != nil {
				body = statuses()
			}
			fmt.Fprintf(w, `{"statuses":[%s]}`, body)
		case "GET /repos/o/r/compare/" + baseSHA + "...main":
			if comparison == "" {
				t.Error("compared base before CI passed")
			}
			fmt.Fprintf(w, `{"status":%q}`, comparison)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return github.NewClient([]*github.App{app}, github.Options{APIURL: srv.URL})
}

func checkState(t *testing.T, w *Watcher, id int64, wantTask, wantCI string) store.PRDetails {
	t.Helper()
	ctx := t.Context()
	done, err := w.Check(ctx, id)
	if err != nil || done != (wantTask != "ci") {
		t.Fatalf("Check returned done=%v, err=%v", done, err)
	}
	task, err := w.Store.Task(ctx, id)
	if err != nil || task.Status != wantTask {
		t.Fatalf("task status %s, want %s, err=%v", task.Status, wantTask, err)
	}
	pr, ok, err := w.Store.PRDetailsByTask(ctx, id)
	if err != nil || !ok || pr.CIState != wantCI || pr.CISummary == "" || !pr.Draft || pr.State != "open" || pr.HeadSHA != headSHA {
		t.Fatalf("unexpected PR %+v, want CI %s, err=%v", pr, wantCI, err)
	}
	steps, err := w.Store.Steps(ctx, id)
	if err != nil || len(steps) != 1 || steps[0].Name != "ci" || (steps[0].FinishedAt != nil) != done {
		t.Fatalf("CI step %+v, err=%v", steps, err)
	}
	return pr
}

func TestCheckTimesOut(t *testing.T) {
	for _, timeout := range []time.Duration{0, 5 * time.Minute} {
		t.Run(timeout.String(), func(t *testing.T) {
			elapsed := timeout
			if elapsed == 0 {
				elapsed = 45 * time.Minute
			}
			w, pr := watchTask(t, elapsed)
			w.Timeout = timeout
			got := checkState(t, w, pr.TaskID, "ci_failed", "failed")
			if got.CISummary != "Timed out waiting for CI" {
				t.Error(got.CISummary)
			}
		})
	}
}

func TestCheckStaleBase(t *testing.T) {
	for _, comparison := range []string{"behind", "diverged"} {
		t.Run(comparison, func(t *testing.T) {
			w, pr := watchTask(t, time.Minute)
			w.GitHub = fakeGitHub(t, nil, greenRun, nil, comparison)
			got := checkState(t, w, pr.TaskID, "stale_base", "passed")
			if !strings.Contains(got.CISummary, "approved base") {
				t.Error(got.CISummary)
			}
		})
	}
}

func TestCheckPassedMovesToYourReview(t *testing.T) {
	for _, comparison := range []string{"identical", "ahead"} {
		t.Run(comparison, func(t *testing.T) {
			w, pr := watchTask(t, time.Minute)
			var reported atomic.Bool
			w.GitHub = fakeGitHub(t, []string{"build", "lint"}, greenRun, func() string {
				if !reported.Load() {
					return ""
				}
				return `{"context":"lint","state":"success"}`
			}, comparison)
			waiting := checkState(t, w, pr.TaskID, "ci", "pending")
			if !strings.Contains(waiting.CISummary, "lint") {
				t.Error(waiting.CISummary)
			}
			reported.Store(true)
			checkState(t, w, pr.TaskID, "your_review", "passed")
		})
	}
}

func TestCheckNoActiveJobs(t *testing.T) {
	w, pr := watchTask(t, 2*time.Minute)
	w.GitHub = fakeGitHub(t, nil, `{"name":"other","status":"completed","conclusion":"success","app":{"id":7,"slug":"frosty-personal"}}`, nil, "")
	got := checkState(t, w, pr.TaskID, "ci_failed", "failed")
	if got.CISummary != "No checks reported" {
		t.Error(got.CISummary)
	}
}

func TestCheckSavesFailureLinks(t *testing.T) {
	w, pr := watchTask(t, time.Second)
	w.GitHub = fakeGitHub(t, nil, `{"name":"build","status":"completed","conclusion":"failure","html_url":"https://example.org/build"}`, func() string { return `{"context":"lint","state":"failure","target_url":"https://example.org/lint"}` }, "")
	got := checkState(t, w, pr.TaskID, "ci_failed", "failed")
	if !slices.Equal(got.Failures, []store.CheckFailure{{Name: "build", URL: "https://example.org/build"}, {Name: "lint", URL: "https://example.org/lint"}}) {
		t.Error(got.Failures)
	}
}

func TestNoticeQueuesOnlyMatchingHeads(t *testing.T) {
	w, pr := watchTask(t, 0)
	for _, n := range []webhook.Notice{
		{Event: "push", Repo: pr.Repo, HeadSHA: headSHA},
		{Event: "status", Repo: "other/repo", HeadSHA: headSHA},
		{Event: "check_run", Repo: pr.Repo, HeadSHA: baseSHA},
		{Event: "pull_request", Repo: pr.Repo, HeadSHA: headSHA, Number: pr.Number + 1},
	} {
		w.Notice(n)
	}
	if pending := w.TakePending(); len(pending) > 0 {
		t.Fatal(pending)
	}
	for _, event := range []string{"check_run", "check_suite", "status", "workflow_run", "pull_request"} {
		n := webhook.Notice{Event: event, Repo: pr.Repo, HeadSHA: headSHA, Number: pr.Number}
		w.Notice(n)
		w.Notice(n)
		select {
		case <-w.Wake():
		default:
			t.Fatalf("no wakeup for %s", event)
		}
		if pending := w.TakePending(); !slices.Equal(pending, []int64{pr.TaskID}) {
			t.Fatalf("%s pending tasks %v", event, pending)
		}
	}
}

func TestCheckClosedWhilePolling(t *testing.T) {
	w, pr := watchTask(t, time.Minute)
	w.GitHub = fakeGitHub(t, nil, greenRun, func() string {
		if err := w.Store.ApplyPRNotice(t.Context(), pr.Repo, pr.Number, "closed", pr.HeadSHA, false); err != nil {
			t.Error(err)
		}
		return ""
	}, "identical")
	if done, err := w.Check(t.Context(), pr.TaskID); err != nil || !done {
		t.Fatalf("late poll should stop after close, done=%v, err=%v", done, err)
	}
	task, err := w.Store.Task(t.Context(), pr.TaskID)
	if err != nil || task.Status != "closed" {
		t.Fatalf("late poll changed task status to %s, err=%v", task.Status, err)
	}
}

func TestCheckScrubsFailureDetails(t *testing.T) {
	w, pr := watchTask(t, time.Minute)
	w.GitHub = fakeGitHub(t, nil, `{"name":"build fixture-installation-token","status":"completed","conclusion":"failure","html_url":"https://example.org/job?token=fixture-installation-token"}`, nil, "")
	got := checkState(t, w, pr.TaskID, "ci_failed", "failed")
	if len(got.Failures) != 1 || got.Failures[0].URL != "" || strings.Contains(got.Failures[0].Name+got.CISummary, "fixture-installation-token") {
		t.Error("unsafe check details persisted")
	}
}

func TestCheckRecoversMissedPRNotice(t *testing.T) {
	for _, tc := range []struct{ current, want string }{
		{`{"number":7,"state":"closed","merged":true}`, "merged"},
		{`{"number":7,"state":"closed","merged":false}`, "closed"},
		{`{"number":7,"state":"open","draft":true,"head":{"sha":"cccccccccccccccccccccccccccccccccccccccc"},"base":{"ref":"main"}}`, "error"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			w, p := watchTask(t, time.Minute)
			w.GitHub = fakeGitHub(t, nil, greenRun, nil, "ahead", tc.current)
			done, err := w.Check(t.Context(), p.TaskID)
			if err != nil || !done {
				t.Fatalf("done %t, err %v", done, err)
			}
			task, err := w.Store.Task(t.Context(), p.TaskID)
			if err != nil || task.Status != tc.want {
				t.Fatalf("got %s, want %s: %v", task.Status, tc.want, err)
			}
		})
	}
}

func TestCheckFrostyNames(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		required                     []string
		run, comparison, task, state string
	}{
		{"required own review", []string{"Frosty review"}, `{"name":"Frosty review","app":{"id":7,"slug":"different-label"},"status":"completed","conclusion":"success"}`, "identical", "your_review", "passed"},
		{"user Actions job", nil, `{"name":"Frosty acceptance","app":{"id":8,"slug":"github-actions"},"status":"completed","conclusion":"failure","check_suite":{"id":101}}`, "", "ci_failed", "failed"},
		{"same slug different App", nil, `{"name":"lint","app":{"id":8,"slug":"frosty-personal"},"status":"completed","conclusion":"failure"}`, "", "ci_failed", "failed"},
		{"slug alone is not identity", nil, `{"name":"lint","app":{"slug":"frosty-personal"},"status":"completed","conclusion":"failure"}`, "", "ci_failed", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, pr := watchTask(t, time.Minute)
			w.GitHub = fakeGitHub(t, tc.required, tc.run, nil, tc.comparison)
			checkState(t, w, pr.TaskID, tc.task, tc.state)
		})
	}
}

func TestCheckWorkflowEvents(t *testing.T) {
	const push = `{"name":"push","status":"completed","conclusion":"success","check_suite":{"id":102}}`
	const pull = `{"name":"test","status":"completed","conclusion":"success","check_suite":{"id":101}}`
	t.Run("only push", func(t *testing.T) {
		w, pr := watchTask(t, 2*time.Minute)
		w.GitHub = fakeGitHub(t, nil, push, nil, "identical")
		if got := checkState(t, w, pr.TaskID, "ci_failed", "failed"); got.CISummary != "No checks reported" {
			t.Fatal(got.CISummary)
		}
	})
	t.Run("early registration", func(t *testing.T) {
		w, pr := watchTask(t, time.Second)
		w.GitHub = fakeGitHub(t, nil, pull, nil, "identical")
		checkState(t, w, pr.TaskID, "your_review", "passed")
	})
}

func TestRecordCISkipsUnchangedDecision(t *testing.T) {
	w, pr := watchTask(t, 0)
	ctx := t.Context()
	s := w.Store
	changes, unsubscribe := s.Changes()
	defer unsubscribe()
	for _, tc := range []struct {
		state, summary, status string
		changed                bool
	}{
		{"pending", "Waiting", "ci", true},
		{"pending", "Waiting", "ci", false},
		{"pending", "Awaiting lint", "ci", true},
		{"passed", "Awaiting lint", "your_review", true},
	} {
		before, _, err := s.PRByTask(ctx, pr.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		events, err := s.RecentEvents(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		pr.CIState = tc.state
		if err := s.RecordCI(ctx, pr, tc.status, tc.summary, nil); err != nil {
			t.Fatal(err)
		}
		after, _, err := s.PRByTask(ctx, pr.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.RecentEvents(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		var notified bool
		select {
		case <-changes:
			notified = true
		default:
		}
		if (before != after) != tc.changed || notified != tc.changed || (len(got) == len(events)+1) != tc.changed {
			t.Errorf("%+v: PR changed=%t, notified=%t, new events=%d", tc, before != after, notified, len(got)-len(events))
		}
	}
}

func TestCheckUnavailableRequirements(t *testing.T) {
	for _, tc := range []struct {
		classic, rules      int
		wantTask, wantState string
	}{
		{403, 404, "your_review", "passed"},
		{404, 403, "your_review", "passed"},
		{0, 403, "ci", "pending"},
	} {
		t.Run(fmt.Sprintf("%d-%d", tc.classic, tc.rules), func(t *testing.T) {
			w, pr := watchTask(t, time.Minute)
			w.GitHub = fakeGitHubWithErrors(t, func(path string) int {
				switch path {
				case "/repos/o/r/branches/main":
					return tc.classic
				case "/repos/o/r/rules/branches/main":
					return tc.rules
				}
				return 0
			}, []string{"lint"}, greenRun, nil, "ahead")
			got := checkState(t, w, pr.TaskID, tc.wantTask, tc.wantState)
			for source, code := range map[string]int{"branch protection": tc.classic, "rulesets": tc.rules} {
				want := fmt.Sprintf("Required checks from %s could not be read (%d)", source, code)
				if code != 0 && !strings.Contains(got.CISummary, want) || code == 0 && strings.Contains(got.CISummary, source) || strings.Contains(got.CISummary, "private") {
					t.Errorf("unexpected summary %q for %s", got.CISummary, source)
				}
			}
		})
	}
}

func TestCheckPersistentAPIErrors(t *testing.T) {
	w, pr := watchTask(t, 15*time.Minute)
	var log bytes.Buffer
	w.Log = slog.New(slog.NewTextHandler(&log, nil))
	var outage atomic.Bool
	outage.Store(true)
	w.GitHub = fakeGitHubWithErrors(t, func(path string) int {
		if outage.Load() && path == "/repos/o/r/rules/branches/main" {
			return 503
		}
		return 0
	}, nil, `{"name":"lint","status":"in_progress"}`, nil, "")
	start := w.Now()
	poll := func(elapsed time.Duration, visible bool) {
		t.Helper()
		w.Now = func() time.Time { return start.Add(elapsed) }
		done, _ := w.Check(t.Context(), pr.TaskID)
		got, ok, err := w.Store.PRByTask(t.Context(), pr.TaskID)
		if err != nil || !ok || done || got.CIState != "pending" || strings.Contains(got.CISummary, "503") != visible || strings.Contains(got.CISummary, "private") {
			t.Errorf("after %v, got %q, done=%t, err=%v", elapsed, got.CISummary, done, err)
		}
		if outage.Load() && (!strings.Contains(log.String(), "503") || strings.Contains(log.String(), "private")) {
			t.Errorf("unsafe or missing log %q", log.String())
		}
		log.Reset()
	}
	poll(0, false)
	poll(10*time.Minute-time.Second, false)
	poll(10*time.Minute, true)
	outage.Store(false)
	poll(11*time.Minute, false)
	outage.Store(true)
	poll(12*time.Minute, false)
}

func TestCIComparesReplayedBase(t *testing.T) {
	w, pr := watchTask(t, time.Minute)
	task, err := w.Store.Task(t.Context(), pr.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	task.UpdateBase = baseSHA
	task.PlanJSON = `{"base_sha":"cccccccccccccccccccccccccccccccccccccccc"}`
	w.GitHub = fakeGitHub(t, nil, greenRun, nil, "diverged")
	d, err := w.checkHead(t.Context(), task, pr, time.Minute)
	if err != nil || d.status != "stale_base" {
		t.Fatal(d, err)
	}
}

// pullWithMergeable is the PR GET body for the tracked head with the given
// raw mergeable value.
func pullWithMergeable(mergeable string) string {
	return fmt.Sprintf(`{"number":7,"state":"open","draft":true,"head":{"sha":%q},"base":{"ref":"main"},"mergeable":%s}`, headSHA, mergeable)
}

// GitHub runs no pull_request workflows for a PR with a merge conflict, so a
// conflicting PR goes to stale_base for a replay on the first poll, whether
// or not any checks were reported.
func TestCheckConflictingPRIsStaleBase(t *testing.T) {
	for _, elapsed := range []time.Duration{time.Second, 2 * time.Minute} {
		t.Run(elapsed.String(), func(t *testing.T) {
			w, pr := watchTask(t, elapsed)
			w.GitHub = fakeGitHub(t, nil, "", nil, "", pullWithMergeable("false"))
			got := checkState(t, w, pr.TaskID, "stale_base", "failed")
			if got.CISummary != "The PR conflicts with its base branch" {
				t.Error(got.CISummary)
			}
		})
	}
}

// While GitHub is still computing mergeability, polling continues and the
// usual no-checks rule still applies.
func TestCheckMergeableUnknownKeepsPolling(t *testing.T) {
	t.Run("waiting", func(t *testing.T) {
		w, pr := watchTask(t, time.Second)
		w.GitHub = fakeGitHub(t, nil, "", nil, "", pullWithMergeable("null"))
		checkState(t, w, pr.TaskID, "ci", "pending")
	})
	t.Run("no checks", func(t *testing.T) {
		w, pr := watchTask(t, 2*time.Minute)
		w.GitHub = fakeGitHub(t, nil, "", nil, "", pullWithMergeable("null"))
		if got := checkState(t, w, pr.TaskID, "ci_failed", "failed"); got.CISummary != "No checks reported" {
			t.Error(got.CISummary)
		}
	})
}

// Pull requests Frosty did not create are never replayed (ADR-0019), so a
// conflict leaves them on the usual checks path.
func TestCheckConflictingExternalPRKeepsChecksPath(t *testing.T) {
	w, pr := watchTask(t, 2*time.Minute)
	task, err := w.Store.Task(t.Context(), pr.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	task.External = true
	w.GitHub = fakeGitHub(t, nil, "", nil, "", pullWithMergeable("false"))
	d, err := w.checkHead(t.Context(), task, pr, 2*time.Minute)
	if err != nil || d.status != "ci_failed" || d.summary != "No checks reported" {
		t.Fatal(d, err)
	}
}
