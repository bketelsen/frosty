package publish

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/store"
)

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
	if errors.Is(err, gitops.ErrBranchChanged) {
		now := time.Now().UTC()
		t.Status, t.Error, t.FinishedAt = "error", store.BranchChanged, &now
		if saveErr := p.Store.UpdateTask(ctx, t); saveErr != nil {
			return saveErr
		}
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
		if old == next || u.task.Candidate != next || u.task.Verdict != "approve" || u.task.AttemptsUsed > u.task.Budget || p.UserLogin == "" {
			return errors.New("missing approved PR update or reviewer")
		}
		if u.live.HeadSHA != old && u.live.HeadSHA != next {
			return gitops.ErrBranchChanged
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
		if err := p.Mirrors.UpdateWithLease(ctx, u.pr.Repo, old, next, u.pr.Branch, u.tok.Value); err != nil {
			return err
		}
		live, err := p.waitForHead(ctx, u, next)
		if err != nil || live.State == "closed" {
			return err
		}
		marker := fmt.Sprintf("<!-- frosty-update %s %s -->", old, next)
		body := fmt.Sprintf("Frosty updated this PR from %s to %s. Please review the new head.\n\n%s", old, next, marker)
		if err := p.commentOnce(ctx, u, marker, body); err != nil {
			return err
		}
		reviews, err := p.GitHub.ReviewHistory(ctx, u.tok, u.pr.Repo, u.pr.Number)
		if err != nil {
			return errors.New("could not check approvals of the previous head")
		}
		for _, r := range reviews {
			if r.CommitID == old && r.State == "APPROVED" && strings.EqualFold(r.Login, p.UserLogin) {
				if err := p.GitHub.DismissReview(ctx, u.tok, u.pr.Repo, u.pr.Number, r.ID); err != nil {
					return errors.New("could not dismiss approval of the previous head")
				}
			}
		}
		link := fmt.Sprintf("%s/tasks/%d", strings.TrimRight(p.DashboardURL, "/"), id)
		if err := p.postChecks(ctx, u.tok, u.task, u.plan, link, true, nil); err != nil {
			return err
		}
		u.pr.HeadSHA, u.pr.Draft = next, live.Draft
		return p.Store.CompleteUpdate(ctx, u.pr, old)
	})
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
	comments, err := p.GitHub.ListComments(ctx, u.tok, u.pr.Repo, u.pr.Number)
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
		if baseSHA == "" || u.live.BaseSHA != baseSHA {
			return errors.New("base changed before closing already included PR")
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
