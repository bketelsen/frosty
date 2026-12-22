package store

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestStepUsage(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	id := stoppedTask(t, s, "error", "")
	save := func(st Step, want string) Step {
		t.Helper()
		got, err := s.SaveStep(ctx, st)
		if err != nil || string(got.Usage) != want {
			t.Fatalf("saved usage = %s, want %s: %v", got.Usage, want, err)
		}
		data, err := json.Marshal(got)
		if err != nil || (want == "" && bytes.Contains(data, []byte(`"usage":`))) || (want != "" && !bytes.Contains(data, []byte(`"usage":`+want))) {
			t.Fatalf("step JSON: %s, %v", data, err)
		}
		return got
	}
	stale := save(Step{TaskID: id, Name: "implement", Round: 1, RunID: "first", Status: "running"}, "")
	const zero = `{"cost_usd":0,"usage":{"input_tokens":0}}`
	first := stale
	first.Usage = json.RawMessage(zero)
	save(first, zero)
	save(first, zero)
	save(stale, zero)
	const cost = `{"cost_usd":1.25}`
	retry := save(Step{TaskID: id, Name: "implement", Round: 1, Try: 2, RunID: "retry", Usage: json.RawMessage(cost)}, cost)
	steps, err := s.Steps(ctx, id)
	if err != nil || len(steps) != 2 || string(steps[0].Usage) != zero || string(steps[1].Usage) != cost {
		t.Fatal(steps, err)
	}
	first.RunID = "replacement"
	save(first, "")
	stale.RunID = "replacement"
	save(stale, "")
	retry.RunID = "another"
	if err := s.MarkRunCancelled(ctx, retry); err != nil {
		t.Fatal(err)
	}
	steps, err = s.OpenSteps(ctx)
	if err != nil || len(steps) != 2 || steps[0].Usage != nil || steps[1].Usage != nil {
		t.Fatal(steps, err)
	}
	for _, bad := range []string{`{`, `{}`, `null`, `{"token":"example"}`, `{"model":"ghp_12345678901234567890"}`} {
		stale.Usage = json.RawMessage(bad)
		save(stale, "")
	}
}

func TestStepUsageMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	db := migratedThrough(t, path, "0022_scopes_relations_plans.sql")
	old, err := OpenWithoutMigrating(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	id := stoppedTask(t, old, "error", "")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 VALUES(?,'implement',1,1,'stage','run','','failed',1,'2026-12-20T10:00:00.000000000Z','','prior')`, id)
	steps, err := openStore(t, path).Steps(t.Context(), id)
	if err != nil || len(steps) != 1 || steps[0].Usage != nil || steps[0].Outcome != "prior" {
		t.Fatal(steps, err)
	}
}
