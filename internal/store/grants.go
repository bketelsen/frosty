package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Reasons a task stops with no attempts left. Only these can be given one
// more attempt: a reviewer's needs_scope verdict is not a budget problem.
// A failed implementation run used every attempt it had; the owner can give
// it another try (ADR-0022).
const (
	AttemptsExhausted    = "Implementation attempts exhausted"
	CorrectionsExhausted = "No correction attempts remaining"
	VerificationFailed   = "Implementation verification failed"
	// HostFailure: the run's checks failed on a known host problem after
	// Frosty had already given back MaxHostRefunds attempts to the task.
	HostFailure = "Implementation verification failed on a host problem"
)

// MaxGranted caps the extra attempts one task can be given.
const MaxGranted = 10

// MaxHostRefunds caps the attempts Frosty itself gives back to one task for
// checks that failed on a known host problem (ADR-0022). Check output is
// written by model-run commands, so the refund must stay bounded.
const MaxHostRefunds = 2

var errNoRefund = errors.New("no host refund left")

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
		switch t.Error {
		case "", AttemptsExhausted, CorrectionsExhausted, VerificationFailed, HostFailure:
			return true
		}
	}
	return false
}

// retireFailedImplementation clears the outcome of the round's failed
// implementation run, so the runner starts a new try for the round. Its
// attempts stay spent.
func retireFailedImplementation(ctx context.Context, tx *sql.Tx, id int64, round int) error {
	return changed(tx.ExecContext(ctx, `UPDATE steps SET outcome='' WHERE id=(
 SELECT id FROM steps WHERE task_id=? AND round=? AND name='implement' AND status='failed' AND finished_at<>'' AND outcome<>'' ORDER BY id DESC LIMIT 1)`, id, round))
}

func insertGrants(ctx context.Context, tx *sql.Tx, id int64, round, n int, outcome string) error {
	var try int
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(try),0) FROM steps WHERE task_id=? AND round=? AND name='grant'`, id, round).Scan(&try); err != nil {
		return err
	}
	now := stamp(time.Now())
	for i := 1; i <= n; i++ {
		if _, err := tx.ExecContext(ctx, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 VALUES(?,'grant',?,?,'','','','succeeded',1,?,?,?)`, id, round, try+i, now, now, outcome); err != nil {
			return err
		}
	}
	return nil
}

// RefundHostAttempts gives back up to n attempts that a known host problem
// used in the round's failed implementation run, within MaxHostRefunds and
// MaxGranted, as grant steps marked as Frosty's. It retires that run so the
// round starts a new try. The task keeps its status: the worker that called
// it rebuilds from history. It returns how many attempts it gave back.
func (s *Store) RefundHostAttempts(ctx context.Context, id int64, round, n int, reason string) (int, error) {
	outcome, err := json.Marshal(map[string]any{"granted": 1, "by": "frosty", "reason": reason})
	if err != nil {
		return 0, err
	}
	given := 0
	err = s.deliveryWrite(ctx, "refunded host attempts", func(tx *sql.Tx) (string, error) {
		t, err := one(tx.QueryRowContext(ctx, "SELECT "+taskCols+" FROM tasks WHERE id=?", id), scanTask)
		if err != nil {
			return "", err
		}
		if t.Status != "running" && t.Status != "updating" {
			return "", ErrNotFound
		}
		var used int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM steps WHERE task_id=? AND name='grant' AND json_extract(outcome,'$.by')='frosty'`, id).Scan(&used); err != nil {
			return "", err
		}
		given = min(n, MaxHostRefunds-used, MaxGranted-t.Granted)
		if given <= 0 {
			return "", errNoRefund
		}
		if err = retireFailedImplementation(ctx, tx, id, round); err != nil {
			return "", err
		}
		if err = insertGrants(ctx, tx, id, round, given, string(outcome)); err != nil {
			return "", err
		}
		return fmt.Sprint(id), changed(tx.ExecContext(ctx, `UPDATE tasks SET granted=granted+?,updated_at=? WHERE id=? AND status=? AND granted=?`,
			given, stamp(time.Now()), id, t.Status, t.Granted))
	})
	if errors.Is(err, errNoRefund) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return given, nil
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
		// A failed run has no review, so the attempt is for its own round.
		if t.Error == VerificationFailed || t.Error == HostFailure {
			if err = retireFailedImplementation(ctx, tx, id, round); err != nil {
				return "", err
			}
		}
		if err = insertGrants(ctx, tx, id, round, 1, `{"granted":1}`); err != nil {
			return "", err
		}
		now := stamp(time.Now())
		next := "queued"
		if replayed {
			next = "updating"
		}
		return fmt.Sprint(id), changed(tx.ExecContext(ctx, `UPDATE tasks SET granted=granted+1,status=?,error='',finished_at='',updated_at=?
 WHERE id=? AND status=? AND attempts_used=? AND round=? AND granted=?`, next, now, id, t.Status, t.AttemptsUsed, t.Round, t.Granted))
	})
}
