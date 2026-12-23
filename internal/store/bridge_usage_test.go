package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestUsageSteps(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	id := stoppedTask(t, s, "error", "")
	end := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	start := end.Add(-24 * time.Hour)
	n := 0
	save := func(name, run string, at time.Time, usage string) {
		t.Helper()
		n++
		_, err := s.SaveStep(ctx, Step{TaskID: id, Name: name, Round: int(at.Unix()%1000) + len(run) + n*1000, Try: 1, RunID: run, StartedAt: at, Usage: []byte(usage)})
		if err != nil {
			t.Fatal(err)
		}
	}
	save("implement", "early", start.Add(-time.Hour), "")
	save("implement", "early", start.Add(time.Hour), "")
	save("implement", "edge", start, `{"cost_usd":1}`)
	save("review", "end", end, "")
	save("acceptance", "acc", start.Add(time.Hour), "")
	save("implement", "", start.Add(time.Hour), "")
	save("replay_review", "late", end.Add(-time.Second), "")
	got, err := s.UsageSteps(ctx, start, end)
	if err != nil {
		t.Fatal(err)
	}
	var runs []string
	for _, st := range got {
		runs = append(runs, st.RunID)
	}
	if strings.Join(runs, ",") != "early,edge,early,late" || string(got[1].Receipt) != `{"cost_usd":1}` {
		t.Fatal(runs)
	}
	save("implement", "big", start.Add(2*time.Hour), `{"pad":"`+strings.Repeat("a", MaxUsageReceipt)+`"}`)
	if _, err := s.UsageSteps(ctx, start, end); err != ErrUsageTooLarge {
		t.Fatal(err)
	}
}

func TestUsageStepsMeasuresBytes(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	id := stoppedTask(t, s, "error", "")
	end := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	// Fewer characters than the bound, more bytes.
	pad := strings.Repeat("é", MaxUsageReceipt/2)
	if _, err := s.SaveStep(ctx, Step{TaskID: id, Name: "implement", Round: 1, Try: 1, RunID: "r", StartedAt: end.Add(-time.Hour), Usage: []byte(`{"pad":"` + pad + `"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UsageSteps(ctx, end.Add(-24*time.Hour), end); err != ErrUsageTooLarge {
		t.Fatal(err)
	}
}

func TestUsageStepsAggregateBound(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	id := stoppedTask(t, s, "error", "")
	end := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	start := end.Add(-24 * time.Hour)
	n := 0
	save := func(name, run string, at time.Time, usage string) {
		t.Helper()
		n++
		if _, err := s.SaveStep(ctx, Step{TaskID: id, Name: name, Round: n, Try: 1, RunID: run, StartedAt: at, Usage: []byte(usage)}); err != nil {
			t.Fatal(err)
		}
	}
	// Each receipt is under the per-receipt bound; only the total is too big.
	for i := 0; i < MaxUsageBytes/MaxUsageReceipt-1; i++ {
		save("implement", fmt.Sprintf("bulk%d", i), start.Add(3*time.Hour), `{"pad":"`+strings.Repeat("b", MaxUsageReceipt-100)+`"}`)
	}
	if got, err := s.UsageSteps(ctx, start, end); err != nil || len(got) != MaxUsageBytes/MaxUsageReceipt-1 {
		t.Fatalf("under bound: %d %v", len(got), err)
	}
	for i := 0; i < 3; i++ {
		save("implement", fmt.Sprintf("more%d", i), start.Add(3*time.Hour), `{"pad":"`+strings.Repeat("b", MaxUsageReceipt-100)+`"}`)
	}
	if _, err := s.UsageSteps(ctx, start, end); err != ErrUsageTooLarge {
		t.Fatal(err)
	}
}

func TestUsageStepsCancelled(t *testing.T) {
	s := deliveryStore(t)
	end := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	start := end.Add(-24 * time.Hour)
	cctx, cancel := context_(t)
	cancel()
	if _, err := s.UsageSteps(cctx, start, end); err == nil {
		t.Fatal("cancelled")
	}
}

func context_(t *testing.T) (context.Context, context.CancelFunc) {
	return context.WithCancel(t.Context())
}
