package delivery_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/store"
)

// TestDashboardLimitChangeAppliesToNextPick lowers a limit through the
// no-passkey dashboard path and checks the scheduler's next pass obeys it.
func TestDashboardLimitChangeAppliesToNextPick(t *testing.T) {
	picked := func(lower bool) int {
		ctx := t.Context()
		st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		var tasks []store.Task
		var plans []delivery.Plan
		for i := range 3 {
			d := store.Draft{Repo: "Owner/Repo", Name: fmt.Sprintf("task-%d", i), BaseBranch: "main", Spec: "Say hello", Check: "true", Coder: "one/coder", Reviewer: "two/reviewer"}
			p, err := delivery.BuildPlan(ctx, d, strings.Repeat("a", 40))
			if err != nil {
				t.Fatal(err)
			}
			j, _ := digest.Canonical(p)
			pd, _ := digest.Of(p)
			plans = append(plans, p)
			tasks = append(tasks, store.Task{Repo: p.Repo, Name: p.Name, Title: p.Title, Budget: p.Budget, PlanJSON: string(j), PlanDigest: pd})
		}
		bd, _ := delivery.BatchDigest(plans)
		b, err := st.CreateBatch(ctx, bd, tasks)
		if err != nil {
			t.Fatal(err)
		}
		if err = st.DecideBatch(ctx, b.ID, bd, "approved", "owner"); err != nil {
			t.Fatal(err)
		}
		s := &delivery.Scheduler{Store: st, Defaults: config.Limits{MaxTasks: 4, MaxTasksPerRepo: 2, Budget: 4}}
		if lower {
			h := humanapi.New(st, s)
			if err := h.ChangeLimits(ctx, humanapi.LimitsBinding("4", "1", "4"), humanapi.Approver{Login: "owner"}); err != nil {
				t.Fatal(err)
			}
		}
		n := 0
		if err := s.Schedule(ctx, func(int64, bool) { n++ }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := picked(false); n != 2 {
		t.Fatalf("defaults picked %d, want 2", n)
	}
	if n := picked(true); n != 1 {
		t.Fatalf("after the dashboard lowered per-repo to 1, picked %d, want 1", n)
	}
}
