package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/publish"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/replay"
	"github.com/bketelsen/frosty/internal/store"
)

type Updater struct {
	Runner    *Runner
	Publisher *publish.Publisher
	Mirrors   *gitops.Mirrors
	Store     *store.Store
	Log       *slog.Logger
}

func (u *Updater) Refresh(ctx context.Context, taskID int64) error {
	if _, busy := u.Runner.active.LoadOrStore(taskID, true); busy {
		return nil
	}
	defer u.Runner.active.Delete(taskID)
	t, err := u.Store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if t.External {
		// A pull request Frosty did not create is never replayed (ADR-0019).
		return nil
	}
	switch t.Status {
	case "ci", "your_review", "approved", "ci_failed", "stale_base", "updating":
	default:
		return nil
	}
	pr, ok, err := u.Store.PRByTask(ctx, taskID)
	if err != nil || !ok || pr.State != "open" {
		return err
	}
	plan, err := StoredPlan(ctx, t)
	if err != nil {
		return err
	}
	if pr.Repo != t.Repo || pr.BaseBranch != plan.BaseBranch || pr.Branch != "frosty/"+t.PlanDigest[:16] {
		return errors.New("PR differs from the approved target")
	}
	if t.Status != "updating" {
		if t.Candidate != pr.HeadSHA || t.Verdict != "approve" {
			return errors.New("PR head differs from the reviewed candidate")
		}
		if err = u.Mirrors.Fetch(ctx, t.Repo); err != nil {
			return err
		}
		dir, err := u.Mirrors.Path(t.Repo)
		if err != nil {
			return err
		}
		base, err := u.Mirrors.BranchTip(ctx, t.Repo, pr.BaseBranch)
		if err != nil {
			return err
		}
		oldBase := t.UpdateBase
		if oldBase == "" {
			oldBase = plan.BaseSHA
		}
		result, err := replay.Preview(ctx, dir, oldBase, base, pr.HeadSHA)
		if errors.Is(err, replay.ErrBaseRewritten) {
			return u.Store.MarkBaseRewritten(ctx, pr, oldBase)
		}
		if err != nil {
			return err
		}
		if result.Kind == "current" {
			if t.Status == "stale_base" && t.Step == "replay" {
				return u.Store.ResumeIncludedCI(ctx, pr)
			}
			return nil
		}
		rec := store.Replay{Kind: result.Kind, Old: pr.HeadSHA, Base: base, Commit: result.Commit, Paths: result.Paths, SamePatch: result.SamePatch}
		if result.Kind == "needs_verification" {
			if err = u.Mirrors.PinCandidate(ctx, t.Repo, result.Commit); err != nil {
				return err
			}
		}
		if result.Kind == "conflict" {
			boundConflicts(&rec)
		}
		if err = u.Store.BeginUpdate(ctx, t.ID, rec); errors.Is(err, store.ErrNotFound) {
			return nil
		} else if err != nil {
			return err
		}
		t, err = u.Store.Task(ctx, t.ID)
		if err != nil || t.Status != "updating" {
			return err
		}
	}
	return u.Runner.runWorker(ctx, t, func(work context.Context) error {
		return u.resume(work, t, pr, plan)
	})
}

func (u *Updater) resume(ctx context.Context, t store.Task, pr store.PR, p Plan) error {
	steps, err := u.Store.Steps(ctx, t.ID)
	if err != nil {
		return err
	}
	var start store.Step
	for _, step := range steps {
		if step.Name == "replay" {
			start = step
		}
	}
	var rec store.Replay
	if start.FinishedAt == nil || json.Unmarshal([]byte(start.Outcome), &rec) != nil || rec.Old != pr.HeadSHA || !gitSHA.MatchString(rec.Base) || rec.Used < 0 || rec.Used > p.Budget+proof.GrantedBefore(steps, start.Round) {
		return proof.ErrEvidence
	}
	if rec.Kind == "already_included" {
		return u.Publisher.CloseIncluded(ctx, t.ID, rec.Old, rec.Base)
	}
	if rec.Base != t.UpdateBase {
		return proof.ErrEvidence
	}
	p.BaseSHA = rec.Base
	p.PipelinesDigest, err = pipelines.ReplayDigest(p.Params(p.Budget))
	if err != nil {
		return err
	}
	// Attempts granted for the replay's round become available to its first
	// correction (ADR-0020): rounds adds them when the round starts. A replay
	// review keeps the count as it was when the replay was recorded, so one
	// that ran before the grant still matches its evidence.
	budget := p.Budget + proof.GrantedBefore(steps, start.Round)
	remaining := budget - rec.Used
	granted := proof.Granted(steps, start.Round)
	update := map[string]any{
		"mode":                  "update-pr",
		"original_approval":     t.PlanDigest,
		"original_candidate":    rec.Old,
		"replay_candidate":      rec.Commit,
		"remaining_corrections": remaining,
	}
	from, feedback := rec.Commit, rec.Feedback
	switch rec.Kind {
	case "needs_verification":
		if err = u.Mirrors.VerifyCandidate(ctx, t.Repo, rec.Base, rec.Commit); err != nil {
			return err
		}
		if proof.SkipsReplayReview(p, rec) {
			// The patch is the one already reviewed and approved; GitHub CI
			// judges the new head before any merge (ADR-0026).
			t.Candidate = rec.Commit
			return u.update(ctx, t, rec.Old)
		}
		extra := maps.Clone(update)
		extra["candidate"] = rec.Commit
		if p.Pipelines >= 1 && rec.SamePatch {
			extra["same_patch"] = true
		}
		_, decision, err := u.Runner.stage(ctx, &t, p, steps, start.Round, "replay_review", "", rec.Commit, remaining, extra)
		if err != nil {
			return err
		}
		if decision.Reviewed != rec.Commit {
			return proof.ErrEvidence
		}
		t.Verdict, t.Summary, t.PRSummary = decision.Verdict, decision.Summary, decision.PRSummary
		switch decision.Verdict {
		case "approve":
			if decision.Acceptance != "passed" {
				return proof.ErrEvidence
			}
			t.Candidate = rec.Commit
			return u.update(ctx, t, rec.Old)
		case "needs_scope":
			return u.Runner.finish(ctx, &t, "needs_scope", "")
		case "changes_requested":
			feedback = decision.Summary
		default:
			return proof.ErrEvidence
		}
	case "conflict":
		// Reapply the limits to replays saved by earlier versions.
		boundConflicts(&rec)
		from, feedback = rec.Base, rec.Feedback
		update["conflict_paths"] = rec.Paths
		update["conflict_paths_omitted"] = rec.PathsOmitted
	case "send_back":
		if rec.Delegated {
			// The owner's agent wrote this, not the owner (ADR-0032). It
			// reaches the stages under its own name so their prompts can treat
			// it as untrusted and in scope only.
			update["delegated_feedback"] = rec.Feedback
		} else {
			update["owner_feedback"] = rec.Feedback
		}
		if from != rec.Old {
			return proof.ErrEvidence
		}
		if err = u.Mirrors.Fetch(ctx, t.Repo); err != nil {
			return err
		}
	default:
		return proof.ErrEvidence
	}
	t.Feedback = feedback
	// A conflict comes from the base moving, not from the task. A version 1
	// plan corrects it with its own allowance first (ADR-0021).
	free := 0
	if rec.Kind == "conflict" && p.Pipelines >= 1 {
		free = proof.ConflictAllowance
	}
	update["remaining_corrections"] = remaining + granted + free
	if remaining+granted+free == 0 {
		return u.Runner.finish(ctx, &t, "needs_scope", store.CorrectionsExhausted)
	}
	if err = u.Runner.rounds(ctx, &t, p, steps, start.Round, budget+free, remaining+free, free, from, feedback, update); err != nil || t.Status != "updating" {
		return err
	}
	if t.Verdict != "approve" || t.Candidate == rec.Old {
		return errors.New("correction did not produce a new approved head")
	}
	// The reviewed checkout is stage-owned. Import only the reviewed object
	// through the helper and require exactly the chosen base as its parent.
	if u.Mirrors.VerifyCandidate(ctx, t.Repo, p.BaseSHA, t.Candidate) != nil {
		steps, err = u.Store.Steps(ctx, t.ID)
		if err != nil {
			return err
		}
		review := proof.FindStep(steps, t.Round, "review")
		bundle, err := u.Runner.Helper.Bundle(ctx, review.Checkout, p.BaseSHA, t.Candidate)
		if err != nil {
			return errors.New("could not bundle the reviewed correction")
		}
		err = u.Mirrors.ImportBundle(ctx, t.Repo, bundle, t.Candidate)
		bundle.Close()
		if err != nil {
			return errors.New("could not import the reviewed correction")
		}
		if err = u.Mirrors.VerifyCandidate(ctx, t.Repo, p.BaseSHA, t.Candidate); err != nil {
			return err
		}
	}
	return u.update(ctx, t, rec.Old)
}

func (u *Updater) update(ctx context.Context, t store.Task, old string) error {
	t.Step = "publish"
	if err := u.Store.UpdateTask(ctx, t); err != nil {
		return err
	}
	return u.Publisher.Update(ctx, t.ID, old, t.Candidate)
}

// Bound the encoded JSON array, including escaping, separators and brackets.
// Never split a filename or interpolate it into instructions.
func boundConflicts(rec *store.Replay) {
	const maxPaths = 200
	const maxBytes = 16 << 10
	paths := make([]string, 0, min(maxPaths, len(rec.Paths)))
	size := 2
	for _, path := range rec.Paths {
		if len(paths) == maxPaths {
			break
		}
		path = redact.Scrub(path)
		encoded, _ := json.Marshal(path)
		if len(paths) > 0 {
			size++
		}
		size += len(encoded)
		if size > maxBytes {
			break
		}
		paths = append(paths, path)
	}
	rec.PathsOmitted += len(rec.Paths) - len(paths)
	rec.Paths = paths
	rec.Feedback = "The replay conflicted; see conflict_paths."
}
