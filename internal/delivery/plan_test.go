package delivery

import (
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func draft() store.Draft {
	return store.Draft{Repo: "Owner/Repo", Name: "hello", BaseBranch: "main", Spec: "Say hello", Check: "test -f hello.txt", Coder: "one/coder", Reviewer: "two/reviewer"}
}

func TestBuildPlanRejectsSameModels(t *testing.T) {
	d := draft()
	d.Reviewer = strings.ToUpper(d.Coder)
	if _, err := BuildPlan(t.Context(), d, strings.Repeat("a", 40)); err == nil {
		t.Fatal("accepted same model")
	}
}

func TestBatchDigestChangesWithAnyPlan(t *testing.T) {
	p, err := BuildPlan(t.Context(), draft(), strings.Repeat("b", 40))
	if err != nil || p.Budget != 4 || p.Repo != "owner/repo" || len(p.PipelinesDigest) != 64 {
		t.Fatal(p, err)
	}
	q := p
	q.Name = "second"
	original, err := BatchDigest([]Plan{p, q})
	if err != nil {
		t.Fatal(err)
	}
	r := q
	r.Spec += "!"
	for _, plans := range [][]Plan{{q, p}, {p, r}, {r, q}, {p}} {
		if d, err := BatchDigest(plans); err != nil || original == d {
			t.Fatal("batch digest did not bind ordered plans", err)
		}
	}
}
