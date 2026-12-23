package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

const BranchChanged = "PR branch changed outside Frosty"

// Replay records the immutable starting point of one update. Running stages
// can overwrite the task's candidate, feedback and attempt count.
type Replay struct {
	Kind, Old, Base, Commit, Feedback string
	Paths                             []string
	PathsOmitted                      int `json:",omitempty"`
	Used                              int
	// SamePatch says a clean replay's patch equals the reviewed one
	// (equal git patch-id), so its review need not judge the code again.
	SamePatch bool `json:",omitempty"`
	// Delegated marks a send_back written by the owner's delegated agent, not
	// by the owner (ADR-0032). The stages receive it as untrusted input.
	Delegated bool `json:",omitempty"`
}

func (s *Store) SendBack(ctx context.Context, id int64, head, comments string) error {
	return s.BeginUpdate(ctx, id, Replay{Kind: "send_back", Old: head, Commit: head, Feedback: comments})
}

// LockPRDecision serializes the GitHub approval POST through its local
// decision with the start of an update. Otherwise an old-head approval
// could arrive after the publisher has already dismissed prior reviews.
func (s *Store) LockPRDecision() func() {
	s.prDecision.Lock()
	return s.prDecision.Unlock
}

// BeginUpdate competes with RecordPRDecision in the same transaction as the
// head check. A merge wait and an update can never own the same PR.
func (s *Store) BeginUpdate(ctx context.Context, id int64, r Replay) error {
	unlock := s.LockPRDecision()
	defer unlock()
	_, err := s.beginUpdate(ctx, id, r, nil)
	return err
}

// beginUpdate runs BeginUpdate's transaction with the PR decision lock held.
// A non-nil delegated restricts a send-back to a task still in your_review or
// ci_failed and runs in the same transaction after the transition, so the
// audit row and the round are accepted together or not at all (ADR-0032).
// It returns the status the task has afterwards.
func (s *Store) beginUpdate(ctx context.Context, id int64, r Replay, delegated func(tx *sql.Tx, now string) error) (status string, err error) {
	restricted := 0
	if delegated != nil {
		restricted = 1
	}
	err = s.deliveryWrite(ctx, "started update", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		var round int
		var prior string
		if err := tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", id).Scan(&prior); err == sql.ErrNoRows {
			return "", ErrNotFound
		} else if err != nil {
			return "", err
		}
		// An inclusion preview does not rebuild the head. Keep its real parent
		// for the next preview if the inclusion disappears before close.
		base := r.Base
		if r.Kind == "already_included" {
			base = ""
		}
		err := tx.QueryRowContext(ctx, `UPDATE tasks SET
 status=CASE WHEN ?='send_back' AND attempts_used>=budget+granted THEN 'needs_scope' ELSE 'updating' END,
 step='replay',round=round+1,feedback=?,error='',updated_at=?,
 finished_at=CASE WHEN ?='send_back' AND attempts_used>=budget+granted THEN ? ELSE '' END,
 update_base=coalesce(nullif(?,''),nullif(update_base,''),json_extract(plan_json,'$.base_sha'),'')
 WHERE id=? AND (status IN ('your_review','approved','ci_failed') OR (?<>'send_back' AND status IN ('ci','stale_base')))
 AND candidate=? AND (?=0 OR status IN ('your_review','ci_failed')) AND EXISTS (SELECT 1 FROM pull_requests WHERE task_id=tasks.id AND repo=tasks.repo AND state='open' AND head_sha=?)
 RETURNING round,attempts_used,update_base,status`, r.Kind, r.Feedback, now, r.Kind, now, base, id, r.Kind, r.Old, restricted, r.Old).Scan(&round, &r.Used, &base, &status)
		if err == sql.ErrNoRows {
			return "", ErrNotFound
		}
		if err != nil {
			return "", err
		}
		// A carried approval survives only a clean same-patch replay of the
		// head it covered (ADR-0024), or of the replay it already follows while
		// CI on that replay is running or has passed (ADR-0026). Every other
		// update, including one after CI failed on the replay, drops it.
		if r.Kind == "needs_verification" && r.SamePatch && r.Commit != "" {
			chained := ""
			if prior == "ci" || prior == "your_review" {
				chained = r.Old
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM carried_approvals WHERE task_id=? AND head<>? AND NOT (?<>'' AND replay_commit=?)", id, r.Old, chained, chained); err != nil {
				return "", err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE carried_approvals SET replay_commit=? WHERE task_id=?", r.Commit, id); err != nil {
				return "", err
			}
		} else if _, err = tx.ExecContext(ctx, "DELETE FROM carried_approvals WHERE task_id=?", id); err != nil {
			return "", err
		}
		if r.Kind != "already_included" {
			r.Base = base
		}
		data, err := json.Marshal(r)
		if err != nil {
			return "", err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE steps SET status='superseded',finished_at=? WHERE task_id=? AND name='ci' AND finished_at=''`, now, id); err != nil {
			return "", err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 VALUES(?,'replay',?,1,'','','','succeeded',0,?,?,?)`, id, round, now, now, string(data))
		if err == nil && delegated != nil {
			err = delegated(tx, now)
		}
		return fmt.Sprint(id), err
	})
	return status, err
}

// CompleteUpdate publishes the new binding and restarts the CI clock together.
// The clock used by PendingCI and Watcher.Check is the head's creation time.
func (s *Store) CompleteUpdate(ctx context.Context, p PR, old string) error {
	return s.startUpdatedCI(ctx, p, old, "updating")
}

// ResumeIncludedCI restarts checks on the unchanged head when the
// replacement branch has returned to the original build base.
func (s *Store) ResumeIncludedCI(ctx context.Context, p PR) error {
	return s.startUpdatedCI(ctx, p, p.HeadSHA, "stale_base")
}

func (s *Store) startUpdatedCI(ctx context.Context, p PR, old, from string) error {
	return s.deliveryWrite(ctx, "updated PR", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status='ci',step='ci',error='',finished_at='',updated_at=? WHERE id=? AND status=? AND (status='updating' OR step='replay') AND candidate=?`, now, p.TaskID, from, p.HeadSHA)); err != nil {
			return "", err
		}
		if err := changed(tx.ExecContext(ctx, `UPDATE pull_requests SET head_sha=?,draft=?,ci_state='pending',ci_summary='',failures='[]',created_at=?,updated_at=?
 WHERE task_id=? AND repo=? AND number=? AND state='open' AND head_sha=?`, p.HeadSHA, p.Draft, now, now, p.TaskID, p.Repo, p.Number, old)); err != nil {
			return "", err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 SELECT id,'ci',round,1,'','','','running',0,?,'','' FROM tasks WHERE id=?`, now, p.TaskID)
		return fmt.Sprint(p.TaskID), err
	})
}

// BuiltBase returns the parent used to build the tracked head, including
// subsequent replays that superseded the original plan's base.
func (t Task) BuiltBase() string {
	if t.UpdateBase != "" {
		return t.UpdateBase
	}
	var plan struct {
		BaseSHA string `json:"base_sha"`
	}
	if json.Unmarshal([]byte(t.PlanJSON), &plan) != nil {
		return ""
	}
	return plan.BaseSHA
}

// MarkBaseRewritten invalidates only the observed open head. A concurrent
// update, close or authorized merge owns its own transition.
func (s *Store) MarkBaseRewritten(ctx context.Context, pr PR, base string) error {
	reason := fmt.Sprintf("base branch %s was rewritten; this PR was built on %.7s", pr.BaseBranch, base)
	err := s.deliveryWrite(ctx, "base rewritten for task", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status='stale_base',error=?,updated_at=?,finished_at=?
 WHERE id=? AND status IN ('your_review','approved','ci','ci_failed')
 AND EXISTS (SELECT 1 FROM pull_requests WHERE task_id=tasks.id AND state='open' AND head_sha=? AND base_branch=?)`, reason, now, now, pr.TaskID, pr.HeadSHA, pr.BaseBranch)); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM carried_approvals WHERE task_id=?", pr.TaskID); err != nil {
			return "", err
		}
		_, err := tx.ExecContext(ctx, `UPDATE steps SET status='failed',outcome=?,finished_at=? WHERE task_id=? AND name='ci' AND finished_at=''`, reason, now, pr.TaskID)
		return fmt.Sprint(pr.TaskID), err
	})
	if err == ErrNotFound {
		// A task already in stale_base, as after a base change that saved a
		// carry, misses the guard above. A rewritten base still never carries
		// an approval (ADR-0024).
		_, err = s.db.ExecContext(ctx, "DELETE FROM carried_approvals WHERE task_id=?", pr.TaskID)
	}
	return err
}

// RepreviewIncluded returns the still-open head to the scheduler's stale-base queue.
func (s *Store) RepreviewIncluded(ctx context.Context, p PR) error {
	return s.deliveryWrite(ctx, "rechecking inclusion for task", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		return fmt.Sprint(p.TaskID), changed(tx.ExecContext(ctx, `UPDATE tasks SET status='stale_base',error='Base changed before close; checking again',updated_at=?,finished_at=?
 WHERE id=? AND status='updating' AND EXISTS(SELECT 1 FROM pull_requests WHERE task_id=tasks.id AND state='open' AND head_sha=?)`, now, now, p.TaskID, p.HeadSHA))
	})
}
