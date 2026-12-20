// Package humanapi contains decisions reserved for the dashboard owner.
package humanapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

type API struct {
	sf       *stageflow.Client
	answers  sync.Mutex
	st       *store.Store
	gh       *github.Client
	users    *github.UserTokens
	login    string
	defaults config.Limits
}

type Approver struct{ Login, Node, CredentialID string }

func New(st *store.Store, s *delivery.Scheduler) *API {
	h := &API{st: st}
	if s != nil && s.Runner != nil {
		h.sf = s.Runner.SF
	}
	if s != nil {
		h.defaults = s.Defaults
	}
	return h
}

// WithLimits sets the config defaults for the delivery limits. It matters when
// no scheduler is configured (Stageflow disabled), so New had none to copy.
func (h *API) WithLimits(l config.Limits) { h.defaults = l }

func (h *API) WithGitHub(gh *github.Client, users *github.UserTokens, login string) {
	h.gh, h.users, h.login = gh, users, login
}

type refusal string

func (r refusal) Error() string { return string(r) }

const ErrHeadMoved refusal = "head moved"

type movedAfterPost string

func (e movedAfterPost) Error() string {
	return "head moved after " + string(e) + " was posted on GitHub"
}
func (e movedAfterPost) Is(target error) bool { return target == ErrHeadMoved }

var errGitHub = errors.New("GitHub could not complete the request")
var errStore = errors.New("could not record decision")

// Only fixed, user-facing errors cross the audit and HTTP boundary.
func (h *API) decide(ctx context.Context, kind string, id int64, binding string, by Approver, act func(int64) error) error {
	return h.audit(ctx, kind, id, binding, by, func(row int64) error {
		if kind != "deny_batch" && strings.TrimSpace(by.CredentialID) == "" {
			return refusal("passkey required")
		}
		return act(row)
	})
}

func (h *API) audit(ctx context.Context, kind string, id int64, binding string, by Approver, act func(int64) error) error {
	targets, _ := json.Marshal([]string{fmt.Sprint(id)})
	auditCtx := context.WithoutCancel(ctx)
	row, err := h.st.StartApproval(auditCtx, store.Approval{Kind: kind, Targets: string(targets), Binding: binding, Login: by.Login, Node: by.Node, CredentialID: by.CredentialID})
	if err != nil {
		return errStore
	}
	err = act(row)
	outcome := "done"
	var refused refusal
	if errors.As(err, &refused) {
		outcome = "refused: " + refused.Error()
	} else if err != nil {
		outcome = "error: " + err.Error()
	}
	if h.st.FinishApproval(auditCtx, row, outcome) != nil {
		return errStore
	}
	return err
}

func (h *API) BatchPreview(ctx context.Context, id int64, binding string) (int, error) {
	b, tasks, err := h.st.Batch(ctx, id)
	if err != nil || b.Status != "awaiting_approval" {
		return 0, refusal("batch unavailable")
	}
	plans := make([]delivery.Plan, len(tasks))
	for i, t := range tasks {
		plans[i], err = delivery.StoredPlan(ctx, t)
		if err != nil || t.Status != "awaiting_approval" {
			return 0, refusal("batch fingerprint changed")
		}
	}
	current, err := delivery.BatchDigest(plans)
	if err != nil || len(plans) == 0 || current != binding || current != b.Digest {
		return 0, refusal("batch fingerprint changed")
	}
	return len(plans), nil
}

func (h *API) ApproveBatch(ctx context.Context, id int64, digest string, by Approver) error {
	return h.decide(ctx, "approve_batch", id, digest, by, func(row int64) error {
		if _, err := h.BatchPreview(ctx, id, digest); err != nil {
			return err
		}
		return h.batchDecision(ctx, id, digest, "approved", by)
	})
}

func (h *API) DenyBatch(ctx context.Context, id int64, by Approver) error {
	b, _, err := h.st.Batch(ctx, id)
	return h.decide(ctx, "deny_batch", id, b.Digest, by, func(row int64) error {
		if err != nil {
			return refusal("batch unavailable")
		}
		return h.batchDecision(ctx, id, b.Digest, "denied", by)
	})
}
func (h *API) batchDecision(ctx context.Context, id int64, digest, status string, by Approver) error {
	err := h.st.DecideBatch(ctx, id, digest, status, by.Login+"@"+by.Node)
	if errors.Is(err, store.ErrNotFound) {
		return refusal("batch already decided")
	}
	if err != nil {
		return errStore
	}
	return nil
}

func (h *API) ApprovePR(ctx context.Context, id int64, head string, by Approver) error {
	return h.decide(ctx, "approve_pr", id, head, by, func(row int64) error { return h.actPR(ctx, id, head, false, row, "") })
}
func (h *API) ApproveAndMerge(ctx context.Context, id int64, head string, by Approver) error {
	return h.decide(ctx, "approve_merge", id, head, by, func(row int64) error { return h.actPR(ctx, id, head, true, row, "") })
}

type pull struct {
	store.PR
	builtBase string
	live      github.Pull
	read      github.Token
	external  bool
}

// ErrDecideFromReview is the refusal when the regular PR path is used for a
// pull request Frosty did not create (ADR-0019). Its advisory review page
// applies the review, workflow-file and base checks that the regular path has
// no way to apply.
const ErrDecideFromReview refusal = "Frosty did not create this pull request; approve it from its advisory review"

// PRPreview never authorizes an action. Audit a refused begin even though no
// passkey assertion will be submitted for it.
func (h *API) PRPreview(ctx context.Context, kind string, id int64, head string, by Approver) (store.PR, error) {
	p, err := h.readPR(ctx, id, head, CanApprove)
	if err == nil && p.external {
		err = ErrDecideFromReview
	}
	if err != nil {
		return store.PR{}, h.audit(ctx, kind, id, head, by, func(row int64) error { return err })
	}
	return p.PR, nil
}

func CanApprove(task store.Task, pr store.PR, head string) bool {
	return (task.Status == "your_review" || task.Status == "approved") && task.ID == pr.TaskID && task.Repo == pr.Repo && pr.State == "open" && pr.CIState == "passed" && head != "" && pr.HeadSHA == head
}

func (h *API) readPR(ctx context.Context, id int64, head string, allowed func(store.Task, store.PR, string) bool) (pull, error) {
	var p pull
	pr, ok, err := h.st.PRByTask(ctx, id)
	if err != nil {
		return p, errStore
	}
	if !ok {
		return p, refusal("not a Frosty PR")
	}
	if pr.State != "open" {
		return p, refusal("PR closed")
	}
	if head == "" || head != pr.HeadSHA {
		return p, ErrHeadMoved
	}
	task, err := h.st.Task(ctx, id)
	if err != nil || !allowed(task, pr, head) {
		return p, refusal("PR unavailable for review")
	}
	if h.gh == nil {
		return p, errGitHub
	}
	p.builtBase = task.BuiltBase()
	p.external = task.External
	p.PR = pr
	p.read, err = h.gh.RepoToken(ctx, pr.Repo, github.ReadPermissions)
	if err != nil {
		return p, errGitHub
	}
	if err = h.refresh(ctx, &p); err != nil {
		return p, err
	}
	return p, nil
}

func (h *API) refresh(ctx context.Context, p *pull) error {
	live, err := h.gh.GetPull(ctx, p.read, p.Repo, p.Number)
	if err != nil {
		return errGitHub
	}
	if live.State != "open" || live.Merged {
		return refusal("PR closed")
	}
	if live.HeadSHA != p.HeadSHA {
		// Keep the dashboard usable even if GitHub never delivers synchronize.
		if err := h.st.ApplyPRNotice(ctx, p.Repo, p.Number, "synchronize", live.HeadSHA, false); err != nil {
			return errStore
		}
		return ErrHeadMoved
	}
	if live.BaseRef != p.BaseBranch || live.HeadRef != p.Branch || !p.external && live.HeadRepo != "" && live.HeadRepo != p.Repo || live.BaseRepo != "" && live.BaseRepo != p.Repo || p.live.NodeID != "" && p.live.NodeID != live.NodeID {
		return refusal("PR target changed")
	}
	// Only approval actions refresh a previously read pull. A changed tip
	// invalidates the binding even if it was a normal fast-forward.
	if p.live.HeadSHA != "" && p.live.BaseSHA != live.BaseSHA {
		if err := h.checkBase(ctx, *p, live.BaseSHA); err != nil {
			return err
		}
		return refusal("PR target changed")
	}
	p.live, p.Draft = live, live.Draft
	return nil
}

func (h *API) userToken(ctx context.Context, repo string) (github.Token, error) {
	if h.users == nil {
		return github.Token{}, errGitHub
	}
	app, _, err := h.gh.InstallationForRepo(ctx, repo)
	if err != nil {
		return github.Token{}, errGitHub
	}
	access, err := h.users.Access(ctx, app)
	if errors.Is(err, github.ErrUserNotLinked) {
		return github.Token{}, refusal("Link your GitHub account for " + app.Name + " in Settings")
	}
	if err != nil {
		return github.Token{}, errGitHub
	}
	return github.Token{Value: access}, nil
}

func (h *API) mergeSettings(ctx context.Context, p pull) (string, error) {
	t, _, err := h.st.Target(ctx, p.Repo)
	if err != nil {
		return "", errStore
	}
	squash, merge, rebase, err := h.gh.RepoMergeSettings(ctx, p.read, p.Repo)
	if err != nil {
		return "", errGitHub
	}
	for _, option := range []struct {
		name    string
		allowed bool
	}{{"squash", squash}, {"merge", merge}, {"rebase", rebase}} {
		if option.allowed && (t.MergeMethod == "" || t.MergeMethod == option.name) {
			return option.name, nil
		}
	}
	return "", refusal("no allowed merge method")
}

func (h *API) checkBase(ctx context.Context, p pull, tip string) error {
	if p.builtBase == "" || tip == "" {
		return errGitHub
	}
	contains, err := h.gh.ContainsBase(ctx, p.read, p.Repo, p.builtBase, tip)
	if err != nil {
		return errGitHub
	}
	if !contains {
		if err := h.st.MarkBaseRewritten(ctx, p.PR, p.builtBase); err != nil {
			return errStore
		}
		return refusal("base rewritten")
	}
	return nil
}

// actPR is the one approval and merge path. assessedBase is set only by the
// advisory-review path: the base tip its workflow-file check was made against.
// A pull request Frosty did not create is acted on only with it, and only if
// the base still is that tip.
func (h *API) actPR(ctx context.Context, id int64, head string, merge bool, approvalID int64, assessedBase string) (result error) {
	var posted string
	defer func() {
		if posted != "" && errors.Is(result, ErrHeadMoved) {
			result = movedAfterPost(posted)
		}
	}()
	unlock := h.st.LockPRDecision()
	defer unlock()
	p, err := h.readPR(ctx, id, head, CanApprove)
	if err != nil {
		return err
	}
	if p.external != (assessedBase != "") {
		return ErrDecideFromReview
	}
	if assessedBase != "" && p.live.BaseSHA != assessedBase {
		return refusal("the base branch moved since this pull request was checked; reload the review")
	}
	user, err := h.userToken(ctx, p.Repo)
	if err != nil {
		return err
	}
	var method string
	var approved bool
	if merge {
		if p.live.NodeID == "" || p.live.BaseSHA == "" {
			return errGitHub
		}
		method, err = h.mergeSettings(ctx, p)
		if err != nil {
			return err
		}
		reviews, err := h.gh.PullReviews(ctx, p.read, p.Repo, p.Number)
		if err != nil {
			return errGitHub
		}
		for _, r := range reviews {
			if strings.EqualFold(r.Login, h.login) && r.State == "APPROVED" && r.CommitID == head {
				approved = true
			}
		}
	}
	if err = h.refresh(ctx, &p); err != nil {
		return err
	}
	if err = h.checkBase(ctx, p, p.live.BaseSHA); err != nil {
		return err
	}
	if !approved {
		if err = h.gh.ApprovePull(ctx, user, p.Repo, p.Number, head); err != nil {
			return h.mutationError(ctx, &p)
		}
		posted = "approve"
		if err = h.refresh(ctx, &p); err != nil {
			return err
		}
	}
	if !merge {
		return h.record(ctx, p, nil)
	}
	// Include runs created while the mutation is in flight. GitHub reports
	// created_at to the second. Start the full grace period on confirmation.
	wait := store.MergeWait{ApprovalID: approvalID, Head: head, BaseSHA: p.live.BaseSHA, Method: method, WorkflowSince: time.Now().Truncate(time.Second)}
	wait.StartedAt = time.Now()
	if p.Draft {
		if err = h.gh.MarkReady(ctx, user, p.live.NodeID); err != nil {
			return h.mutationError(ctx, &p)
		}
		posted = "ready"
		wait.StartedAt = time.Now()
		if err = h.refresh(ctx, &p); err != nil {
			return err
		}
		if p.Draft {
			return refusal("PR is still a draft")
		}
	}
	return h.record(ctx, p, &wait)
}

func (h *API) mutationError(ctx context.Context, p *pull) error {
	if err := h.refresh(ctx, p); err != nil {
		return err
	}
	return errGitHub
}
func (h *API) record(ctx context.Context, p pull, wait *store.MergeWait) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := h.st.RecordPRDecision(ctx, p.PR, wait)
	if errors.Is(err, store.ErrNotFound) {
		current, ok, e := h.st.PRByTask(ctx, p.TaskID)
		if e == nil && ok && current.HeadSHA != p.HeadSHA {
			return ErrHeadMoved
		}
		if e == nil && ok && current.State == "merged" && wait != nil {
			return nil
		}
		return refusal("PR unavailable for review")
	}
	if err != nil {
		return errStore
	}
	return nil
}
