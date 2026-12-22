package ci

import (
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
