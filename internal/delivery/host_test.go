package delivery

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

// Tests for host failures and failed runs (ADR-0022).

// failOnce fails the acceptance check with message the first time it runs.
func failOnce(t *testing.T, message string) string {
	marker := filepath.Join(t.TempDir(), "failed-once")
	return fmt.Sprintf(`if ! test -e %q; then : > %q; echo %q >&2; exit 1; fi; test -f hello.txt`, marker, marker, message)
}

func requirePublishable(t *testing.T, f *fixture, got store.Task) {
	t.Helper()
	ctx := t.Context()
	plan, err := StoredPlan(ctx, got)
	requireOK(t, err)
	steps, err := f.Store.Steps(ctx, got.ID)
	requireOK(t, err)
	if _, err = PublicationEvidence(ctx, f.SF, got, plan, steps); err != nil {
		t.Fatal("proof should accept the retried round:", err)
	}
}

func TestHostFailureRefundsAttempts(t *testing.T) {
	f := fixtureWithCheck(t, 1, successful, failOnce(t, "write /tmp/x: no space left on device"))
	got := f.run(t, "reviewed")
	if got.Granted != 1 || got.AttemptsUsed != 2 || got.Allowed() != 2 || len(f.host.Starts()) != 3 {
		t.Fatal("the attempt lost to a full disk should be given back", got, len(f.host.Starts()))
	}
	steps, err := f.Store.Steps(t.Context(), got.ID)
	requireOK(t, err)
	refunds := 0
	for _, s := range steps {
		if s.Name == "grant" && strings.Contains(s.Outcome, `"by":"frosty"`) && strings.Contains(s.Outcome, "no space left on device") {
			refunds++
		}
	}
	if refunds != 1 {
		t.Fatal("the refund should be recorded as Frosty's grant with its reason", steps)
	}
	requirePublishable(t, f, got)
}

func TestHostFailureRefundsAreBounded(t *testing.T) {
	f := fixtureWithCheck(t, 1, successful, `echo "level=error msg=\"parallel golangci-lint is running\"" >&2; exit 1`)
	got := f.run(t, "budget_exhausted")
	if got.Error != store.HostFailure || got.Granted != store.MaxHostRefunds || len(f.host.Starts()) != 1+store.MaxHostRefunds {
		t.Fatal("refunds should stop at the cap", got, len(f.host.Starts()))
	}
	if !store.CanGrantAttempt(got) {
		t.Fatal("the owner should still be able to give the task an attempt")
	}
}

func TestOwnerGrantRetriesFailedRun(t *testing.T) {
	f := fixtureWithCheck(t, 1, successful, failOnce(t, "--- FAIL: TestHello"))
	ctx := t.Context()
	got := f.run(t, "budget_exhausted")
	if got.Error != store.VerificationFailed || got.Granted != 0 || !store.CanGrantAttempt(got) {
		t.Fatal("a coder's failure gets no refund, but the owner can give another try", got)
	}
	requireOK(t, f.Store.GrantAttempt(ctx, got.ID, store.GrantBinding(got)))
	got = f.run(t, "reviewed")
	if got.Granted != 1 || got.AttemptsUsed != 2 || len(f.host.Starts()) != 3 {
		t.Fatal(got, len(f.host.Starts()))
	}
	requirePublishable(t, f, got)
}

func TestRunWaitsForDiskSpace(t *testing.T) {
	f := newFixture(t, 1, successful)
	defer func(d time.Duration) { diskDelay = d }(diskDelay)
	diskDelay = time.Millisecond
	calls, seen := 0, ""
	f.MinFreeBytes = 100
	f.FreeDisk = func() (uint64, error) {
		calls++
		if calls == 2 {
			task, err := f.Store.Task(t.Context(), f.task.ID)
			requireOK(t, err)
			seen = task.Step
		}
		if calls < 3 {
			return 10, nil
		}
		return 1000, nil
	}
	got := f.run(t, "reviewed")
	if seen != WaitingForDisk || calls < 3 || got.Step == WaitingForDisk || len(f.host.Starts()) != 2 {
		t.Fatal("the run should wait for free space, then start", seen, calls, got.Step)
	}
}

func TestUnreadableDiskDoesNotBlock(t *testing.T) {
	f := newFixture(t, 1, successful)
	f.MinFreeBytes = 100
	f.FreeDisk = func() (uint64, error) { return 0, errors.New("permission denied") }
	f.run(t, "reviewed")
}

func TestRemoveFinishedCheckouts(t *testing.T) {
	f := newFixture(t, 1, verdict("changes_requested"))
	ctx := t.Context()
	got := f.run(t, "budget_exhausted")
	dir := filepath.Join(f.ProjectRoot, ".frosty", fmt.Sprint(got.ID))
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("the run should have left checkouts", err)
	}
	requireOK(t, f.RemoveFinishedCheckouts(ctx))
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("a stopped task can still be given an attempt; keep its checkouts", err)
	}
	requireOK(t, f.Store.WithdrawTask(ctx, got.ID))
	requireOK(t, f.RemoveFinishedCheckouts(ctx))
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a withdrawn task's checkouts should be removed", err)
	}
	requireOK(t, f.RemoveFinishedCheckouts(ctx)) // already removed: no error
}
