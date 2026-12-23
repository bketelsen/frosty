package store

import (
	"errors"
	"strings"
	"testing"
)

func delegationFixture(t *testing.T) (carryFixture, int64) {
	t.Helper()
	f := newCarry(t, false, true)
	id, err := f.s.EnableDelegation(t.Context(), "office", strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	// Brian's approval is the only thing that changes status here; undo it
	// to your_review so the correction path is eligible.
	f.setStatus(t, "your_review")
	return f, id
}

func (f carryFixture) target(head string) DelegateTarget {
	return DelegateTarget{Repo: f.pr.Repo, Number: f.pr.Number, Branch: f.pr.Branch, BaseBranch: f.pr.BaseBranch, Head: head}
}

func TestDelegatedSendBackDropsCarriedApprovalAndAudits(t *testing.T) {
	f, id := delegationFixture(t)
	f.baseChanged(t)
	if _, ok := f.carry(t); !ok {
		t.Fatal("no carried approval to drop")
	}
	f.setStatus(t, "your_review")
	status, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOld), "digest", "feedback", nil)
	if err != nil || status != "updating" {
		t.Fatal(status, err)
	}
	if _, ok := f.carry(t); ok {
		t.Fatal("carried approval survived a correction")
	}
	if a, _ := f.s.DelegateAudits(t.Context()); len(a) != 1 || a[0].Outcome != DelegateQueued || a[0].CommentsDigest != "digest" {
		t.Fatal(a)
	}
}

func TestDelegatedSendBackIsAtomic(t *testing.T) {
	f, id := delegationFixture(t)
	// A failed check changes nothing.
	boom := errors.New("boom")
	if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOld), "d", "x", func() error { return boom }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	// A task that is not in a delegable status is not found and not audited.
	f.setStatus(t, "approved")
	if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOld), "d", "x", nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	f.setStatus(t, "merging")
	if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOld), "d", "x", nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	// A moved head is not found either.
	f.setStatus(t, "your_review")
	if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOther), "d", "x", nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if a, _ := f.s.DelegateAudits(t.Context()); len(a) != 0 {
		t.Fatal("refused attempts left accepted rows", a)
	}
	if task := f.task(t); task.Status != "your_review" || task.Round != 0 {
		t.Fatalf("%+v", task)
	}
}

func TestDelegatedSendBackOncePerHead(t *testing.T) {
	f, id := delegationFixture(t)
	if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOld), "d", "x", nil); err != nil {
		t.Fatal(err)
	}
	// Even if the task came back to review at the same head, the head is spent.
	f.setStatus(t, "your_review")
	if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOld), "d", "x", nil); !errors.Is(err, ErrDelegateReplay) {
		t.Fatal(err)
	}
	if task := f.task(t); task.Round != 1 {
		t.Fatalf("second round started: %+v", task)
	}
}

func TestDelegationIsSingleAndRevocable(t *testing.T) {
	s := deliveryStore(t)
	d := strings.Repeat("b", 64)
	if _, err := s.EnableDelegation(t.Context(), "office", d); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnableDelegation(t.Context(), "desk", strings.Repeat("c", 64)); !errors.Is(err, ErrDelegationActive) {
		t.Fatal(err)
	}
	if _, ok, _ := s.VerifyDelegate(t.Context(), d, "OFFICE"); !ok {
		t.Fatal("node match is case-insensitive")
	}
	for _, c := range [][2]string{{strings.Repeat("c", 64), "office"}, {d, "desk"}, {d, ""}, {"", "office"}} {
		if _, ok, _ := s.VerifyDelegate(t.Context(), c[0], c[1]); ok {
			t.Fatal("verified", c)
		}
	}
	if was, err := s.RevokeDelegation(t.Context()); err != nil || !was {
		t.Fatal(was, err)
	}
	if _, ok, _ := s.VerifyDelegate(t.Context(), d, "office"); ok {
		t.Fatal("revoked delegation verifies")
	}
	if _, err := s.EnableDelegation(t.Context(), "office", d); err == nil {
		t.Fatal("reused a revoked credential digest")
	}
	if _, err := s.EnableDelegation(t.Context(), "office", strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
}

// Revocation that completes while the live read is blocked must win.
func TestDelegatedSendBackRefusesDelegationRevokedDuringCheck(t *testing.T) {
	f, id := delegationFixture(t)
	check := func() error {
		if _, err := f.s.RevokeDelegation(t.Context()); err != nil {
			t.Error(err)
		}
		return nil
	}
	if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOld), "d", "x", check); !errors.Is(err, ErrDelegationRevoked) {
		t.Fatal(err)
	}
	if a, _ := f.s.DelegateAudits(t.Context()); len(a) != 0 {
		t.Fatal("revoked delegate left an audit row", a)
	}
	if task := f.task(t); task.Status != "your_review" || task.Round != 0 || task.Feedback != "" {
		t.Fatalf("%+v", task)
	}
}

// The transaction moves only the owned PR the live read checked.
func TestDelegatedSendBackBindsTheCheckedTarget(t *testing.T) {
	f, id := delegationFixture(t)
	for name, target := range map[string]DelegateTarget{
		"repo":   {Repo: "o/other", Number: 7, Branch: "frosty/abc", BaseBranch: "main", Head: carryOld},
		"number": {Repo: "o/r", Number: 8, Branch: "frosty/abc", BaseBranch: "main", Head: carryOld},
		"branch": {Repo: "o/r", Number: 7, Branch: "frosty/zzz", BaseBranch: "main", Head: carryOld},
		"base":   {Repo: "o/r", Number: 7, Branch: "frosty/abc", BaseBranch: "dev", Head: carryOld},
	} {
		if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, target, "d", "x", nil); !errors.Is(err, ErrNotFound) {
			t.Fatal(name, err)
		}
	}
	if task := f.task(t); task.Status != "your_review" || task.Round != 0 {
		t.Fatalf("%+v", task)
	}
	// An external task is never moved, whatever the caller checked.
	if _, err := f.s.db.ExecContext(t.Context(), "UPDATE tasks SET external=1 WHERE id=?", f.pr.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.DelegatedSendBack(t.Context(), id, f.pr.TaskID, f.target(carryOld), "d", "x", nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if a, _ := f.s.DelegateAudits(t.Context()); len(a) != 0 {
		t.Fatal(a)
	}
}
