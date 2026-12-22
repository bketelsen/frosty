package ci

import (
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func TestDraftTimeoutPerRepository(t *testing.T) {
	overrides := map[string]time.Duration{"frostyard/snosi": 3 * time.Hour, "frostyard/short": 5 * time.Minute}
	for _, tc := range []struct {
		name, owner, repo string
		elapsed           time.Duration
		status            string
	}{
		{"override outlasts the default", "frostyard", "snosi", 127 * time.Minute, "ci"},
		{"override expires", "frostyard", "snosi", 3 * time.Hour, "ci_failed"},
		{"override can be shorter", "frostyard", "short", 5 * time.Minute, "ci_failed"},
		{"other repository before the default", "frostyard", "sled", 45*time.Minute - time.Second, "ci"},
		{"other repository at the default", "frostyard", "sled", 45 * time.Minute, "ci_failed"},
		{"same name, other owner", "example", "snosi", 45 * time.Minute, "ci_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := prtest.NewRepo(t, tc.owner, tc.repo, false, "ci")
			f.Checks = `{"name":"ready-check","status":"in_progress"}`
			setWorkflows(t, f, prWorkflow("sysext", "in_progress", ""))
			w := &Watcher{Store: f.Store, GitHub: f.Client, DraftTimeouts: overrides, Now: func() time.Time { return f.PR.CreatedAt.Add(tc.elapsed) }}
			state := "pending"
			if tc.status == "ci_failed" {
				state = "failed"
			}
			p := checkState(t, w, f.PR.TaskID, tc.status, state)
			if timedOut := p.CISummary == "Timed out waiting for CI"; timedOut != (tc.status == "ci_failed") {
				t.Error(p.CISummary)
			}
		})
	}
}

func TestDraftTimeout(t *testing.T) {
	w := &Watcher{DraftTimeouts: map[string]time.Duration{"o/slow": 3 * time.Hour}}
	for _, tc := range []struct {
		global time.Duration
		repo   string
		want   time.Duration
	}{
		{0, "o/slow", 3 * time.Hour}, {0, "O/Slow", 3 * time.Hour}, {0, "o/other", 45 * time.Minute},
		{5 * time.Minute, "o/slow", 3 * time.Hour}, {5 * time.Minute, "o/other", 5 * time.Minute},
	} {
		w.Timeout = tc.global
		if got := w.DraftTimeout(tc.repo); got != tc.want {
			t.Errorf("%s with global %s: got %s, want %s", tc.repo, tc.global, got, tc.want)
		}
	}
}

// An override changes neither end of the merge wait: 45 minutes from its own
// start, however long or short the repository's draft wait is.
func TestDraftTimeoutLeavesMergeWaitAlone(t *testing.T) {
	for _, draft := range []time.Duration{3 * time.Hour, 5 * time.Minute} {
		t.Run(draft.String(), func(t *testing.T) {
			f, w, task := mergingRepoTask(t, "snosi")
			w.DraftTimeouts = map[string]time.Duration{"frostyard/snosi": draft}
			m, ok, err := f.MergeWait(t.Context(), task.ID)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			setWorkflows(t, f, prWorkflow("sysext", "in_progress", ""))
			for _, step := range []struct {
				elapsed time.Duration
				status  string
			}{{44 * time.Minute, "merging"}, {45 * time.Minute, "ci_failed"}} {
				w.Now = func() time.Time { return m.StartedAt.Add(step.elapsed) }
				if done, err := w.Check(t.Context(), task.ID); err != nil || done != (step.status != "merging") {
					t.Fatal(step.elapsed, done, err)
				}
				got, err := f.Task(t.Context(), task.ID)
				if err != nil || got.Status != step.status {
					t.Fatal(step.elapsed, got.Status, err)
				}
			}
			if f.Operations() != "" {
				t.Fatal(f.Operations())
			}
		})
	}
}
