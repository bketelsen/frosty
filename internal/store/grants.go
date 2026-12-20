package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Reasons a task stops with no attempts left. Only these can be given one
// more attempt: a reviewer's needs_scope verdict and a failed implementation
// run are not budget problems.
const (
	AttemptsExhausted    = "Implementation attempts exhausted"
	CorrectionsExhausted = "No correction attempts remaining"
)

// MaxGranted caps the extra attempts one task can be given.
const MaxGranted = 10

// Allowed is the number of implementation attempts the task may use: the
// approved budget plus any attempts the owner granted.
func (t Task) Allowed() int { return t.Budget + t.Granted }

// CanGrantAttempt reports whether the owner may give the task one more
// attempt: it stopped only because it had no attempts left.
func CanGrantAttempt(t Task) bool {
	if t.External || t.Granted >= MaxGranted || t.AttemptsUsed < t.Allowed() || t.Verdict == "needs_scope" {
		return false
	}
	switch t.Status {
	case "budget_exhausted", "needs_scope":
		return t.Error == "" || t.Error == AttemptsExhausted || t.Error == CorrectionsExhausted
	}
	return false
}

// GrantBinding names the stopped state the owner saw, so a passkey assertion
// can't grant an attempt to a task that has moved on since.
func GrantBinding(t Task) string {
	return fmt.Sprintf("%s:%d:%d/%d", t.Status, t.Round, t.AttemptsUsed, t.Allowed())
}

// GrantAttempt gives a stopped task one more attempt and puts it back to
// work, as Retry does: updating if it has a replay, otherwise queued. The
// grant step records the round in which the attempt becomes available: the
// next round if this one already has a review, otherwise this round (an
// update's replay round, or a round whose tries were all retired).
func (s *Store) GrantAttempt(ctx context.Context, id int64, binding string) error {
	return s.deliveryWrite(ctx, "granted attempt", func(tx *sql.Tx) (string, error) {
		t, err := one(tx.QueryRowContext(ctx, "SELECT "+taskCols+" FROM tasks WHERE id=?", id), scanTask)
		if err != nil {
			return "", err
		}
		if !CanGrantAttempt(t) || GrantBinding(t) != binding {
			return "", ErrNotFound
		}
		// A replay review doesn't count: an update's corrections run in the
		// replay's own round.
		round := t.Round
		var reviewed, replayed bool
		if err = tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM steps WHERE task_id=? AND round=? AND name='review' AND finished_at<>''),
 EXISTS(SELECT 1 FROM steps WHERE task_id=? AND name='replay')`, id, round, id).Scan(&reviewed, &replayed); err != nil {
			return "", err
		}
		if reviewed {
			round++
		}
		if round < 1 {
			round = 1
		}
		var try int
		if err = tx.QueryRowContext(ctx, `SELECT coalesce(max(try),0)+1 FROM steps WHERE task_id=? AND round=? AND name='grant'`, id, round).Scan(&try); err != nil {
			return "", err
		}
		now := stamp(time.Now())
		if _, err = tx.ExecContext(ctx, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 VALUES(?,'grant',?,?,'','','','succeeded',1,?,?,'{"granted":1}')`, id, round, try, now, now); err != nil {
			return "", err
		}
		next := "queued"
		if replayed {
			next = "updating"
		}
		return fmt.Sprint(id), changed(tx.ExecContext(ctx, `UPDATE tasks SET granted=granted+1,status=?,error='',finished_at='',updated_at=?
 WHERE id=? AND status=? AND attempts_used=? AND round=? AND granted=?`, next, now, id, t.Status, t.AttemptsUsed, t.Round, t.Granted))
	})
}
