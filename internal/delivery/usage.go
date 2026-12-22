package delivery

import (
	"encoding/json"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

// StageUsage is a snapshot of the host's estimates, not a charge, a proof
// or a quota reading. The model costs describe the breakdown, not extra cost.
type StageUsage struct {
	StageID   string           `json:"stage_id"`
	CostUSD   *float64         `json:"cost_usd,omitempty"`
	Breakdown *stageflow.Usage `json:"breakdown,omitempty"`
}

// Only called after evidence verification. Frosty renders one stage per run.
// Save the aggregate once on the originating step, never on acceptance or polls.
func reportedUsage(step store.Step, run stageflow.Run) json.RawMessage {
	if step.RunID == "" || step.RunID != run.ID || len(run.Stages) != 1 {
		return nil
	}
	s := run.Stages[0]
	if s.ID != proof.StageID(step.Name) || (s.CostUSD == nil && s.Usage == nil) {
		return nil
	}
	data, err := json.Marshal(StageUsage{StageID: s.ID, CostUSD: s.CostUSD, Breakdown: s.Usage})
	if err != nil {
		return nil
	}
	return data
}
