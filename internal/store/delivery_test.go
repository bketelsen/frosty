package store

import (
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
)

func deliveryStore(t *testing.T) *Store { return openStore(t, filepath.Join(t.TempDir(), "db")) }

func TestDecideBatchRequiresMatchingDigest(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	b, err := s.CreateBatch(ctx, "abc", []Task{{Repo: "A/A", Name: "one", Budget: 3}})
	if err != nil {
		t.Fatal(err)
	}
	if s.DecideBatch(ctx, b.ID, "bad", "approved", "owner") == nil {
		t.Fatal("stale approval")
	}
	pending, err := s.BatchesAwaiting(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatal(pending, err)
	}
	if err = s.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	if s.DecideBatch(ctx, b.ID, b.Digest, "denied", "owner") == nil {
		t.Fatal("repeat decision")
	}
	got, tasks, err := s.Batch(ctx, b.ID)
	if err != nil || got.DecidedAt == nil || got.DecidedBy != "owner" || len(tasks) != 1 || tasks[0].Status != "queued" || tasks[0].Repo != "a/a" {
		t.Fatal(got, tasks, err)
	}
}

// Approving a batch deletes the drafts it was built from, so a later agent
// session doesn't find drafts whose work already ran. A draft edited after
// the batch was submitted is newer work and stays.
func TestApprovedBatchDeletesItsDrafts(t *testing.T) {
	for _, decision := range []string{"approved", "denied", "withdrawn"} {
		t.Run(decision, func(t *testing.T) {
			s, ctx := deliveryStore(t), t.Context()
			draft := func(name string) Draft {
				return Draft{Name: name, Title: "feat: " + name, Repo: "a/a", BaseBranch: "main", Spec: "spec", Check: "true", Coder: "a/coder", Reviewer: "b/reviewer", Budget: 3}
			}
			for _, name := range []string{"one", "two", "other"} {
				if err := s.SaveDraft(ctx, draft(name)); err != nil {
					t.Fatal(err)
				}
			}
			b, err := s.CreateBatch(ctx, "digest", []Task{{Repo: "a/a", Name: "one", Budget: 3}, {Repo: "a/a", Name: "two", Budget: 3}})
			if err != nil {
				t.Fatal(err)
			}
			edited := draft("two")
			edited.Spec = "revised after submission"
			if err = s.SaveDraft(ctx, edited); err != nil {
				t.Fatal(err)
			}
			// Saved after submission, whatever the clock's resolution.
			if _, err = s.db.ExecContext(ctx, "UPDATE drafts SET updated_at=? WHERE name='two'", stamp(b.CreatedAt.Add(time.Second))); err != nil {
				t.Fatal(err)
			}
			if err = s.DecideBatch(ctx, b.ID, b.Digest, decision, "owner"); err != nil {
				t.Fatal(err)
			}
			drafts, err := s.Drafts(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, d := range drafts {
				names = append(names, d.Name)
			}
			want := []string{"one", "other", "two"}
			if decision == "approved" {
				want = []string{"other", "two"}
			}
			if !slices.Equal(names, want) {
				t.Fatalf("drafts after %s: %v, want %v", decision, names, want)
			}
		})
	}
}

func TestNextQueuedRespectsLimits(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	b, err := s.CreateBatch(ctx, "d", []Task{{Repo: "a/a"}, {Repo: "a/a"}, {Repo: "a/a"}, {Repo: "a/a"}, {Repo: "b/b"}, {Repo: "b/b"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"a/a", "a/a", "b/b", "b/b", ""} {
		task, ok, err := s.NextQueued(ctx, 4, 2)
		if err != nil || ok != (repo != "") || task.Repo != repo || ok && (task.Status != "running" || task.StartedAt == nil) {
			t.Fatal(task, ok, err)
		}
	}
}

func TestLimitsFromSettingsOverrideConfig(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	defaults := config.Limits{MaxTasks: 4, MaxTasksPerRepo: 2, Budget: 4}
	for k, v := range map[string]string{"max_tasks": "2", "max_tasks_per_repo": "1", "budget": "7"} {
		if err := s.SetSetting(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Limits(ctx, defaults)
	if err != nil || got.MaxTasks != 2 || got.MaxTasksPerRepo != 1 || got.Budget != 7 {
		t.Fatal(got, err)
	}
	if err = s.SetSetting(ctx, "budget", "11"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Limits(ctx, defaults); err == nil {
		t.Fatal("bad budget")
	}
}

func TestStepRoundTrip(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	b, err := s.CreateBatch(ctx, "d", []Task{{Repo: "a/a"}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := s.Changes()
	defer cancel()
	step, err := s.SaveStep(ctx, Step{TaskID: tasks[0].ID, Name: "implement", Round: 1, StageflowTaskID: "frosty-1-implement-1", Checkout: ".frosty/1/implement-1", Status: "starting"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("no notification")
	}
	open, err := s.OpenSteps(ctx)
	if err != nil || len(open) != 1 || !reflect.DeepEqual(open[0], step) || step.ID == 0 || step.StartedAt.IsZero() {
		t.Fatal(open, err)
	}
	now := time.Now().UTC()
	step.RunID, step.Attempts, step.Outcome, step.Status, step.FinishedAt = "run", 2, "passed", "succeeded", &now
	if _, err = s.SaveStep(ctx, step); err != nil {
		t.Fatal(err)
	}
	all, err := s.Steps(ctx, step.TaskID)
	if err != nil || len(all) != 1 || all[0].Attempts != 2 || all[0].RunID != "run" || !all[0].FinishedAt.Equal(now) {
		t.Fatal(all, err)
	}
	if open, err = s.OpenSteps(ctx); err != nil || len(open) != 0 {
		t.Fatal(open, err)
	}
	if events, err := s.RecentEvents(ctx, 10); err != nil || len(events) != 3 {
		t.Fatal(events, err)
	}
}
