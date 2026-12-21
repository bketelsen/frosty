package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

var errDismissBeforePush = errors.New("could not dismiss your approval of the old head; nothing was pushed")

type updateTarget struct {
	task store.Task
	plan proof.Plan
	pr   store.PR
	tok  github.Token
	live github.Pull
}

// withUpdatingPR serializes publication and reconciles an interrupted close.
// Only the updater can claim a task for update, excluding any merge wait.
func (p *Publisher) withUpdatingPR(ctx context.Context, id int64, old string, change func(updateTarget) error) error {
	if _, busy := p.active.LoadOrStore(id, true); busy {
		return nil
	}
	defer p.active.Delete(id)
	t, err := p.Store.Task(ctx, id)
	if err != nil || t.Status != "updating" {
		return err
	}
	plan, err := proof.StoredPlan(ctx, t)
	if err != nil {
		return err
	}
	pr, ok, err := p.Store.PRByTask(ctx, id)
	if err != nil {
		return err
	}
	if !ok || pr.State != "open" || pr.Repo != t.Repo || pr.Branch != "frosty/"+t.PlanDigest[:16] || pr.BaseBranch != plan.BaseBranch || pr.HeadSHA != old {
		return errors.New("PR update does not match the tracked branch and head")
	}
	tok, err := p.GitHub.RepoToken(ctx, pr.Repo, github.PublishPermissions)
	if err != nil {
		return errors.New("could not obtain GitHub publish credential")
	}
	live, err := p.readUpdatePull(ctx, tok, pr)
	if err != nil || live.State == "closed" {
		return err
	}
	err = change(updateTarget{task: t, plan: plan, pr: pr, tok: tok, live: live})
	var refusal *gitops.WorkflowRefusal
	switch {
	case errors.As(err, &refusal):
		err = fmt.Errorf("%w: the base branch changed %s; Frosty's App cannot push workflow changes. Update this PR by hand or close it", ErrPushRefused, redact.Scrub(refusal.File))
	case errors.Is(err, gitops.ErrBranchChanged):
		// Preserve the exact non-retryable reason even if cleanup also failed.
		err = gitops.ErrBranchChanged
	case errors.Is(err, errDismissBeforePush):
	default:
		return err
	}
	recordPublishFailure(&t, err)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if saveErr := p.Store.UpdateTask(saveCtx, t); saveErr != nil {
		return saveErr
	}
	return err
}

func (p *Publisher) readUpdatePull(ctx context.Context, tok github.Token, pr store.PR) (github.Pull, error) {
	live, err := p.GitHub.GetPull(ctx, tok, pr.Repo, pr.Number)
	if err != nil {
		return github.Pull{}, errors.New("could not confirm PR for update")
	}
	if live.State == "closed" {
		return live, p.Store.ApplyPRNotice(ctx, pr.Repo, pr.Number, "closed", live.HeadSHA, live.Merged)
	}
	if live.HeadRepo != pr.Repo || live.BaseRepo != pr.Repo || live.HeadRef != pr.Branch || live.BaseRef != pr.BaseBranch {
		return github.Pull{}, errors.New("PR no longer matches the approved target")
	}
	return live, nil
}

// Update resumes from the remote branch and GitHub after a lost reply. The
// stored head stays at old until all side effects have succeeded.
func (p *Publisher) Update(ctx context.Context, id int64, old, next string) error {
	return p.withUpdatingPR(ctx, id, old, func(u updateTarget) error {
		if old == next || u.task.Candidate != next || u.task.Verdict != "approve" || u.task.AttemptsUsed > u.task.Allowed() || p.UserLogin == "" {
			return errors.New("missing approved PR update or reviewer")
		}
		if u.live.HeadSHA != old && u.live.HeadSHA != next {
			return gitops.ErrBranchChanged
		}
		samePatchOf, err := p.replayedWithoutReview(ctx, u, old, next)
		if err != nil {
			return err
		}
		base := u.task.UpdateBase
		if base == "" {
			base = u.plan.BaseSHA
		}
		if err := p.Mirrors.VerifyCandidate(ctx, u.pr.Repo, base, next); err != nil {
			return err
		}
		if u.live.BaseSHA != base {
			status, err := p.GitHub.Compare(ctx, u.tok, u.pr.Repo, base, u.pr.BaseBranch)
			if err != nil || status != "identical" && status != "ahead" {
				return errors.New("could not confirm the target branch still contains the reviewed base")
			}
		}
		err = p.Mirrors.UpdateWithLeaseChecked(ctx, u.pr.Repo, old, next, u.pr.Branch, u.tok.Value, func() error {
			if err := p.dismissOldApprovals(ctx, u); err != nil {
				return errDismissBeforePush
			}
			p.clearReadyLabel(ctx, u)
			return nil
		})
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		live, err := p.waitForHead(ctx, u, next)
		if err == nil && live.State != "closed" {
			marker := fmt.Sprintf("<!-- frosty-update %s %s -->", old, next)
			body := fmt.Sprintf("Frosty updated this PR from %s to %s. Please review the new head.\n\n%s", old, next, marker)
			err = p.commentOnce(ctx, u, marker, body)
		}
		// Catch approvals posted during the push even if polling or commenting failed.
		if dismissErr := p.dismissOldApprovals(ctx, u); dismissErr != nil {
			return errors.Join(err, dismissErr)
		}
		if err != nil || live.State == "closed" {
			return err
		}
		link := fmt.Sprintf("%s/tasks/%d", strings.TrimRight(p.DashboardURL, "/"), id)
		if err := p.postChecks(ctx, u.tok, u.task, u.plan, link, samePatchOf, true, nil); err != nil {
			return err
		}
		u.pr.HeadSHA, u.pr.Draft = next, live.Draft
		return p.Store.CompleteUpdate(ctx, u.pr, old)
	})
}

// replayedWithoutReview returns old when this update publishes the round's
// same-patch replay of old that the updater did not review (ADR-0026), and ""
// for any other update.
func (p *Publisher) replayedWithoutReview(ctx context.Context, u updateTarget, old, next string) (string, error) {
	steps, err := p.Store.Steps(ctx, u.task.ID)
	if err != nil {
		return "", err
	}
	var rec store.Replay
	step := proof.FindStep(steps, u.task.Round, "replay")
	if json.Unmarshal([]byte(step.Outcome), &rec) != nil || rec.Old != old || rec.Commit != next || !proof.SkipsReplayReview(u.plan, rec) {
		return "", nil
	}
	return old, nil
}

// clearReadyLabel takes ready-for-human off before Frosty pushes a new head,
// so core's triage workflow has no label to revoke with a comment on the
// push. A failure does not stop the update: the labeler removes the label on
// its next pass, and triage removes it on the push.
func (p *Publisher) clearReadyLabel(ctx context.Context, u updateTarget) {
	if err := p.GitHub.RemoveLabel(ctx, u.tok, u.pr.Repo, u.pr.Number, github.ReadyLabel); err != nil {
		if p.Log != nil {
			p.Log.Warn("could not remove ready-for-human before updating the PR", "repo", u.pr.Repo, "number", u.pr.Number)
		}
		return
	}
	if err := p.Store.SetReadyLabel(ctx, u.pr.TaskID, false); err != nil && p.Log != nil {
		p.Log.Warn("could not record the ready-for-human removal", "task", u.pr.TaskID)
	}
}

func (p *Publisher) dismissOldApprovals(ctx context.Context, u updateTarget) error {
	reviews, err := p.GitHub.ReviewHistory(ctx, u.tok, u.pr.Repo, u.pr.Number)
	if err != nil {
		return errors.New("could not check approvals of the previous head")
	}
	for _, r := range reviews {
		if r.CommitID == u.pr.HeadSHA && r.State == "APPROVED" && strings.EqualFold(r.Login, p.UserLogin) {
			if err := p.GitHub.DismissReview(ctx, u.tok, u.pr.Repo, u.pr.Number, r.ID); err != nil {
				return errors.New("could not dismiss approval of the previous head")
			}
		}
	}
	return nil
}

func (p *Publisher) waitForHead(ctx context.Context, u updateTarget, next string) (github.Pull, error) {
	for _, delay := range []time.Duration{0, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second} {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return github.Pull{}, ctx.Err()
			case <-time.After(delay):
			}
		}
		live, err := p.readUpdatePull(ctx, u.tok, u.pr)
		if err != nil || live.State == "closed" || live.HeadSHA == next {
			return live, err
		}
		if live.HeadSHA != u.pr.HeadSHA {
			return github.Pull{}, gitops.ErrBranchChanged
		}
	}
	return github.Pull{}, errors.New("GitHub has not reported the updated PR head")
}

func (p *Publisher) commentOnce(ctx context.Context, u updateTarget, marker, body string) error {
	comments, err := p.GitHub.ListAppComments(ctx, u.tok, u.pr.Repo, u.pr.Number)
	if err != nil {
		return errors.New("could not check existing PR comments")
	}
	for _, comment := range comments {
		if strings.Contains(comment, marker) {
			return nil
		}
	}
	if err := p.GitHub.CreateComment(ctx, u.tok, u.pr.Repo, u.pr.Number, body); err != nil {
		return errors.New("could not confirm PR comment")
	}
	return nil
}

func (p *Publisher) CloseIncluded(ctx context.Context, id int64, head, baseSHA string) error {
	return p.withUpdatingPR(ctx, id, head, func(u updateTarget) error {
		if u.live.HeadSHA != head {
			return gitops.ErrBranchChanged
		}
		if baseSHA == "" || u.live.BaseSHA == "" {
			return errors.New("missing base before closing already included PR")
		}
		if u.live.BaseSHA != baseSHA {
			contains, err := p.GitHub.ContainsBase(ctx, u.tok, u.pr.Repo, baseSHA, u.live.BaseSHA)
			if err != nil {
				return errors.New("could not verify inclusion on the current base")
			}
			if !contains {
				return p.Store.RepreviewIncluded(ctx, u.pr)
			}
		}
		body := fmt.Sprintf("Already included in %s at %s", u.pr.BaseBranch, baseSHA)
		if err := p.commentOnce(ctx, u, body, body); err != nil {
			return err
		}
		if err := p.GitHub.ClosePull(ctx, u.tok, u.pr.Repo, u.pr.Number); err != nil {
			return errors.New("could not confirm closing already included PR")
		}
		return p.Store.ApplyPRNotice(ctx, u.pr.Repo, u.pr.Number, "closed", head, false)
	})
}
