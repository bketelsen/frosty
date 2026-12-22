package delivery

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
)

func TestTerminalUsageIsNotCountedAgainOnAcceptanceOrResume(t *testing.T) {
	var f *fixture
	f = newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		if s.StageID == "implement" {
			f.host.SetStageCost(s.RunID, 0.0)
			f.host.SetStageUsage(s.RunID, stageflow.Usage{AttemptCount: 1, ReportedAttempts: 1, Models: []stageflow.ModelUsage{{Model: "example", InputTokens: 18, CacheReadTokens: 42}}})
		}
		return successful(ctx, s)
	})
	task := f.run(t, "reviewed")
	f.run(t, "reviewed")
	steps, err := f.Store.Steps(t.Context(), task.ID)
	if err != nil || len(steps) != 3 {
		t.Fatal(steps, err)
	}
	var u StageUsage
	if err = json.Unmarshal(steps[0].Usage, &u); err != nil {
		t.Fatal(err)
	}
	if u.StageID != "implement" || u.CostUSD == nil || *u.CostUSD != 0 || u.Breakdown == nil || len(u.Breakdown.Models) != 1 || u.Breakdown.Models[0].CacheReadTokens != 42 {
		t.Fatal(u)
	}
	if len(steps[1].Usage) != 0 || len(steps[2].Usage) != 0 {
		t.Fatal("duplicated or invented usage")
	}
}
