// Package publish publishes reviewed commits as draft pull requests.
package publish

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/store"
)

type Publisher struct {
	active       sync.Map
	Store        *store.Store
	GitHub       *github.Client
	Mirrors      *gitops.Mirrors
	Helper       gitops.Helper
	SF           *stageflow.Client
	DashboardURL string
	UserLogin    string
	Log          *slog.Logger
}

var ErrPushRefused = errors.New("publish: GitHub refused the push")

func (p *Publisher) Publish(ctx context.Context, id int64) error {
	if _, busy := p.active.LoadOrStore(id, true); busy {
		return nil
	}
	defer p.active.Delete(id)
	t, err := p.Store.Task(ctx, id)
	if err != nil {
		return err
	}
	switch t.Status {
	case "reviewed":
		t.Status, t.Step, t.Error, t.FinishedAt = "publishing", "publish", "", nil
		if err = p.Store.UpdateTask(ctx, t); err != nil {
			return err
		}
	case "publishing":
	default:
		return nil
	}
	steps, err := p.Store.Steps(ctx, id)
	if err != nil {
		return err
	}
	step := store.Step{TaskID: id, Name: "publish", Round: t.Round, Status: "running"}
	for _, s := range steps {
		if s.Name == "publish" {
			step = s
		}
	}
	resume := step.ID != 0
	step.Status, step.FinishedAt = "running", nil
	step, err = p.Store.SaveStep(ctx, step)
	if err != nil {
		return err
	}
	pr, err := p.publish(ctx, t, steps, &step, resume)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		if err = p.Store.BeginCI(ctx, pr, step); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = errors.New("could not record published PR and start CI")
	}
	recordPublishFailure(&t, err)
	step.Status, step.Outcome, step.FinishedAt = "failed", t.Error, t.FinishedAt
	if _, saveErr := p.Store.SaveStep(ctx, step); saveErr != nil {
		return saveErr
	}
	if saveErr := p.Store.UpdateTask(ctx, t); saveErr != nil {
		return saveErr
	}
	return err
}

func recordPublishFailure(t *store.Task, err error) {
	now := time.Now().UTC()
	t.Status, t.Error, t.FinishedAt = "error", redact.Scrub(err.Error()), &now
	if errors.Is(err, ErrPushRefused) {
		t.Status = "publish_refused"
	}
}

func (p *Publisher) publish(ctx context.Context, t store.Task, steps []store.Step, step *store.Step, resume bool) (store.PR, error) {
	var zero store.PR
	checkpoint := func(outcome string) error {
		step.Outcome = outcome
		_, err := p.Store.SaveStep(ctx, *step)
		return err
	}
	plan, err := proof.StoredPlan(ctx, t)
	if err != nil {
		return zero, err
	}
	checkout, err := proof.PublicationEvidence(ctx, p.SF, t, plan, steps)
	if err != nil {
		return zero, err
	}
	if err = checkpoint("Evidence verified"); err != nil {
		return zero, err
	}
	// An imported candidate stays pinned across mirror pruning and restarts.
	if !resume || p.Mirrors.VerifyCandidate(ctx, t.Repo, plan.BaseSHA, t.Candidate) != nil {
		bundle, err := p.Helper.Bundle(ctx, checkout, plan.BaseSHA, t.Candidate)
		if err != nil {
			return zero, errors.New("could not bundle the reviewed candidate")
		}
		err = p.Mirrors.ImportBundle(ctx, t.Repo, bundle, t.Candidate)
		bundle.Close()
		if err != nil {
			return zero, errors.New("could not import the reviewed candidate")
		}
		if err = p.Mirrors.VerifyCandidate(ctx, t.Repo, plan.BaseSHA, t.Candidate); err != nil {
			return zero, err
		}
	}
	if err = checkpoint("Imported " + t.Candidate); err != nil {
		return zero, err
	}
	tok, err := p.GitHub.RepoToken(ctx, t.Repo, github.PublishPermissions)
	if err != nil {
		return zero, errors.New("could not obtain GitHub publish credential")
	}
	branch := "frosty/" + t.PlanDigest[:16]
	push, err := p.Mirrors.Push(ctx, t.Repo, t.Candidate, branch, tok.Value)
	if err != nil {
		if push.Workflow != "" {
			return zero, fmt.Errorf("%w: %s requires workflows permission", ErrPushRefused, redact.Scrub(push.Workflow))
		}
		return zero, err
	}
	if err = checkpoint("Verified remote branch " + branch); err != nil {
		return zero, err
	}
	link := fmt.Sprintf("%s/tasks/%d", strings.TrimRight(p.DashboardURL, "/"), t.ID)
	owner, _, _ := strings.Cut(t.Repo, "/")
	pull, found, err := p.GitHub.FindOpenPull(ctx, tok, t.Repo, owner, branch)
	if err != nil {
		return zero, errors.New("could not look up the draft PR")
	}
	if !found {
		title := t.Title
		if title == "" {
			title = "Frosty: " + t.Name
		}
		pull, err = p.GitHub.CreatePull(ctx, tok, t.Repo, github.NewPull{Title: title, Body: body(t, plan, link), Base: plan.BaseBranch, Head: branch})
		if err != nil {
			return zero, publishError("could not create the draft PR", err)
		}
	}
	if pull.Number < 1 || pull.State != "open" || !pull.Draft || pull.HeadSHA != t.Candidate || pull.HeadRef != branch || pull.BaseRef != plan.BaseBranch ||
		pull.HeadRepo != t.Repo || pull.BaseRepo != t.Repo || pull.URL == "" || strings.Contains(pull.URL, tok.Value) || redact.Scrub(pull.URL) != pull.URL {
		return zero, errors.New("draft PR does not match the reviewed candidate and target")
	}
	if tracked, ok, err := p.Store.PRByNumber(ctx, t.Repo, pull.Number); err != nil {
		return zero, err
	} else if ok && tracked.TaskID != t.ID {
		return zero, errors.New("draft PR already belongs to another Frosty task")
	}
	if err = checkpoint(fmt.Sprintf("Confirmed draft PR #%d", pull.Number)); err != nil {
		return zero, err
	}
	if err := p.postChecks(ctx, tok, t, plan, link, "", resume || found, checkpoint); err != nil {
		return zero, err
	}
	return store.PR{TaskID: t.ID, Repo: t.Repo, Number: pull.Number, URL: pull.URL, Branch: branch, HeadSHA: t.Candidate, BaseBranch: plan.BaseBranch, State: "open", Draft: true, CIState: "pending"}, nil
}

func (p *Publisher) postChecks(ctx context.Context, tok github.Token, t store.Task, plan proof.Plan, link, samePatchOf string, reconcile bool, checkpoint func(string) error) error {
	// A previously dispatched POST may have succeeded even if its reply was lost.
	posted := map[string]bool{}
	if reconcile {
		app, _, err := p.GitHub.InstallationForRepo(ctx, t.Repo)
		if err != nil {
			return errors.New("could not identify the publishing app")
		}
		runs, err := p.GitHub.CheckRuns(ctx, tok, t.Repo, t.Candidate)
		if err != nil {
			return errors.New("could not reconcile published checks")
		}
		for _, r := range runs {
			if r.FromApp(app) && r.DetailsURL == link && r.Status == "completed" && r.Conclusion == "success" {
				posted[r.Name] = true
			}
		}
	}
	for _, c := range checks(t, plan, link, samePatchOf) {
		if !posted[c.Name] {
			if err := p.GitHub.CreateCheckRun(ctx, tok, t.Repo, c); err != nil {
				return publishError("could not post "+c.Name, err)
			}
		}
		if checkpoint != nil {
			if err := checkpoint("Confirmed " + c.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

func publishError(action string, err error) error {
	var api *github.APIError
	if errors.As(err, &api) && api.Status == http.StatusUnprocessableEntity {
		message := action + " (422): " + redact.Scrub(api.Message)
		return fmt.Errorf("%.300s", message)
	}
	return errors.New(action)
}
