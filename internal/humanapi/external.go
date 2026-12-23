package humanapi

import (
	"context"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/ci"
	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

// A pull request Frosty did not create can be approved and merged from its
// advisory review page once that review has approved the PR's current head
// (ADR-0019). The decision itself runs through the same code as Frosty's own
// pull requests: the review only decides who is eligible, then the PR is
// tracked as an external task and actPR does the rest.

// Passkey and audit kinds. The target of both is an advisory review ID.
const (
	KindApproveReviewed = "approve_reviewed_pr"
	KindMergeReviewed   = "approve_reviewed_merge"
)

// An external pull request's checks have had time to register by the time an
// advisory review of it finishes.
const reviewedCIAge = 2 * time.Minute

// ErrWorkflowMerge is the refusal for merging a PR that changes workflow files.
const ErrWorkflowMerge refusal = "This pull request changes files under .github/workflows/. Merge it on GitHub: Frosty's Apps have no workflows permission"

// CanApproveReviewed is the eligibility rule beside CanApprove: the PR is in a
// saved target, open, and a finished advisory review of exactly this head
// approved it. A new commit makes the review stale.
func CanApproveReviewed(rv store.PRReview, live github.Pull, saved bool, head string) bool {
	return saved && head != "" && rv.Status == "done" && rv.Verdict == "approve" && rv.HeadSHA == head &&
		live.HeadSHA == head && live.Number == rv.Number && live.State == "open" && !live.Merged
}

type reviewed struct {
	rv        store.PRReview
	live      github.Pull
	read      github.Token
	mergeBase string
	workflows []string
	truncated bool
}

// assess reads what the owner is about to approve. Nothing is written.
func (h *API) assess(ctx context.Context, reviewID int64, head string) (reviewed, error) {
	var a reviewed
	rv, err := h.st.PRReview(ctx, reviewID)
	if err != nil {
		return a, refusal("advisory review unavailable")
	}
	a.rv = rv
	if rv.Status != "done" || rv.Verdict != "approve" {
		return a, refusal("the advisory review has not approved this pull request")
	}
	if head == "" || rv.HeadSHA != head {
		return a, ErrHeadMoved
	}
	_, saved, err := h.st.Target(ctx, rv.Repo)
	if err != nil {
		return a, errStore
	}
	if !saved {
		return a, refusal("repository is not a Frosty target")
	}
	if tracked, ok, err := h.st.PRByNumber(ctx, rv.Repo, rv.Number); err != nil {
		return a, errStore
	} else if ok {
		task, err := h.st.Task(ctx, tracked.TaskID)
		if err != nil {
			return a, errStore
		}
		if !task.External {
			return a, refusal("Frosty created this pull request; decide it on its own page")
		}
	}
	if h.gh == nil {
		return a, errGitHub
	}
	if a.read, err = h.gh.RepoToken(ctx, rv.Repo, github.ReadPermissions); err != nil {
		return a, errGitHub
	}
	if a.live, err = h.gh.GetPull(ctx, a.read, rv.Repo, rv.Number); err != nil {
		return a, errGitHub
	}
	live := a.live
	if live.State != "open" || live.Merged {
		return a, refusal("PR closed")
	}
	if live.HeadSHA != head {
		return a, ErrHeadMoved
	}
	if !CanApproveReviewed(rv, live, saved, head) {
		return a, refusal("PR unavailable for review")
	}
	// The advisory read a diff against the base it recorded. A retargeted or
	// moved base changes that diff, so the opinion no longer covers this PR.
	if rv.BaseSHA == "" || rv.BaseSHA != live.BaseSHA {
		return a, refusal("the base branch changed since the advisory review; request a new review")
	}
	if live.BaseRepo != "" && !strings.EqualFold(live.BaseRepo, rv.Repo) || live.HeadRef == "" || live.BaseRef == "" || live.BaseSHA == "" || live.NodeID == "" {
		return a, refusal("pull request unavailable for review")
	}
	_, a.mergeBase, err = h.gh.CompareBase(ctx, a.read, rv.Repo, live.BaseSHA, head)
	if err != nil || a.mergeBase == "" {
		return a, errGitHub
	}
	files, truncated, err := h.gh.CompareFiles(ctx, a.read, rv.Repo, a.mergeBase, head)
	if err != nil {
		return a, errGitHub
	}
	// The flag also covers omitted patch text; only a full page of files can hide paths.
	_ = truncated
	a.truncated = len(files) >= 300
	var changes strings.Builder
	for _, f := range files {
		changes.WriteString("M\t" + f.Filename + "\n")
		if f.PreviousFilename != "" {
			changes.WriteString("M\t" + f.PreviousFilename + "\n")
		}
	}
	a.workflows = proof.WorkflowPaths(changes.String())
	result, err := ci.HeadResult(ctx, h.gh, a.read, rv.Repo, live.BaseRef, head, reviewedCIAge)
	if err != nil {
		return a, errGitHub
	}
	if result.State != "passed" {
		return a, refusal("checks are not green on this head")
	}
	// A head that moved while we read must not be acted on.
	after, err := h.gh.GetPull(ctx, a.read, rv.Repo, rv.Number)
	if err != nil {
		return a, errGitHub
	}
	if after.HeadSHA != head {
		return a, ErrHeadMoved
	}
	if after.BaseSHA != live.BaseSHA {
		return a, refusal("the base branch moved while this pull request was checked; try again")
	}
	return a, nil
}

func (a reviewed) mergeRefusal() error {
	switch {
	case len(a.workflows) > 0:
		return ErrWorkflowMerge
	case a.truncated:
		return refusal("The changed file list is too long to check for workflow files. Merge it on GitHub")
	}
	return nil
}

// ReviewOffer says which actions the advisory review page may offer and, when
// Approve and merge is withheld, why.
type ReviewOffer struct {
	Approve, Merge bool
	Notice         string
}

func (h *API) ReviewOffer(ctx context.Context, rv store.PRReview) ReviewOffer {
	a, err := h.assess(ctx, rv.ID, rv.HeadSHA)
	if err != nil {
		if len(a.workflows) > 0 && a.live.HeadSHA == rv.HeadSHA {
			// Withheld for another reason, but the owner still needs the GitHub-only explanation.
			return ReviewOffer{Notice: ErrWorkflowMerge.Error() + " (" + redact.Scrub(a.workflows[0]) + ")"}
		}
		return ReviewOffer{}
	}
	offer := ReviewOffer{Approve: true, Merge: true}
	if err = a.mergeRefusal(); err != nil {
		offer.Merge = false
		offer.Notice = err.Error()
		if len(a.workflows) > 0 {
			offer.Notice += " (" + redact.Scrub(a.workflows[0]) + ")"
		}
	}
	return offer
}

// ReviewPreview never authorizes an action. A refused begin is audited, as
// PRPreview does, though no assertion follows.
func (h *API) ReviewPreview(ctx context.Context, kind string, reviewID int64, head string, by Approver) (store.PR, error) {
	a, err := h.assess(ctx, reviewID, head)
	if err == nil && kind == KindMergeReviewed {
		err = a.mergeRefusal()
	}
	if err != nil {
		return store.PR{}, h.audit(ctx, kind, reviewID, head, by, func(int64) error { return err })
	}
	return store.PR{Repo: a.rv.Repo, Number: a.rv.Number, HeadSHA: head}, nil
}

func (h *API) ApproveReviewed(ctx context.Context, reviewID int64, head string, by Approver) error {
	return h.decide(ctx, KindApproveReviewed, reviewID, head, by, func(row int64) error { return h.actReviewed(ctx, reviewID, head, false, row) })
}

func (h *API) ApproveAndMergeReviewed(ctx context.Context, reviewID int64, head string, by Approver) error {
	return h.decide(ctx, KindMergeReviewed, reviewID, head, by, func(row int64) error { return h.actReviewed(ctx, reviewID, head, true, row) })
}

func (h *API) actReviewed(ctx context.Context, reviewID int64, head string, merge bool, approvalID int64) error {
	a, err := h.assess(ctx, reviewID, head)
	if err != nil {
		return err
	}
	if merge {
		if err = a.mergeRefusal(); err != nil {
			return err
		}
	}
	live := a.live
	id, err := h.st.AdoptExternalPR(ctx, store.ExternalPR{
		Repo: a.rv.Repo, Number: a.rv.Number, Title: live.Title, URL: live.URL, Branch: live.HeadRef,
		BaseBranch: live.BaseRef, Head: head, MergeBase: a.mergeBase, Draft: live.Draft,
	}, "advisory review")
	if err != nil {
		return errStore
	}
	// From here the PR is handled exactly like one Frosty created.
	return h.actPR(ctx, id, head, merge, approvalID, live.BaseSHA)
}
