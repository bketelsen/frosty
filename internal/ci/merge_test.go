package ci

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

// mergingTask is a PR the owner approved to merge at prtest.Head: ready on
// GitHub, its checks green and its merge wait a minute old.
func mergingTask(t *testing.T) (*prtest.Fixture, *Watcher, store.Task) {
	t.Helper()
	return mergingRepoTask(t, "sled")
}

func mergingRepoTask(t *testing.T, repoName string) (*prtest.Fixture, *Watcher, store.Task) {
	t.Helper()
	ctx := t.Context()
	f := prtest.NewRepo(t, "frostyard", repoName, true, "your_review")
	id, err := f.StartApproval(ctx, store.Approval{Kind: "approve_merge", Targets: fmt.Sprint(f.PR.TaskID), Binding: prtest.Head, Login: "owner", Node: "desktop", CredentialID: "credential"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	p := f.PR
	p.Draft = false
	if err = f.RecordPRDecision(ctx, p, &store.MergeWait{ApprovalID: id, Head: prtest.Head, BaseSHA: prtest.Moved, Method: "squash", WorkflowSince: now.Truncate(time.Second), StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	m, ok, err := f.MergeWait(ctx, f.PR.TaskID)
	if err != nil || !ok {
		t.Fatal("no merge wait", err)
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil || task.Status != "merging" {
		t.Fatal(task.Status, err)
	}
	f.Mu.Lock()
	f.Ready, f.Green = true, true
	f.Mu.Unlock()
	return f, &Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users, Now: func() time.Time { return m.StartedAt.Add(time.Minute) }}, task
}

func headComparisons(f *prtest.Fixture) int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.HeadComparisons
}

// checkStaleBase asserts the outcome of the existing base-change path: no
// merge, the task stale_base, the wait gone and the approval carried to a
// same-patch replay (ADR-0024).
func checkStaleBase(t *testing.T, f *prtest.Fixture) {
	t.Helper()
	ctx := t.Context()
	if f.Operations() != "" {
		t.Fatal("merged a head that lacks the base tip:", f.Operations())
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil || task.Status != "stale_base" || task.Error != store.BaseChangedCarried {
		t.Fatalf("task %q %q, err %v", task.Status, task.Error, err)
	}
	if _, ok, err := f.MergeWait(ctx, f.PR.TaskID); err != nil || ok {
		t.Fatal("merge wait remains", ok, err)
	}
	rows, err := f.Approvals(ctx)
	if err != nil || len(rows) != 2 || rows[1].Kind != "approve_merge" || rows[1].Binding != prtest.Head || rows[1].Outcome != "carried: base moved before merge; waiting for a same-patch replay" {
		t.Fatal(rows, err)
	}
}

// checkWaiting asserts that nothing merged and the wait stays for a later poll.
func checkWaiting(t *testing.T, f *prtest.Fixture) {
	t.Helper()
	ctx := t.Context()
	if f.Operations() != "" {
		t.Fatal("merged:", f.Operations())
	}
	task, err := f.Task(ctx, f.PR.TaskID)
	if err != nil || task.Status != "merging" {
		t.Fatal(task.Status, err)
	}
	if _, ok, err := f.MergeWait(ctx, f.PR.TaskID); err != nil || !ok {
		t.Fatal("merge wait gone", ok, err)
	}
}

// Like GitHub's "require branches to be up to date": a head that doesn't
// contain the base branch's current tip never merges, even when GitHub still
// reports the base SHA recorded at approval. The task is replayed instead.
func TestMergeRefusesHeadWithoutBaseTip(t *testing.T) {
	for _, comparison := range []string{"diverged", "behind", "missing"} {
		t.Run(comparison, func(t *testing.T) {
			f, w, task := mergingTask(t)
			f.Mu.Lock()
			f.HeadComparison = comparison
			f.Mu.Unlock()
			if done, err := w.checkMerge(t.Context(), task); err != nil || !done {
				t.Fatal(done, err)
			}
			checkStaleBase(t, f)
			if n := headComparisons(f); n != 1 {
				t.Fatalf("%d comparisons", n)
			}
		})
	}
}

func TestMergeWhenHeadContainsBaseTip(t *testing.T) {
	for _, comparison := range []string{"ahead", "identical"} {
		t.Run(comparison, func(t *testing.T) {
			f, w, task := mergingTask(t)
			f.Mu.Lock()
			f.HeadComparison = comparison
			f.Mu.Unlock()
			if done, err := w.checkMerge(t.Context(), task); err != nil || !done || f.Operations() != "merge" {
				t.Fatal(done, err, f.Operations())
			}
			got, err := f.Task(t.Context(), f.PR.TaskID)
			if err != nil || got.Status != "merged" {
				t.Fatal(got.Status, err)
			}
			// Once when the poll starts and once immediately before merging.
			if n := headComparisons(f); n != 2 {
				t.Fatalf("%d comparisons", n)
			}
		})
	}
}

// The base can move while the checks run: the final reconcile compares again.
func TestMergeRechecksBaseTipBeforeMerging(t *testing.T) {
	f, w, task := mergingTask(t)
	f.Mu.Lock()
	f.OnPull = func(reads int) {
		if reads == 2 {
			f.HeadComparison = "diverged"
		}
	}
	f.Mu.Unlock()
	if done, err := w.checkMerge(t.Context(), task); err != nil || !done {
		t.Fatal(done, err)
	}
	checkStaleBase(t, f)
}

// A failed comparison proves nothing: no merge this poll, and the wait stays.
func TestMergeWaitsOutComparisonError(t *testing.T) {
	for name, read := range map[string]int{"first reconcile": 1, "final reconcile": 2} {
		t.Run(name, func(t *testing.T) {
			f, w, task := mergingTask(t)
			f.Mu.Lock()
			f.OnPull = func(reads int) {
				if reads == read {
					f.HeadComparison = "error"
				}
			}
			f.Mu.Unlock()
			done, err := w.checkMerge(t.Context(), task)
			var api *github.APIError
			if done || !errors.As(err, &api) || api.Status != 500 {
				t.Fatal(done, err)
			}
			checkWaiting(t, f)
		})
	}
}

// A wait without a head-bound approval only reconciles; it never compares.
func TestUnauthorizedMergeWaitSkipsBaseTipCheck(t *testing.T) {
	f := prtest.NewWithStatus(t, "frostyard", true, "merging")
	f.Mu.Lock()
	f.Green, f.Ready, f.HeadComparison = true, true, "diverged"
	f.Mu.Unlock()
	task, err := f.Task(t.Context(), f.PR.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	w := &Watcher{Store: f.Store, GitHub: f.Client, Users: f.Users, Now: func() time.Time { return task.UpdatedAt.Add(2 * time.Minute) }}
	if done, err := w.checkMerge(t.Context(), task); err != nil || done {
		t.Fatal(done, err)
	}
	if got, err := f.Task(t.Context(), task.ID); err != nil || got.Status != "merging" || headComparisons(f) != 0 || f.Operations() != "" {
		t.Fatal(got.Status, err, headComparisons(f), f.Operations())
	}
}

// waitingForMergeSlot reports whether a goroutine is blocked in pollMerge's
// own body. That happens only while it waits for a merge slot: every other
// wait in pollMerge is inside a call, which would be the top frame.
func waitingForMergeSlot() bool {
	buf := make([]byte, 1<<16)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		lines := strings.SplitN(g, "\n", 3)
		if len(lines) > 1 && (strings.Contains(lines[0], "[select") || strings.Contains(lines[0], "[chan send")) &&
			strings.HasPrefix(lines[1], "github.com/bketelsen/frosty/internal/ci.(*Watcher).pollMerge(") {
			return true
		}
	}
	return false
}

// Frosty merges one PR at a time per repository. A poll waiting for its
// repository's slot gives up without merging when its context ends; a slot
// held for another repository doesn't hold it back.
func TestMergeSlotSerializesOneRepository(t *testing.T) {
	f, w, task := mergingTask(t)
	own := w.mergeSlot(strings.ToUpper(task.Repo))
	own <- struct{}{}
	other := w.mergeSlot("frostyard/other")
	other <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := w.checkMerge(ctx, task)
		result <- err
	}()
	// A bound, not a sleep: fail clearly if the stack match ever stops
	// matching (for example after renaming pollMerge) instead of spinning.
	deadline := time.Now().Add(10 * time.Second)
	for !waitingForMergeSlot() {
		if time.Now().After(deadline) {
			t.Fatal("poll never blocked on the merge slot")
		}
		select {
		case err := <-result:
			t.Fatalf("poll did not wait for the held slot: %v, writes %q", err, f.Operations())
		default:
			runtime.Gosched()
		}
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	checkWaiting(t, f)
	f.Mu.Lock()
	reads := f.PullReads
	f.Mu.Unlock()
	if reads != 1 {
		t.Fatalf("reconciled %d times while the slot was held", reads)
	}

	<-own // frostyard/other's slot stays held
	if done, err := w.checkMerge(t.Context(), task); err != nil || !done || f.Operations() != "merge" {
		t.Fatal(done, err, f.Operations())
	}
	if len(own) != 0 || len(other) != 1 {
		t.Fatal("merge slot not given back")
	}
}
