package ci

import (
	"net/http"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func labeler(f *prtest.Fixture) *Labeler {
	return &Labeler{Store: f.Store, GitHub: f.Client}
}

func readyWork(t *testing.T, f *prtest.Fixture) []store.ReadyLabel {
	t.Helper()
	work, err := f.ReadyLabelWork(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return work
}

// A PR in Your review gets ready-for-human once every job at its head has
// finished green, and the label is added once.
func TestLabelerAddsWhenEveryGatePassed(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Green = true
	l := labeler(f)
	for range 2 {
		if err := l.Sync(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if work := readyWork(t, f); f.Operations() != "label" || len(work) != 1 || work[0].Claim != store.ReadyLabelIssued {
		t.Fatal(f.Operations(), work)
	}
}

// Core's triage workflow removes ready-for-human when any job at the head,
// required or not, is pending or failed (core ADR-0077), so Frosty waits.
func TestLabelerWaitsForEveryJob(t *testing.T) {
	for name, checks := range map[string]string{
		"pending": `{"name":"ready-check","status":"completed","conclusion":"success"},{"name":"slow","status":"in_progress"}`,
		"failed":  `{"name":"ready-check","status":"completed","conclusion":"success"},{"name":"lint","status":"completed","conclusion":"failure"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := prtest.New(t, "frostyard", false)
			f.Checks = checks
			l := labeler(f)
			if err := l.Sync(t.Context()); err != nil {
				t.Fatal(err)
			}
			if f.Operations() != "" || len(readyWork(t, f)) != 1 {
				t.Fatal(f.Operations(), readyWork(t, f))
			}
			f.Checks = `{"name":"ready-check","status":"completed","conclusion":"success"},{"name":"lint","status":"completed","conclusion":"success"}`
			if err := l.Sync(t.Context()); err != nil {
				t.Fatal(err)
			}
			if f.Operations() != "label" {
				t.Fatal(f.Operations())
			}
		})
	}
}

// When a gate stops holding, for example the head moves, the label comes off,
// also when someone already removed it.
func TestLabelerRemovesWhenAGateStopsHolding(t *testing.T) {
	for _, gone := range []bool{false, true} {
		f := prtest.New(t, "frostyard", false)
		f.Green = true
		l := labeler(f)
		ctx := t.Context()
		if err := l.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		if gone {
			f.Labels = nil
		}
		if err := f.ApplyPRNotice(ctx, f.PR.Repo, f.PR.Number, "synchronize", prtest.Moved, false); err != nil {
			t.Fatal(err)
		}
		if err := l.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		want := "label,unlabel"
		if gone {
			want = "label" // Confirm absent without sending a redundant DELETE.
		}
		if f.Operations() != want || len(f.Labels) != 0 || len(readyWork(t, f)) != 0 {
			t.Fatal(gone, f.Operations(), f.Labels, readyWork(t, f))
		}
	}
}

// A refused label request can retry, after the same pacing as failed reads.
func TestLabelerRetriesAfterAFailure(t *testing.T) {
	f := prtest.New(t, "frostyard", false)
	f.Green = true
	f.LabelStatus = http.StatusForbidden
	l := labeler(f)
	now := time.Unix(100, 0)
	l.Now = func() time.Time { return now }
	if err := l.Sync(t.Context()); err == nil {
		t.Fatal("refusal not reported")
	}
	if work := readyWork(t, f); len(work) != 1 || work[0].Claim != store.ReadyLabelUnclaimed {
		t.Fatal(work)
	}
	f.LabelStatus = 0
	now = now.Add(readyRecheck)
	if err := l.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if work := readyWork(t, f); f.Operations() != "label" || len(work) != 1 || work[0].Claim != store.ReadyLabelIssued {
		t.Fatal(f.Operations(), work)
	}
}

// triageGreen matches evaluateChecks and newestCheckRuns in core's
// pr-triage.yml, which is the same at every pinned core commit in the fleet.
func TestTriageGreen(t *testing.T) {
	run := func(id int64, app, name, status, conclusion string) github.CheckRunState {
		return github.CheckRunState{ID: id, App: app, AppID: int64(len(app)), Name: name, Status: status, Conclusion: conclusion}
	}
	ok := run(1, "github-actions", "test", "completed", "success")
	for _, c := range []struct {
		name     string
		runs     []github.CheckRunState
		statuses []github.StatusState
		green    bool
	}{
		{"no checks", nil, nil, true},
		{"success", []github.CheckRunState{ok}, nil, true},
		{"neutral and skipped", []github.CheckRunState{ok, run(2, "github-actions", "docs", "completed", "neutral"), run(3, "github-actions", "lint", "completed", "skipped")}, nil, true},
		{"pending job", []github.CheckRunState{ok, run(2, "github-actions", "slow", "in_progress", "")}, nil, false},
		{"queued job", []github.CheckRunState{ok, run(2, "github-actions", "slow", "queued", "")}, nil, false},
		{"failed job, required or not", []github.CheckRunState{ok, run(2, "github-actions", "lint", "completed", "failure")}, nil, false},
		{"cancelled job", []github.CheckRunState{ok, run(2, "github-actions", "lint", "completed", "cancelled")}, nil, false},
		{"pending job from another event", []github.CheckRunState{ok, {ID: 2, App: "github-actions", AppID: 14, Name: "push-ci", Status: "in_progress", Event: "push"}}, nil, false},
		{"pending job from another App", []github.CheckRunState{ok, run(2, "codeql", "scan", "in_progress", "")}, nil, false},
		{"triage's own job is left out", []github.CheckRunState{ok, run(2, "github-actions", "pr-triage", "in_progress", "")}, nil, true},
		{"triage prefix", []github.CheckRunState{ok, run(2, "github-actions", "pr-triage / readiness", "in_progress", "")}, nil, true},
		{"newest re-run wins", []github.CheckRunState{run(5, "github-actions", "test", "completed", "success"), run(4, "github-actions", "test", "completed", "failure")}, nil, true},
		{"newest re-run fails", []github.CheckRunState{run(4, "github-actions", "test", "completed", "success"), run(5, "github-actions", "test", "completed", "failure")}, nil, false},
		{"same name, other App", []github.CheckRunState{run(5, "github-actions", "test", "completed", "success"), run(4, "buildkite", "test", "completed", "failure")}, nil, false},
		{"run without an id keeps the group", []github.CheckRunState{run(5, "github-actions", "test", "completed", "success"), run(0, "github-actions", "test", "completed", "failure")}, nil, false},
		{"status success", []github.CheckRunState{ok}, []github.StatusState{{Context: "ci/x", State: "success"}}, true},
		{"status pending", []github.CheckRunState{ok}, []github.StatusState{{Context: "ci/x", State: "pending"}}, false},
		{"status failure", []github.CheckRunState{ok}, []github.StatusState{{Context: "ci/x", State: "failure"}}, false},
		{"status error", nil, []github.StatusState{{Context: "ci/x", State: "error"}}, false},
	} {
		if got := triageGreen(c.runs, c.statuses); got != c.green {
			t.Errorf("%s: green %v, want %v", c.name, got, c.green)
		}
	}
}
