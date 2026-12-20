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
	Used                              int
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
	return s.deliveryWrite(ctx, "started update", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		var round int
		err := tx.QueryRowContext(ctx, `UPDATE tasks SET
 status=CASE WHEN ?='send_back' AND attempts_used>=budget THEN 'needs_scope' ELSE 'updating' END,
 step='replay',round=round+1,feedback=?,error='',updated_at=?,
 finished_at=CASE WHEN ?='send_back' AND attempts_used>=budget THEN ? ELSE '' END,
 update_base=coalesce(nullif(?,''),nullif(update_base,''),json_extract(plan_json,'$.base_sha'),'')
 WHERE id=? AND (status IN ('your_review','approved','ci_failed') OR (?<>'send_back' AND status IN ('ci','stale_base')))
 AND candidate=? AND EXISTS (SELECT 1 FROM pull_requests WHERE task_id=tasks.id AND repo=tasks.repo AND state='open' AND head_sha=?)
 RETURNING round,attempts_used,update_base`, r.Kind, r.Feedback, now, r.Kind, now, r.Base, id, r.Kind, r.Old, r.Old).Scan(&round, &r.Used, &r.Base)
		if err == sql.ErrNoRows {
			return "", ErrNotFound
		}
		if err != nil {
			return "", err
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
		return fmt.Sprint(id), err
	})
}

// CompleteUpdate publishes the new binding and restarts the CI clock together.
// The clock used by PendingCI and Watcher.Check is the head's creation time.
func (s *Store) CompleteUpdate(ctx context.Context, p PR, old string) error {
	return s.deliveryWrite(ctx, "updated PR", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status='ci',step='ci',error='',finished_at='',updated_at=? WHERE id=? AND status='updating' AND candidate=?`, now, p.TaskID, p.HeadSHA)); err != nil {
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
