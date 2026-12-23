package agentapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

var usageEnd = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

type usageFixture struct {
	t    *testing.T
	a    *API
	st   *store.Store
	task int64
	n    int
}

func newUsageFixture(t *testing.T) *usageFixture {
	a, st := setup(t)
	a.now = func() time.Time { return usageEnd.Add(123 * time.Millisecond) }
	b, err := st.CreateBatch(t.Context(), "fp", []store.Task{{Repo: "secret/repo", Name: "secret-task", Budget: 3}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := st.Batch(t.Context(), b.ID)
	if err != nil {
		t.Fatal(err)
	}
	return &usageFixture{t: t, a: a, st: st, task: tasks[0].ID}
}

func (f *usageFixture) step(name, run string, at time.Time, usage string) {
	f.t.Helper()
	f.n++
	st := store.Step{TaskID: f.task, Name: name, Round: f.n, RunID: run, Status: "passed", StartedAt: at, Outcome: "secret outcome"}
	if usage != "" {
		st.Usage = json.RawMessage(usage)
	}
	if _, err := f.st.SaveStep(f.t.Context(), st); err != nil {
		f.t.Fatal(err)
	}
}

func (f *usageFixture) get() BridgeUsage {
	f.t.Helper()
	u, err := f.a.BridgeUsage(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return u
}

func receiptJSON(stage string, cost string, models ...string) string {
	s := fmt.Sprintf(`{"stage_id":%q`, stage)
	if cost != "" {
		s += `,"cost_usd":` + cost
	}
	if len(models) > 0 {
		s += fmt.Sprintf(`,"breakdown":{"attempt_count":2,"reported_attempts":1,"models":[%s]}`, strings.Join(models, ","))
	}
	return s + "}"
}

func model(id string, in, out int, cost string) string {
	return fmt.Sprintf(`{"model":%q,"input_tokens":%d,"output_tokens":%d,"cache_read_tokens":1,"cache_write_tokens":2,"cost_usd":%s}`, id, in, out, cost)
}

func TestBridgeUsageEmptyAndFailure(t *testing.T) {
	f := newUsageFixture(t)
	u := f.get()
	data, _ := json.Marshal(u)
	want := `{"schema":1,"window_start":"2026-12-22T12:00:00.123Z","window_end":"2026-12-23T12:00:00.123Z","starts":0,"hourly_starts":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0],"receipt_runs":0,"breakdown_runs":0,"attempt_count":0,"reported_attempts":0,"stage_cost_runs":0,"stage_estimated_cost_usd":null,"models":{"claude":null,"gpt":null,"deepseek":null,"other":null}}`
	if string(data) != want {
		t.Fatalf("%s", data)
	}
	f.st.Close()
	if _, err := f.a.BridgeUsage(t.Context()); err == nil {
		t.Fatal("database failure must not look empty")
	}
	f2 := newUsageFixture(t)
	cctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := f2.a.BridgeUsage(cctx); err == nil {
		t.Fatal("cancelled read succeeded")
	}
}

func TestBridgeUsageWindowEdgesAndBins(t *testing.T) {
	f := newUsageFixture(t)
	end := usageEnd.Add(123 * time.Millisecond)
	start := end.Add(-24 * time.Hour)
	f.step("implement", "before", start.Add(-time.Nanosecond), "")
	f.step("implement", "first", start, "")
	f.step("implement", "second-bin", start.Add(time.Hour), "")
	f.step("review", "last", end.Add(-time.Nanosecond), "")
	f.step("review", "at-end", end, "")
	f.step("acceptance", "acc", end.Add(-time.Hour), "")
	f.step("implement", "", end.Add(-time.Hour), "")
	u := f.get()
	if u.Starts != 3 || u.HourlyStarts[0] != 1 || u.HourlyStarts[1] != 1 || u.HourlyStarts[23] != 1 {
		t.Fatalf("%+v", u)
	}
	sum := 0
	for _, n := range u.HourlyStarts {
		sum += n
	}
	if sum != u.Starts || u.WindowEnd != "2026-12-23T12:00:00.123Z" {
		t.Fatalf("%+v", u)
	}
}

func TestBridgeUsageAggregatesFamiliesAndCosts(t *testing.T) {
	f := newUsageFixture(t)
	at := usageEnd.Add(-time.Hour)
	f.step("implement", "a", at, receiptJSON("implement", "0.5", model("anthropic/claude-sonnet-5", 10, 20, "0.25"), model("openai/GPT-6", 1, 2, "0.125")))
	f.step("replay_review", "b", at, receiptJSON("review", "", model("deepseek-v4", 3, 4, "0"), model("weird", 5, 6, "0.5")))
	f.step("review", "c", at, receiptJSON("review", "0"))
	f.step("review", "d", at, "")
	u := f.get()
	if u.Starts != 4 || u.ReceiptRuns != 3 || u.BreakdownRuns != 2 || u.AttemptCount != 4 || u.Reported != 2 || u.StageCostRuns != 2 {
		t.Fatalf("%+v", u)
	}
	if u.StageEstimatedCostUSD == nil || *u.StageEstimatedCostUSD != 0.5 {
		t.Fatal("stage cost must not include breakdown cost")
	}
	if u.Models.Claude.InputTokens != 10 || u.Models.Claude.EstimatedCostUSD != 0.25 || u.Models.GPT.OutputTokens != 2 ||
		u.Models.DeepSeek.EstimatedCostUSD != 0 || u.Models.DeepSeek.InputTokens != 3 || u.Models.Other.CacheWriteTokens != 2 {
		t.Fatalf("%+v", u.Models)
	}
}

func TestBridgeUsageCostOnlyZeroMissing(t *testing.T) {
	f := newUsageFixture(t)
	at := usageEnd.Add(-time.Hour)
	f.step("implement", "none", at, "")
	u := f.get()
	if u.StageEstimatedCostUSD != nil || u.StageCostRuns != 0 || u.ReceiptRuns != 0 {
		t.Fatalf("%+v", u)
	}
	f.step("implement", "zero", at, `{"stage_id":"implement","cost_usd":0}`)
	u = f.get()
	if u.StageEstimatedCostUSD == nil || *u.StageEstimatedCostUSD != 0 || u.StageCostRuns != 1 || u.ReceiptRuns != 1 || u.BreakdownRuns != 0 || u.Models.Claude != nil {
		t.Fatalf("%+v", u)
	}
	if data, _ := json.Marshal(u); !strings.Contains(string(data), `"stage_estimated_cost_usd":0,`) {
		t.Fatalf("%s", data)
	}
}

func TestBridgeUsageRejectsMalformedParts(t *testing.T) {
	f := newUsageFixture(t)
	at := usageEnd.Add(-time.Hour)
	bad := []string{
		`{"stage_id":"review","cost_usd":1,"breakdown":{"attempt_count":1,"reported_attempts":1,"models":[{"model":"claude","input_tokens":1}]}}`, // wrong stage
		`{"stage_id":"implement","cost_usd":-1}`,
		`{"stage_id":"implement","breakdown":{"attempt_count":1,"reported_attempts":1,"models":[{"model":"claude","input_tokens":-1,"output_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0,"cost_usd":0}]}}`,
		`{"stage_id":"implement","breakdown":{"attempt_count":1,"reported_attempts":0,"models":[]}}`,
		`{"stage_id":"implement","cost_usd":null}`,
		`{"cost_usd":1}`,
		`[]`,
	}
	for i, r := range bad {
		f.step("implement", fmt.Sprint("bad", i), at, r)
	}
	u := f.get()
	if u.Starts != len(bad) || u.ReceiptRuns != 0 || u.BreakdownRuns != 0 || u.AttemptCount != 0 || u.StageCostRuns != 0 || u.Models.Claude != nil {
		t.Fatalf("%+v", u)
	}
	// A valid cost survives a malformed breakdown without counting as one.
	f.step("implement", "mixed", at, `{"stage_id":"implement","cost_usd":2,"breakdown":{"attempt_count":1,"reported_attempts":1,"models":[{"model":"claude","input_tokens":-1}]}}`)
	u = f.get()
	if u.ReceiptRuns != 1 || u.StageCostRuns != 1 || u.BreakdownRuns != 0 || u.AttemptCount != 0 || u.Models.Claude != nil {
		t.Fatalf("%+v", u)
	}
}

func TestBridgeUsageDuplicatesRetriesReplacements(t *testing.T) {
	f := newUsageFixture(t)
	at := usageEnd.Add(-2 * time.Hour)
	r := receiptJSON("implement", "1", model("claude-x", 7, 0, "0.5"))
	f.step("implement", "run", at, r)
	f.step("implement", "run", at.Add(time.Minute), r) // duplicate linked receipt
	f.step("implement", "retry", at.Add(time.Hour), r) // distinct retry run counts again
	u := f.get()
	if u.Starts != 2 || u.StageCostRuns != 2 || u.Models.Claude.InputTokens != 14 {
		t.Fatalf("%+v", u)
	}
	// A duplicate whose earliest step is outside the window is not a start.
	f.step("implement", "old", usageEnd.Add(-25*time.Hour), r)
	f.step("implement", "old", usageEnd.Add(-time.Hour), r)
	if u = f.get(); u.Starts != 2 {
		t.Fatalf("%+v", u)
	}
	// A receipt on a later duplicate is used once.
	f.step("review", "late", at, "")
	f.step("review", "late", at.Add(time.Minute), receiptJSON("review", "3"))
	if u = f.get(); u.Starts != 3 || u.StageCostRuns != 3 {
		t.Fatalf("%+v", u)
	}
	// Bridge totals after replacement: the duplicate's receipts are counted once.
	f.step("implement", "swap", at, "")
	f.step("implement", "swap", at.Add(time.Minute), receiptJSON("implement", "", model("gpt-x", 5, 1, "0.25")))
	u = f.get()
	if u.Starts != 4 || u.Models.GPT == nil || u.Models.GPT.InputTokens != 5 || u.Models.GPT.OutputTokens != 1 || u.AttemptCount != 6 || u.Reported != 3 {
		t.Fatalf("%+v %+v", u, u.Models.GPT)
	}
}

func TestBridgeUsageRejectsConflicts(t *testing.T) {
	for name, fn := range map[string]func(*usageFixture, time.Time){
		"receipts": func(f *usageFixture, at time.Time) {
			f.step("implement", "x", at, receiptJSON("implement", "1"))
			f.step("implement", "x", at.Add(time.Second), receiptJSON("implement", "2"))
		},
		"stage": func(f *usageFixture, at time.Time) {
			f.step("implement", "x", at, "")
			f.step("review", "x", at.Add(time.Second), "")
		},
		"overflow": func(f *usageFixture, at time.Time) {
			f.step("implement", "x", at, receiptJSON("implement", "", model("a", 1<<62, 0, "0"), model("b", 1<<62, 0, "0"), model("c", 1<<62, 0, "0")))
		},
		"cost overflow": func(f *usageFixture, at time.Time) {
			f.step("implement", "x", at, receiptJSON("implement", "1e308"))
			f.step("implement", "y", at, receiptJSON("implement", "1e308"))
		},
		"oversize": func(f *usageFixture, at time.Time) {
			f.step("implement", "x", at, `{"stage_id":"implement","cost_usd":1,"pad":"`+strings.Repeat("a", store.MaxUsageReceipt)+`"}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUsageFixture(t)
			fn(f, usageEnd.Add(-time.Hour))
			if u, err := f.a.BridgeUsage(t.Context()); err == nil {
				t.Fatalf("accepted: %+v", u)
			}
		})
	}
}

func TestBridgeUsageWritesNothing(t *testing.T) {
	f := newUsageFixture(t)
	f.step("implement", "x", usageEnd.Add(-time.Hour), receiptJSON("implement", "1"))
	before, _ := f.st.Steps(t.Context(), f.task)
	events, _ := f.st.RecentEvents(t.Context(), 100)
	f.get()
	after, _ := f.st.Steps(t.Context(), f.task)
	events2, _ := f.st.RecentEvents(t.Context(), 100)
	b, _ := json.Marshal([]any{before, events})
	c, _ := json.Marshal([]any{after, events2})
	if string(b) != string(c) {
		t.Fatal("read changed state")
	}
}

func TestBridgeUsageKeepsFractionalClock(t *testing.T) {
	f := newUsageFixture(t) // end = usageEnd + 123ms
	end := usageEnd.Add(123 * time.Millisecond)
	start := end.Add(-24 * time.Hour)
	f.step("implement", "before", start.Add(-time.Nanosecond), "")
	f.step("implement", "first", start, "")
	f.step("implement", "bin1", start.Add(time.Hour), "")
	f.step("implement", "bin0-late", start.Add(time.Hour-time.Nanosecond), "")
	f.step("implement", "last", end.Add(-time.Nanosecond), "")
	f.step("implement", "at-end", end, "")
	f.step("implement", "in-trunc-gap", usageEnd.Add(50*time.Millisecond), "")
	u := f.get()
	if u.Starts != 5 || u.HourlyStarts[0] != 2 || u.HourlyStarts[1] != 1 || u.HourlyStarts[23] != 2 {
		t.Fatalf("%+v", u)
	}
	if u.WindowEnd != "2026-12-23T12:00:00.123Z" {
		t.Fatal(u.WindowEnd)
	}
}

func TestBridgeUsageStrictStageCost(t *testing.T) {
	f := newUsageFixture(t)
	at := usageEnd.Add(-time.Hour)
	for i, c := range []string{"-1e-999", "-1", "-0.0001", "1e999"} {
		f.step("implement", fmt.Sprint("neg", i), at, `{"stage_id":"implement","cost_usd":`+c+`}`)
	}
	if u := f.get(); u.Starts != 4 || u.StageCostRuns != 0 || u.ReceiptRuns != 0 || u.StageEstimatedCostUSD != nil {
		t.Fatalf("%+v", u)
	}
	f.step("implement", "negzero", at, `{"stage_id":"implement","cost_usd":-0.0}`)
	if u := f.get(); u.StageCostRuns != 1 || u.StageEstimatedCostUSD == nil || *u.StageEstimatedCostUSD != 0 {
		t.Fatalf("%+v", u)
	}
}

func TestBridgeUsageCancelledDuringProcessing(t *testing.T) {
	f := newUsageFixture(t)
	f.step("implement", "a", usageEnd.Add(-time.Hour), receiptJSON("implement", "1"))
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stop()
	if _, err := f.a.BridgeUsage(ctx); err == nil {
		t.Fatal("cancelled")
	}
}

// countCtx reports cancellation once Err has been called more than limit times.
type countCtx struct {
	context.Context
	limit int
	calls *atomic.Int64
}

func (c countCtx) Err() error {
	if c.calls.Add(1) > int64(c.limit) {
		return context.Canceled
	}
	return nil
}

func TestBridgeUsageCancelledAfterProcessingStarts(t *testing.T) {
	f := newUsageFixture(t)
	f.step("implement", "a", usageEnd.Add(-time.Hour), receiptJSON("implement", "1"))
	// Err call counts inside database/sql vary, so sweep the cancel point. An
	// error without the read prefix was raised after the store read finished.
	processing := false
	for limit := 0; limit < 20; limit++ {
		var calls atomic.Int64
		u, err := f.a.BridgeUsage(countCtx{t.Context(), limit, &calls})
		if err == nil {
			continue
		}
		if u.Starts != 0 {
			t.Fatalf("partial totals on cancel: %+v", u)
		}
		if !strings.HasPrefix(err.Error(), "read usage:") {
			processing = true
		}
	}
	if !processing {
		t.Fatal("no cancellation after processing started")
	}
}

// A step row with the same task, round, name and try is replaced in place. A
// new run ID drops the old run's receipt; the same run ID keeps it.
func TestBridgeUsageStepReplacementInPlace(t *testing.T) {
	f := newUsageFixture(t)
	at := usageEnd.Add(-2 * time.Hour)
	save := func(run, usage string) {
		t.Helper()
		st := store.Step{TaskID: f.task, Name: "implement", Round: 1, Try: 1, RunID: run, Status: "passed", StartedAt: at}
		if usage != "" {
			st.Usage = json.RawMessage(usage)
		}
		if _, err := f.st.SaveStep(t.Context(), st); err != nil {
			t.Fatal(err)
		}
	}
	save("old", receiptJSON("implement", "1", model("claude-x", 7, 0, "0.5")))
	if u := f.get(); u.Starts != 1 || u.Models.Claude == nil || u.Models.Claude.InputTokens != 7 {
		t.Fatalf("%+v", u)
	}
	save("old", "") // same run: receipt is kept
	if u := f.get(); u.Starts != 1 || u.Models.Claude == nil || u.Models.Claude.InputTokens != 7 {
		t.Fatalf("%+v", u)
	}
	save("new", "") // replaced by another run: old receipt and run are gone
	u := f.get()
	if u.Starts != 1 || u.ReceiptRuns != 0 || u.Models.Claude != nil || u.StageEstimatedCostUSD != nil {
		t.Fatalf("%+v", u)
	}
	save("new", receiptJSON("implement", "", model("gpt-x", 5, 1, "0.25")))
	u = f.get()
	if u.Starts != 1 || u.Models.Claude != nil || u.Models.GPT == nil || u.Models.GPT.InputTokens != 5 {
		t.Fatalf("%+v", u)
	}
}
