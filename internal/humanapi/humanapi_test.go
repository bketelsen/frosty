package humanapi

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/store"
)

func TestApproveBatchRejectsStaleDigest(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := delivery.BuildPlan(ctx, store.Draft{Name: "hello", Repo: "a/b", BaseBranch: "main", Spec: "hi", Check: "true", Coder: "a/a", Reviewer: "b/b"}, strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	d, _ := delivery.BatchDigest([]delivery.Plan{p})
	h := New(st, nil)
	by := Approver{Login: "owner", Node: "desktop", CredentialID: "key"}
	for _, changed := range []bool{false, true} {
		if changed {
			p.Spec = "changed"
		}
		j, _ := digest.Canonical(p)
		pd, _ := digest.Of(p)
		b, err := st.CreateBatch(ctx, d, []store.Task{{PlanJSON: string(j), PlanDigest: pd, Name: p.Name, Repo: p.Repo, Budget: p.Budget}})
		if err != nil {
			t.Fatal(err)
		}
		if h.ApproveBatch(ctx, b.ID, "stale", by) == nil {
			t.Fatal("stale digest")
		}
		if err := h.ApproveBatch(ctx, b.ID, d, by); (err != nil) != changed {
			t.Fatal("did not rederive digest", err)
		}
		if changed {
			if err = h.DenyBatch(ctx, b.ID, by); err != nil {
				t.Fatal(err)
			}
		}
		_, tasks, err := st.Batch(ctx, b.ID)
		if err != nil || changed && tasks[0].Status != "denied" || !changed && tasks[0].Status != "queued" {
			t.Fatal(tasks, err)
		}
	}
}
