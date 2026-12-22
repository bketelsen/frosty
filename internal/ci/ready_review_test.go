package ci

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

const failedJob = `,{"id":9,"name":"image","status":"completed","conclusion":"failure"}`
const passedWorkflow = `{"name":"verify","head_sha":"` + prtest.Head + `","event":"pull_request","status":"completed","conclusion":"success"}`
const failedWorkflow = `,{"name":"image","head_sha":"` + prtest.Head + `","event":"pull_request","status":"completed","conclusion":"failure"}`

func TestLabelerPartialEvidenceNeverHidesRedOrMakesGreen(t *testing.T) {
	for _, snapshot := range []struct {
		field, repo string
		makeRed     func(*prtest.Fixture)
	}{
		{"check_runs", "sled", func(f *prtest.Fixture) { f.Checks += failedJob }},
		{"statuses", "sled", func(f *prtest.Fixture) { f.Statuses = `{"context":"ci/image","state":"failure"}` }},
		{"workflow_runs", "snosi", func(f *prtest.Fixture) { f.Workflows += failedWorkflow }},
	} {
		for _, missingPage := range []string{"page error", "truncated"} {
			t.Run(snapshot.field+"/"+missingPage, func(t *testing.T) {
				f := prtest.NewRepo(t, "frostyard", snapshot.repo, false, "your_review")
				f.Checks, f.Workflows = greenChecks, passedWorkflow
				partial := &f.PartialEvidence
				if missingPage == "truncated" {
					partial = &f.TruncatedEvidence
				}
				*partial = snapshot.field
				if err := labeler(f).Sync(t.Context()); err == nil || f.Operations() != "" {
					t.Fatal("an incomplete green page justified an add:", err, f.Operations())
				}
				*partial = ""
				passAfterRestart(t, f)
				*partial = snapshot.field
				snapshot.makeRed(f)
				passAfterRestart(t, f)
				if f.Operations() != "label,unlabel" || hasReadyLabel(f) {
					t.Fatal("an incomplete snapshot hid a red report:", f.Operations())
				}
			})
		}
	}
}

func TestLabelerSnosiWorkflowReadFailureDoesNotHideRedJob(t *testing.T) {
	f := prtest.NewRepo(t, "frostyard", "snosi", false, "your_review")
	f.Checks, f.Workflows = greenChecks, passedWorkflow
	passAfterRestart(t, f)
	f.Checks, f.WorkflowsStatus = greenChecks+failedJob, http.StatusServiceUnavailable
	passAfterRestart(t, f)
	if f.Operations() != "label,unlabel" || hasReadyLabel(f) {
		t.Fatal("workflow read failure hid the failed job:", f.Operations())
	}
}

func TestLabelerRequiresWatcherCIAndSeparateTriage(t *testing.T) {
	job := func(id, suite int, name, status, conclusion string) string {
		return fmt.Sprintf(`{"id":%d,"name":%q,"status":%q,"conclusion":%q,"app":{"id":14,"slug":"github-actions"},"check_suite":{"id":%d}}`, id, name, status, conclusion, suite)
	}
	pr := job(1, 90, "ready-check", "completed", "success")
	prFailed := job(1, 90, "ready-check", "completed", "failure")
	push := job(3, 91, "ready-check", "completed", "success")
	prRun := prWorkflow("verify PR", "completed", "success")
	pushRun := prWorkflow("verify push", "completed", "success")
	pushRun.ID, pushRun.SuiteID, pushRun.Event = 10, 91, "push"
	optionalFailed := prWorkflow("optional PR workflow", "completed", "failure")
	optionalFailed.ID, optionalFailed.SuiteID = 11, 92
	optionalQueued := prWorkflow("queued before jobs register", "queued", "")
	optionalQueued.ID, optionalQueued.SuiteID = 12, 93

	for _, tc := range []struct {
		name, checks, task, ci string
		label                  bool
	}{
		{"push must not mask required PR failure", prFailed + "," + push, "ci_failed", "failed", false},
		{"push must not mask required PR pending", job(1, 90, "ready-check", "in_progress", "") + "," + push, "ci", "pending", false},
		{"push cannot provide required success", push, "ci", "pending", false},
		{"newer PR success must not hide another PR failure", prFailed + "," + job(2, 90, "ready-check", "completed", "success"), "ci_failed", "failed", false},
		{"newest PR skip still drops earlier required success", pr + "," + job(2, 90, "ready-check", "completed", "skipped") + "," + push, "your_review", "passed", false},
		{"triage still sees newer failed push", pr + "," + job(3, 91, "ready-check", "completed", "failure"), "your_review", "passed", false},
		{"optional workflow outcomes are not themselves gates", pr + "," + push + "," + job(4, 92, "optional", "completed", "failure") + "," + job(5, 91, "optional", "completed", "success"), "your_review", "passed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := func(f *prtest.Fixture) {
				f.Checks = tc.checks
				setWorkflows(t, f, prRun, pushRun, optionalFailed, optionalQueued)
			}
			observed := prtest.NewRepo(t, "frostyard", "sled", false, "ci")
			snapshot(observed)
			w := &Watcher{Store: observed.Store, GitHub: observed.Client, Now: func() time.Time { return observed.PR.CreatedAt.Add(time.Minute) }}
			checkState(t, w, observed.PR.TaskID, tc.task, tc.ci)

			for _, issued := range []bool{false, true} {
				f := prtest.New(t, "frostyard", false) // Prior passing CI, before the checks changed.
				if issued {
					f.Checks = pr
					setWorkflows(t, f, prRun)
					passAfterRestart(t, f)
					if !hasReadyLabel(f) {
						t.Fatal("setup: a green PR did not get the label")
					}
				}
				snapshot(f)
				passAfterRestart(t, f)
				want := ""
				if tc.label {
					want = "label"
				} else if issued {
					want = "label,unlabel"
				}
				if hasReadyLabel(f) != tc.label || f.Operations() != want {
					t.Errorf("watcher CI %s, issued %t: operations %q, want %q", tc.ci, issued, f.Operations(), want)
				}
			}
		})
	}
}

func TestLabelerKeepsKnownPRFailuresFromPartialEventJoin(t *testing.T) {
	for _, repo := range []string{"sled", "snosi"} {
		for _, partial := range []string{"workflow_runs", "statuses", "check_runs"} {
			t.Run(repo+"/"+partial, func(t *testing.T) {
				f := prtest.NewRepo(t, "frostyard", repo, false, "your_review")
				const ok = `{"id":1,"name":"ready-check","status":"completed","conclusion":"success","app":{"id":14},"check_suite":{"id":90}}`
				const failed = `{"id":1,"name":"ready-check","status":"completed","conclusion":"failure","app":{"id":14},"check_suite":{"id":90}}`
				const pushJob = `,{"id":2,"name":"ready-check","status":"completed","conclusion":"success","app":{"id":14},"check_suite":{"id":91}}`
				pr := prWorkflow("verify PR", "completed", "success")
				push := prWorkflow("verify push", "completed", "success")
				push.ID, push.SuiteID, push.Event = 10, 91, "push"
				f.Checks = ok + pushJob
				setWorkflows(t, f, pr, push)

				// The PR event is known even though another page is unavailable.
				f.PartialEvidence = partial
				if err := labeler(f).Sync(t.Context()); err == nil || f.Operations() != "" {
					t.Fatal("incomplete event evidence justified an add:", err, f.Operations())
				}
				f.PartialEvidence = ""
				passAfterRestart(t, f)
				f.Checks, f.PartialEvidence = failed+pushJob, partial
				passAfterRestart(t, f)
				if f.Operations() != "label,unlabel" || hasReadyLabel(f) {
					t.Fatal("a failed later page hid a known required PR failure:", f.Operations())
				}
			})
		}
	}
}

func TestLabelerTracksLatePostAcrossReplayCleanup(t *testing.T) {
	for name, reply := range map[string]int{"success": 0, "ambiguous": http.StatusBadGateway} {
		t.Run(name, func(t *testing.T) {
			f := prtest.New(t, "frostyard", false)
			f.Checks, f.LabelPostReply = greenChecks, reply
			ctx := t.Context()
			f.OnLabelPost = func() {
				must := func(err error) {
					if err != nil {
						t.Error(err)
					}
				}
				p := f.PR
				must(f.BeginUpdate(ctx, p.TaskID, store.Replay{Kind: "needs_verification", Old: p.HeadSHA, Base: prtest.MergeBase, Commit: prtest.Moved, SamePatch: true}))
				// Simulate the publisher's pre-push DELETE and marker clear
				// completing before the in-flight POST applies.
				tok, err := f.Client.RepoToken(ctx, p.Repo, github.PublishPermissions)
				must(err)
				must(f.Client.RemoveLabel(ctx, tok, p.Repo, p.Number, github.ReadyLabel))
				must(f.SetReadyLabel(ctx, p.TaskID, false))
				// Even if new-head CI passes before the old POST replies, the
				// label written by that POST is not valid for the new head.
				task, err := f.Task(ctx, p.TaskID)
				must(err)
				task.Candidate = prtest.Moved
				must(f.UpdateTask(ctx, task))
				p.HeadSHA = prtest.Moved
				must(f.CompleteUpdate(ctx, p, prtest.Head))
				must(f.RecordCI(ctx, p, "your_review", "CI passed", nil))
				f.Mu.Lock()
				f.Head = prtest.Moved
				f.Mu.Unlock()
			}
			if err := labeler(f).Sync(ctx); (err != nil) != (reply != 0) {
				t.Fatal("unexpected label POST result:", err)
			}
			if work := readyWork(t, f); len(work) != 1 || work[0].HeadSHA != prtest.Moved || work[0].Claim != store.ReadyLabelUnconfirmed || !hasReadyLabel(f) {
				t.Fatal("late POST lost its durable cleanup claim:", work, f.Operations())
			}
			passAfterRestart(t, f)
			passAfterRestart(t, f)
			if hasReadyLabel(f) || f.Operations() != "unlabel,label,unlabel" {
				t.Fatal("old POST left a label on the new head or was re-added:", f.Operations())
			}
		})
	}
}

func TestLabelerPacesUnknownRequirements(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Checks, f.ProtectionStatus = greenChecks, http.StatusForbidden
	l := labeler(f)
	now := time.Unix(100, 0)
	l.Now = func() time.Time { return now }
	if err := l.Sync(t.Context()); err == nil || f.Operations() != "" {
		t.Fatal("unreadable branch protection justified an add:", err, f.Operations())
	}
	reads := f.PullReads
	for range 4 {
		now = now.Add(time.Minute)
		if err := l.Sync(t.Context()); err != nil || f.PullReads != reads {
			t.Fatal("unreadable protection was retried before the interval:", err, f.PullReads-reads)
		}
	}
	f.ProtectionStatus = 0
	now = now.Add(time.Minute)
	if err := l.Sync(t.Context()); err != nil || f.Operations() != "label" {
		t.Fatal("readable green evidence did not justify an add:", err, f.Operations())
	}
	// The first probe is next pass, not five minutes after the add. A
	// newer skipped required job is acceptable to triage but not evidence
	// of success for that required name in the label's newest-job view.
	now = now.Add(time.Minute)
	f.Checks += `,{"id":8,"name":"ready-check","status":"completed","conclusion":"skipped"}`
	if err := l.Sync(t.Context()); err != nil || f.Operations() != "label,unlabel" {
		t.Fatal("first probe failed to notice missing successful evidence:", err, f.Operations())
	}
}
