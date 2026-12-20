package proof

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/store"
)

func TestValidateTitle(t *testing.T) {
	for _, kind := range strings.Fields("feat fix docs style refactor perf test build ci chore revert") {
		for _, suffix := range []string{": x", "!: remove API", "(a0._/-)!: change API"} {
			if err := ValidateTitle(kind + suffix); err != nil {
				t.Errorf("%q: %v", kind+suffix, err)
			}
		}
	}
	limit := "fix: " + strings.Repeat("界", 67)
	if err := ValidateTitle(limit); err != nil {
		t.Error(err)
	}
	const want = `title must be a Conventional Commits header such as "feat(textutil): add Capitalize": type(scope): description, at most 72 characters`
	for _, title := range []string{"", "Feat: case", "other: x", "feat(): x", "fix(A): x", "ci(-a): x", "refactor:", "fix:  space", "fix:no space", "feat: x.", "fix: x\nbody", "ci: x\r", "chore: a\tb", "fix: a\x00", "docs: x\u0085", "fix: x\u2028y", "fix: x\u2029y", "feat: \xff", limit + "x"} {
		if err := ValidateTitle(title); err == nil || err.Error() != want {
			t.Errorf("title %q: %v", title, err)
		}
	}
}

func TestPlanTitleIsOmittedWhenEmpty(t *testing.T) {
	for title, want := range map[string]bool{"": false, "feat: say hello": true} {
		b, err := json.Marshal(Plan{Repo: "owner/repo", Name: "hello", Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), `"title"`); got != want {
			t.Errorf("title %q: %s", title, b)
		}
	}
}

func TestStoredPlanKeepsItsPipelinesVersion(t *testing.T) {
	ctx := t.Context()
	d := store.Draft{Repo: "owner/repo", BaseBranch: "main", Name: "hello", Spec: "Say hello", Check: "true", Coder: "one/coder", Reviewer: "two/reviewer", Budget: 2}
	stored := func(p Plan) store.Task {
		j, err := digest.Canonical(p)
		if err != nil {
			t.Fatal(err)
		}
		pd, _ := digest.Of(p)
		return store.Task{Repo: p.Repo, Name: p.Name, Budget: p.Budget, PlanJSON: string(j), PlanDigest: pd}
	}
	current, err := BuildPlan(ctx, d, strings.Repeat("a", 40))
	if err != nil || current.Pipelines != pipelines.Current {
		t.Fatal("a new plan should bind the current pipelines", current.Pipelines, err)
	}
	legacy, err := BuildPlanVersion(ctx, d, strings.Repeat("a", 40), 0)
	if err != nil || legacy.PipelinesDigest == current.PipelinesDigest {
		t.Fatal(err)
	}
	for _, p := range []Plan{current, legacy} {
		got, err := StoredPlan(ctx, stored(p))
		if err != nil || got != p {
			t.Fatalf("version %d: %v", p.Pipelines, err)
		}
	}
	if strings.Contains(stored(legacy).PlanJSON, "pipelines\":") {
		t.Fatal("a version 0 plan must keep its canonical JSON")
	}
	// Changing the version without re-approval must fail the stored check.
	moved := legacy
	moved.Pipelines = pipelines.Current
	task := stored(legacy)
	j, _ := digest.Canonical(moved)
	task.PlanJSON = string(j)
	if _, err = StoredPlan(ctx, task); err == nil {
		t.Fatal("accepted a plan whose pipelines version changed after approval")
	}
	unknown := current
	unknown.Pipelines = pipelines.Current + 1
	if _, err = StoredPlan(ctx, stored(unknown)); err == nil {
		t.Fatal("accepted an unknown pipelines version")
	}
}
