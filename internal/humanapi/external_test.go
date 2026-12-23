package humanapi

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

// reviewedFixture is a Dependabot-style PR in a saved target, with green
// checks and an approving advisory review of its current head.
func reviewedFixture(t *testing.T) (*prtest.Fixture, int64) {
	t.Helper()
	f := prtest.NewExternal(t, "frostyard", true)
	f.Mu.Lock()
	f.Green = true
	f.Mu.Unlock()
	id, err := f.AddReview(t.Context(), "approve", prtest.Head)
	if err != nil {
		t.Fatal(err)
	}
	return f, id
}

// tracked points the shared merge helpers at the task adopted for the PR.
func tracked(t *testing.T, f *prtest.Fixture) store.PR {
	t.Helper()
	p, ok, err := f.PRByNumber(t.Context(), f.PR.Repo, f.PR.Number)
	if err != nil || !ok {
		t.Fatal("PR not tracked", err)
	}
	f.PR.TaskID = p.TaskID
	return p
}

func untracked(t *testing.T, f *prtest.Fixture) {
	t.Helper()
	if _, ok, err := f.PRByNumber(t.Context(), f.PR.Repo, f.PR.Number); err != nil || ok {
		t.Fatal("PR must not be tracked", err)
	}
	if f.Operations() != "" {
		t.Fatal("GitHub was written to:", f.Operations())
	}
}

func TestApproveAndMergeReviewedPRFromAnotherAuthor(t *testing.T) {
	ctx := t.Context()
	f, id := reviewedFixture(t)
	if err := actions(f).ApproveAndMergeReviewed(ctx, id, prtest.Head, brian); err != nil || f.Operations() != "approve,ready" {
		t.Fatal(f.Operations(), err)
	}
	p := tracked(t, f)
	task, err := f.Task(ctx, p.TaskID)
	if err != nil || !task.External || task.Status != "merging" || p.Branch != "dependabot/go_modules/x" {
		t.Fatal(task, p, err)
	}
	w, _ := mergeWatcher(t, f)
	pollMerge(t, w, f, "approve,ready,merge")
	checkStatus(t, f, "merged")
	// The same merge call as Frosty's own PRs, with the PR's own title.
	if want := map[string]string{"headline": "Sled (#43)", "body": ""}; !maps.Equal(f.MergeMessage, want) {
		t.Fatalf("merge message %q, want %q", f.MergeMessage, want)
	}
	rows, err := f.Approvals(ctx)
	if err != nil || len(rows) != 1 || rows[0].Kind != KindMergeReviewed || rows[0].Binding != prtest.Head || rows[0].CredentialID != "credential" {
		t.Fatal(rows, err)
	}
}

func TestApproveReviewedPRDoesNotMerge(t *testing.T) {
	f, id := reviewedFixture(t)
	if err := actions(f).ApproveReviewed(t.Context(), id, prtest.Head, brian); err != nil || f.Operations() != "approve" {
		t.Fatal(f.Operations(), err)
	}
	p := tracked(t, f)
	checkStatus(t, f, "approved")
	if _, ok, _ := f.MergeWait(t.Context(), p.TaskID); ok {
		t.Fatal("approve alone created a merge wait")
	}
}

func TestReviewedPRRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, f *prtest.Fixture) (int64, string)
		want  error
	}{
		{"no review", func(t *testing.T, f *prtest.Fixture) (int64, string) { return 999, prtest.Head }, nil},
		{"verdict is not approve", func(t *testing.T, f *prtest.Fixture) (int64, string) {
			id, err := f.AddReview(t.Context(), "changes_requested", prtest.Head)
			if err != nil {
				t.Fatal(err)
			}
			return id, prtest.Head
		}, nil},
		{"needs context", func(t *testing.T, f *prtest.Fixture) (int64, string) {
			id, err := f.AddReview(t.Context(), "needs_context", prtest.Head)
			if err != nil {
				t.Fatal(err)
			}
			return id, prtest.Head
		}, nil},
		{"review of an older head", func(t *testing.T, f *prtest.Fixture) (int64, string) {
			id, err := f.AddReview(t.Context(), "approve", prtest.Moved)
			if err != nil {
				t.Fatal(err)
			}
			return id, prtest.Moved
		}, ErrHeadMoved},
		{"review not finished", func(t *testing.T, f *prtest.Fixture) (int64, string) {
			id, err := f.QueuePRReview(t.Context(), store.PRReview{Repo: f.PR.Repo, Number: f.PR.Number, HeadSHA: prtest.Head})
			if err != nil {
				t.Fatal(err)
			}
			return id, prtest.Head
		}, nil},
		{"head moved after the review", func(t *testing.T, f *prtest.Fixture) (int64, string) {
			id, err := f.AddReview(t.Context(), "approve", prtest.Head)
			f.Mu.Lock()
			f.Head = prtest.Moved
			f.Mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			return id, prtest.Head
		}, ErrHeadMoved},
		{"checks are not green", func(t *testing.T, f *prtest.Fixture) (int64, string) {
			f.Mu.Lock()
			f.Green = false
			f.Mu.Unlock()
			id, err := f.AddReview(t.Context(), "approve", prtest.Head)
			if err != nil {
				t.Fatal(err)
			}
			return id, prtest.Head
		}, nil},
		{"closed", func(t *testing.T, f *prtest.Fixture) (int64, string) {
			id, err := f.AddReview(t.Context(), "approve", prtest.Head)
			f.Mu.Lock()
			f.Closed = true
			f.Mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			return id, prtest.Head
		}, nil},
		{"not a saved target", func(t *testing.T, f *prtest.Fixture) (int64, string) {
			id, err := f.QueuePRReview(t.Context(), store.PRReview{Repo: "other/repo", Number: 1, HeadSHA: prtest.Head})
			if err != nil {
				t.Fatal(err)
			}
			r, _, err := f.NextPRReview(t.Context(), 5, 5, nil)
			if err != nil || r.ID != id {
				t.Fatal(err)
			}
			r.Verdict = "approve"
			if err = f.FinishPRReview(t.Context(), r, "done"); err != nil {
				t.Fatal(err)
			}
			return id, prtest.Head
		}, nil},
	}
	for _, tc := range cases {
		for _, merge := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				f := prtest.NewExternal(t, "frostyard", true)
				f.Mu.Lock()
				f.Green = true
				f.Mu.Unlock()
				id, head := tc.setup(t, f)
				h := actions(f)
				var err error
				if merge {
					err = h.ApproveAndMergeReviewed(t.Context(), id, head, brian)
				} else {
					err = h.ApproveReviewed(t.Context(), id, head, brian)
				}
				if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
					t.Fatal("not refused:", err)
				}
				untracked(t, f)
				rows, aerr := f.Approvals(t.Context())
				if aerr != nil || len(rows) != 1 || !strings.HasPrefix(rows[0].Outcome, "refused: ") && !strings.HasPrefix(rows[0].Outcome, "error: ") {
					t.Fatal(rows, aerr)
				}
			})
		}
	}
}

func TestReviewedPRNeedsPasskey(t *testing.T) {
	f, id := reviewedFixture(t)
	none := brian
	none.CredentialID = ""
	if err := actions(f).ApproveAndMergeReviewed(t.Context(), id, prtest.Head, none); err == nil {
		t.Fatal("approved without a passkey")
	}
	untracked(t, f)
}

func TestReviewedPRHeadMovesDuringMergeWait(t *testing.T) {
	f, id := reviewedFixture(t)
	if err := actions(f).ApproveAndMergeReviewed(t.Context(), id, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	tracked(t, f)
	w, m := mergeWatcher(t, f)
	f.Mu.Lock()
	f.Head = prtest.Moved
	f.Mu.Unlock()
	w.Now = func() time.Time { return m.StartedAt.Add(time.Minute) }
	if _, err := w.Check(t.Context(), f.PR.TaskID); err != nil {
		t.Fatal(err)
	}
	if f.Operations() != "approve,ready" {
		t.Fatal("merged a head the owner did not approve:", f.Operations())
	}
	if _, ok, _ := f.MergeWait(t.Context(), f.PR.TaskID); ok {
		t.Fatal("merge wait survived a new head")
	}
	// The old review does not cover the new head.
	if offer := actions(f).ReviewOffer(t.Context(), mustReview(t, f, id)); offer.Approve || offer.Merge {
		t.Fatal("offered actions for a head no review approved", offer)
	}
}

func TestReviewedPRChecksNotGreenAfterApproval(t *testing.T) {
	f, id := reviewedFixture(t)
	f.Mu.Lock()
	f.Blocked = true
	f.Mu.Unlock()
	if err := actions(f).ApproveAndMergeReviewed(t.Context(), id, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	tracked(t, f)
	w, _ := mergeWatcher(t, f)
	f.Mu.Lock()
	f.Green = false
	f.Mu.Unlock()
	pollMerge(t, w, f, "approve,ready")
	checkStatus(t, f, "merging")
}

func mustReview(t *testing.T, f *prtest.Fixture, id int64) store.PRReview {
	t.Helper()
	rv, err := f.PRReview(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rv
}

func TestReviewedPRWithWorkflowChangeOffersNoMerge(t *testing.T) {
	f, id := reviewedFixture(t)
	f.Mu.Lock()
	f.Changed = []string{"go.mod", ".github/workflows/ci.yml"}
	f.Mu.Unlock()
	h := actions(f)
	offer := h.ReviewOffer(t.Context(), mustReview(t, f, id))
	if !offer.Approve || offer.Merge || !strings.Contains(offer.Notice, "workflows permission") || !strings.Contains(offer.Notice, ".github/workflows/ci.yml") {
		t.Fatal(offer)
	}
	if _, err := h.ReviewPreview(t.Context(), KindMergeReviewed, id, prtest.Head, brian); !errors.Is(err, ErrWorkflowMerge) {
		t.Fatal(err)
	}
	if err := h.ApproveAndMergeReviewed(t.Context(), id, prtest.Head, brian); !errors.Is(err, ErrWorkflowMerge) {
		t.Fatal(err)
	}
	untracked(t, f)
	// Approve alone is still allowed.
	if err := h.ApproveReviewed(t.Context(), id, prtest.Head, brian); err != nil || f.Operations() != "approve" {
		t.Fatal(f.Operations(), err)
	}
}

func TestReviewOfferForEligiblePR(t *testing.T) {
	f, id := reviewedFixture(t)
	offer := actions(f).ReviewOffer(t.Context(), mustReview(t, f, id))
	if !offer.Approve || !offer.Merge || offer.Notice != "" {
		t.Fatal(offer)
	}
}

func TestFrostyOwnPRIsNotDecidedFromAReview(t *testing.T) {
	f := prtest.New(t, "frostyard", true)
	f.Mu.Lock()
	f.Green = true
	f.Mu.Unlock()
	if err := f.SaveTarget(t.Context(), store.Target{Repo: f.PR.Repo, BaseBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	id, err := f.AddReview(t.Context(), "approve", prtest.Head)
	if err != nil {
		t.Fatal(err)
	}
	if err = actions(f).ApproveAndMergeReviewed(t.Context(), id, prtest.Head, brian); err == nil || f.Operations() != "" {
		t.Fatal("decided a Frosty PR through the external path:", err)
	}
	checkStatus(t, f, "your_review")
}

func TestExternalTaskIsNeverSentBackOrLabelled(t *testing.T) {
	ctx := t.Context()
	f, id := reviewedFixture(t)
	if err := actions(f).ApproveReviewed(ctx, id, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
	p := tracked(t, f)
	task, err := f.Task(ctx, p.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	task.Candidate = prtest.Head
	p.Branch = "frosty/" + strings.Repeat("a", 16)
	if CanSendBack(task, p, prtest.Head) {
		t.Fatal("offered to send an external PR back to Frosty")
	}
	work, err := f.ReadyLabelWork(ctx)
	if err != nil || len(work) != 0 {
		t.Fatal("Frosty would label a PR it did not create", work, err)
	}
}

// A reviewed PR that changes workflow files may be approved alone. Once it is
// tracked, the regular PR path must not become a way around the advisory,
// workflow-file and base checks (review of 4c503a8).
func TestTrackedExternalPRCannotMergeThroughTheRegularPath(t *testing.T) {
	ctx := t.Context()
	f, id := reviewedFixture(t)
	f.Mu.Lock()
	f.Changed = []string{"go.mod", ".github/workflows/ci.yml"}
	f.Mu.Unlock()
	h := actions(f)
	if err := h.ApproveReviewed(ctx, id, prtest.Head, brian); err != nil || f.Operations() != "approve" {
		t.Fatal(f.Operations(), err)
	}
	p := tracked(t, f)
	for _, kind := range []string{"approve_pr", "approve_merge"} {
		if _, err := h.PRPreview(ctx, kind, p.TaskID, prtest.Head, brian); !errors.Is(err, ErrDecideFromReview) {
			t.Fatal(kind, err)
		}
	}
	if err := h.ApproveAndMerge(ctx, p.TaskID, prtest.Head, brian); !errors.Is(err, ErrDecideFromReview) {
		t.Fatal(err)
	}
	if err := h.ApprovePR(ctx, p.TaskID, prtest.Head, brian); !errors.Is(err, ErrDecideFromReview) {
		t.Fatal(err)
	}
	if _, ok, err := f.MergeWait(ctx, p.TaskID); err != nil || ok || f.Operations() != "approve" {
		t.Fatal("merge wait started", ok, f.Operations(), err)
	}
	// The reviewed path itself still refuses the merge.
	if err := h.ApproveAndMergeReviewed(ctx, id, prtest.Head, brian); !errors.Is(err, ErrWorkflowMerge) {
		t.Fatal(err)
	}
}

// The merge must be authorized for the base tip whose diff was checked. If
// the base moves on the same branch while the head stays, nothing is merged.
func TestReviewedPRBaseMovesBeforeAuthorization(t *testing.T) {
	ctx := t.Context()
	f, id := reviewedFixture(t)
	const newer = "dddddddddddddddddddddddddddddddddddddddd"
	f.Mu.Lock()
	// Reads: two by the assessment before the action, then the shared path's.
	f.OnPull = func(n int) {
		if n == 3 {
			f.Base = newer
		}
	}
	f.Mu.Unlock()
	if err := actions(f).ApproveAndMergeReviewed(ctx, id, prtest.Head, brian); err == nil || !strings.Contains(err.Error(), "base branch moved") || f.Operations() != "" {
		t.Fatal("authorized a merge for an unassessed base:", f.Operations(), err)
	}
	if _, ok, err := f.PRByNumber(ctx, f.PR.Repo, f.PR.Number); err != nil || ok && f.Operations() != "" {
		t.Fatal(ok, err)
	}
}

// A fork is eligible by the same rule as a branch in the repository.
func TestApproveAndMergeReviewedForkPR(t *testing.T) {
	ctx := t.Context()
	f, id := reviewedFixture(t)
	f.Mu.Lock()
	f.HeadRepo = "someone/sled"
	f.Mu.Unlock()
	h := actions(f)
	if offer := h.ReviewOffer(ctx, mustReview(t, f, id)); !offer.Approve || !offer.Merge {
		t.Fatal(offer)
	}
	if err := h.ApproveAndMergeReviewed(ctx, id, prtest.Head, brian); err != nil || f.Operations() != "approve,ready" {
		t.Fatal(f.Operations(), err)
	}
	tracked(t, f)
	w, _ := mergeWatcher(t, f)
	pollMerge(t, w, f, "approve,ready,merge")
	checkStatus(t, f, "merged")
}

func TestReviewedPROmittedPatchTextStillMerges(t *testing.T) {
	f, id := reviewedFixture(t)
	f.Mu.Lock()
	f.Patch = "" // GitHub omitted the patch text; the file path is complete
	f.Mu.Unlock()
	h := actions(f)
	offer := h.ReviewOffer(t.Context(), mustReview(t, f, id))
	if !offer.Approve || !offer.Merge || offer.Notice != "" {
		t.Fatal(offer)
	}
	if _, err := h.ReviewPreview(t.Context(), KindMergeReviewed, id, prtest.Head, brian); err != nil {
		t.Fatal(err)
	}
}

func TestReviewedPRIncompletePathListWithholdsMerge(t *testing.T) {
	f, id := reviewedFixture(t)
	names := make([]string, 300)
	for i := range names {
		names[i] = fmt.Sprintf("pkg/f%d.go", i)
	}
	f.Mu.Lock()
	f.Changed = names
	f.Mu.Unlock()
	h := actions(f)
	offer := h.ReviewOffer(t.Context(), mustReview(t, f, id))
	if !offer.Approve || offer.Merge || !strings.Contains(offer.Notice, "too long") {
		t.Fatal(offer)
	}
	if _, err := h.ReviewPreview(t.Context(), KindMergeReviewed, id, prtest.Head, brian); err == nil {
		t.Fatal("authorized a merge with an incomplete file list")
	}
}

func TestReviewedPRWorkflowChangeWithRedChecksKeepsNotice(t *testing.T) {
	f, id := reviewedFixture(t)
	f.Mu.Lock()
	f.Changed = []string{"go.mod", ".github/workflows/ci.yml"}
	f.Green = false
	f.Mu.Unlock()
	offer := actions(f).ReviewOffer(t.Context(), mustReview(t, f, id))
	if offer.Approve || offer.Merge || !strings.Contains(offer.Notice, "workflows permission") || !strings.Contains(offer.Notice, ".github/workflows/ci.yml") {
		t.Fatal(offer)
	}
}

// An advisory approval read one base; a retargeted base changes the diff, so
// the approval cannot unlock the owner's decision even with an unchanged head.
func TestReviewedPRRefusesWhenBaseDiffersFromAdvisory(t *testing.T) {
	f, id := reviewedFixture(t)
	f.Mu.Lock()
	f.Base = "dddddddddddddddddddddddddddddddddddddddd"
	f.Mu.Unlock()
	err := actions(f).ApproveReviewed(t.Context(), id, prtest.Head, brian)
	if err == nil || !strings.Contains(err.Error(), "base branch changed") {
		t.Fatal(err)
	}
	untracked(t, f)
}
