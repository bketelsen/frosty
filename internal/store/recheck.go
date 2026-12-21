package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// RecheckCI puts a ci_failed task back into ci for its current head so the
// CI watcher reads the checks GitHub reports now. It restarts the CI clock and
// drops any carried approval (ADR-0024).
func (s *Store) RecheckCI(ctx context.Context, taskID int64) error {
	return s.deliveryWrite(ctx, "rechecked CI", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status='ci',step='ci',error='',finished_at='',updated_at=? WHERE id=? AND status='ci_failed' AND external=0`, now, taskID)); err != nil {
			return "", err
		}
		if err := changed(tx.ExecContext(ctx, `UPDATE pull_requests SET ci_state='pending',ci_summary='',failures='[]',created_at=?,updated_at=? WHERE task_id=? AND state='open'`, now, now, taskID)); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 SELECT id,'ci',round,1,'','','','running',0,?,'','' FROM tasks WHERE id=?
 ON CONFLICT(task_id,round,name,try) DO UPDATE SET status='running',started_at=excluded.started_at,finished_at='',outcome=''`, now, taskID); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM carried_approvals WHERE task_id=?", taskID); err != nil {
			return "", err
		}
		return fmt.Sprint(taskID), nil
	})
}
