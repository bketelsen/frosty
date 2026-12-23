package correction

import (
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func TestEligibleNeedsExactFrostyRelationship(t *testing.T) {
	const head = "abc"
	task := store.Task{ID: 1, Repo: "o/r", Status: "your_review", Candidate: head}
	pr := store.PR{TaskID: 1, Repo: "o/r", HeadSHA: head, State: "open", Branch: "frosty/x"}
	if !Eligible(task, pr, head, "your_review") {
		t.Fatal("refused a valid send back")
	}
	for name, mutate := range map[string]func(*store.Task, *store.PR, *string){
		"status":      func(t *store.Task, _ *store.PR, _ *string) { t.Status = "approved" },
		"external":    func(t *store.Task, _ *store.PR, _ *string) { t.External = true },
		"other task":  func(_ *store.Task, p *store.PR, _ *string) { p.TaskID = 2 },
		"other repo":  func(_ *store.Task, p *store.PR, _ *string) { p.Repo = "o/x" },
		"candidate":   func(t *store.Task, _ *store.PR, _ *string) { t.Candidate = "def" },
		"pr head":     func(_ *store.Task, p *store.PR, _ *string) { p.HeadSHA = "def" },
		"empty head":  func(t *store.Task, p *store.PR, h *string) { *h, t.Candidate, p.HeadSHA = "", "", "" },
		"closed":      func(_ *store.Task, p *store.PR, _ *string) { p.State = "closed" },
		"not frosty/": func(_ *store.Task, p *store.PR, _ *string) { p.Branch = "dependabot/x" },
	} {
		tk, p, h := task, pr, head
		mutate(&tk, &p, &h)
		if Eligible(tk, p, h, "your_review") {
			t.Errorf("%s: eligible", name)
		}
	}
}

func TestCheckDelegated(t *testing.T) {
	for name, c := range map[string]struct {
		in   string
		want error
	}{
		"ok":         {"handle nil", nil},
		"empty":      {"  ", ErrEmpty},
		"long":       {strings.Repeat("a", MaxDelegatedComments+1), ErrTooLong},
		"limit":      {strings.Repeat("a", MaxDelegatedComments), nil},
		"credential": {"ghp_" + strings.Repeat("a", 30), ErrCredential},
		"delegate":   {"frd_" + strings.Repeat("A", 43), ErrCredential},
		"bad utf8":   {"\xff\xfe", ErrCredential},
	} {
		if got := CheckDelegated(c.in); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestFeedbackStatesWhoWroteIt(t *testing.T) {
	got := Feedback("do x")
	if !strings.HasPrefix(got, "DELEGATED CORRECTION") || !strings.HasSuffix(got, "\n---\ndo x") || !strings.Contains(got, "not by the owner") {
		t.Fatal(got)
	}
}
