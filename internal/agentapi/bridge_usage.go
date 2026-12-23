package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

// FamilyUsage sums the Host's model estimates for one model family. The cost is
// an estimate, not a charge and not a quota reading.
type FamilyUsage struct {
	InputTokens      int     `json:"input_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
}

type UsageModels struct {
	Claude   *FamilyUsage `json:"claude"`
	GPT      *FamilyUsage `json:"gpt"`
	DeepSeek *FamilyUsage `json:"deepseek"`
	Other    *FamilyUsage `json:"other"`
}

// BridgeUsage summarizes retained Frosty step receipts for one rolling day.
// It is not complete Host history, a bill, a balance or a quota.
type BridgeUsage struct {
	Schema        int     `json:"schema"`
	WindowStart   string  `json:"window_start"`
	WindowEnd     string  `json:"window_end"`
	Starts        int     `json:"starts"`
	HourlyStarts  [24]int `json:"hourly_starts"`
	ReceiptRuns   int     `json:"receipt_runs"`
	BreakdownRuns int     `json:"breakdown_runs"`
	AttemptCount  int     `json:"attempt_count"`
	Reported      int     `json:"reported_attempts"`
	StageCostRuns int     `json:"stage_cost_runs"`
	// StageEstimatedCostUSD is null when no run has a valid stage cost. It is
	// never added to the model costs, which describe the same work.
	StageEstimatedCostUSD *float64    `json:"stage_estimated_cost_usd"`
	Models                UsageModels `json:"models"`
}

var errUsage = errors.New("usage records are inconsistent")

type receipt struct {
	cost      *float64
	breakdown *stageflow.Usage
}

// parseReceipt keeps each valid part of a stored receipt. A wrong stage or an
// unreadable receipt gives nothing; a bad cost or breakdown drops only itself.
func parseReceipt(name string, raw []byte) (receipt, bool) {
	var fields map[string]json.RawMessage
	var id string
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["stage_id"], &id) != nil || id != proof.StageID(name) {
		return receipt{}, false
	}
	var r receipt
	if v, ok := stageflow.DecodeCost(fields["cost_usd"]); ok {
		r.cost = &v
	}
	if b := fields["breakdown"]; len(b) > 0 && string(b) != "null" {
		r.breakdown = stageflow.DecodeUsage(b)
	}
	return r, r.cost != nil || r.breakdown != nil
}

func family(model string) func(*UsageModels) **FamilyUsage {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "claude"):
		return func(u *UsageModels) **FamilyUsage { return &u.Claude }
	case strings.Contains(m, "gpt"):
		return func(u *UsageModels) **FamilyUsage { return &u.GPT }
	case strings.Contains(m, "deepseek"):
		return func(u *UsageModels) **FamilyUsage { return &u.DeepSeek }
	}
	return func(u *UsageModels) **FamilyUsage { return &u.Other }
}

func addInt(dst *int, n int) error {
	if n < 0 || *dst > math.MaxInt-n {
		return errUsage
	}
	*dst += n
	return nil
}

func addFloat(dst *float64, v float64) error {
	*dst += v
	if math.IsInf(*dst, 0) || math.IsNaN(*dst) {
		return errUsage
	}
	return nil
}

// BridgeUsage reads the retained receipts once. Windows are [end-24h,end) by
// the step's Frosty creation time. It writes nothing.
func (a *API) BridgeUsage(ctx context.Context) (BridgeUsage, error) {
	now := time.Now
	if a.now != nil {
		now = a.now
	}
	end := now().UTC()
	start := end.Add(-24 * time.Hour)
	steps, err := a.st.UsageSteps(ctx, start, end)
	if err != nil {
		return BridgeUsage{}, fmt.Errorf("read usage: %w", err)
	}
	type run struct {
		first   store.UsageStep
		receipt []byte
	}
	runs := map[string]*run{}
	var order []string
	for i, st := range steps { // ordered by creation time, then id
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return BridgeUsage{}, err
			}
		}
		r := runs[st.RunID]
		if r == nil {
			runs[st.RunID] = &run{first: st}
			order = append(order, st.RunID)
			r = runs[st.RunID]
		} else if proof.StageID(r.first.Name) != proof.StageID(st.Name) {
			return BridgeUsage{}, errUsage
		}
		if raw := bytes.TrimSpace(st.Receipt); len(raw) > 0 {
			var buf bytes.Buffer
			if json.Compact(&buf, raw) != nil {
				return BridgeUsage{}, errUsage
			}
			if r.receipt != nil && !bytes.Equal(r.receipt, buf.Bytes()) {
				return BridgeUsage{}, errUsage
			}
			r.receipt = buf.Bytes()
		}
	}
	out := BridgeUsage{Schema: 1, WindowStart: start.Format(time.RFC3339Nano), WindowEnd: end.Format(time.RFC3339Nano)}
	var stageCost float64
	for _, id := range order {
		r := runs[id]
		if r.first.StartedAt.Before(start) || !r.first.StartedAt.Before(end) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return BridgeUsage{}, err
		}
		out.Starts++
		out.HourlyStarts[int(r.first.StartedAt.Sub(start)/time.Hour)]++
		rc, ok := parseReceipt(r.first.Name, r.receipt)
		if !ok {
			continue
		}
		out.ReceiptRuns++
		if rc.cost != nil {
			out.StageCostRuns++
			if err := addFloat(&stageCost, *rc.cost); err != nil {
				return BridgeUsage{}, err
			}
		}
		if rc.breakdown == nil {
			continue
		}
		out.BreakdownRuns++
		if addInt(&out.AttemptCount, rc.breakdown.AttemptCount) != nil || addInt(&out.Reported, rc.breakdown.ReportedAttempts) != nil {
			return BridgeUsage{}, errUsage
		}
		for _, m := range rc.breakdown.Models {
			slot := family(m.Model)(&out.Models)
			if *slot == nil {
				*slot = &FamilyUsage{}
			}
			f := *slot
			if addInt(&f.InputTokens, m.InputTokens) != nil || addInt(&f.OutputTokens, m.OutputTokens) != nil ||
				addInt(&f.CacheReadTokens, m.CacheReadTokens) != nil || addInt(&f.CacheWriteTokens, m.CacheWriteTokens) != nil ||
				addFloat(&f.EstimatedCostUSD, m.CostUSD) != nil {
				return BridgeUsage{}, errUsage
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return BridgeUsage{}, err
	}
	if out.StageCostRuns > 0 {
		out.StageEstimatedCostUSD = &stageCost
	}
	return out, nil
}
