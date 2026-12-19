package store

import (
	"path/filepath"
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
	if err != nil || len(open) != 1 || open[0] != step || step.ID == 0 || step.StartedAt.IsZero() {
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
