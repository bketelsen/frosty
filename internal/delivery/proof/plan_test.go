package proof

import (
	"encoding/json"
	"strings"
	"testing"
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
