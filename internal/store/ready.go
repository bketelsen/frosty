package store

import (
	"context"
	"database/sql"
	"fmt"
)

// ReadyLabel is one open Frosty PR to reconcile. Want is local eligibility,
// not proof that the current checks are green.
type ReadyLabel struct {
	TaskID                    int64
	Number                    int
	Repo, HeadSHA, BaseBranch string
	Want, Merging             bool
	Claim                     ReadyLabelClaim
}

// ReadyLabelClaim is stored in the existing integer ready_label column. An
// issued claim suppresses another add in this period, even if the label is
// absent. An unconfirmed add must be withdrawn, not trusted for any head.
type ReadyLabelClaim int

const (
	ReadyLabelUnclaimed ReadyLabelClaim = iota
	ReadyLabelIssued
	ReadyLabelUnconfirmed
)

// readyWanted is true when every gate has passed at the PR head: the
// independent review approved it and CI passed on it (your_review), the owner
// approved it, or the owner's merge is in progress (which resets ci_state).
const readyWanted = `(t.status IN ('your_review','approved') AND p.ci_state='passed') OR t.status='merging'`

const readyLabelRows = `SELECT p.task_id,p.number,p.repo,p.head_sha,p.base_branch,(` + readyWanted + `),t.status='merging',p.ready_label
 FROM pull_requests p JOIN tasks t ON t.id=p.task_id
 WHERE p.state='open' AND t.external=0 AND p.ready_label IN (0,1,2)`

func scanReadyLabel(row scanner) (ReadyLabel, error) {
	var l ReadyLabel
	err := row.Scan(&l.TaskID, &l.Number, &l.Repo, &l.HeadSHA, &l.BaseBranch, &l.Want, &l.Merging, &l.Claim)
	return l, err
}

// ReadyLabelWork lists eligible PRs and those with an outstanding add claim.
// Closed and merged PRs keep whatever label they have.
func (s *Store) ReadyLabelWork(ctx context.Context) ([]ReadyLabel, error) {
	return collect(ctx, s, scanReadyLabel, readyLabelRows+` AND ((`+readyWanted+`) OR p.ready_label) ORDER BY p.task_id`)
}

// ReadyLabelCurrent checks that local state still permits the action. Reads
// of GitHub and label writes span separate calls, not a database transaction.
func (s *Store) ReadyLabelCurrent(ctx context.Context, w ReadyLabel) (bool, error) {
	current, err := scanReadyLabel(s.db.QueryRowContext(ctx, readyLabelRows+` AND p.task_id=?`, w.TaskID))
	if err == sql.ErrNoRows {
		return false, nil
	}
	return current == w, err
}

// RecordReadyLabel claims or clears the add only if the snapshot still
// matches. A stale snapshot is not an error, but it did not record anything.
func (s *Store) RecordReadyLabel(ctx context.Context, w ReadyLabel, claim ReadyLabelClaim) (bool, error) {
	err := s.deliveryWrite(ctx, "reconciled ready label claim", func(tx *sql.Tx) (string, error) {
		current, err := scanReadyLabel(tx.QueryRowContext(ctx, readyLabelRows+` AND p.task_id=?`, w.TaskID))
		if err != nil {
			return "", err
		}
		if current != w {
			return "", sql.ErrNoRows
		}
		return fmt.Sprint(w.TaskID), changed(tx.ExecContext(ctx, "UPDATE pull_requests SET ready_label=? WHERE task_id=?", claim, w.TaskID))
	})
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// SetReadyLabel records the marker without a labeler snapshot. The publisher
// clears an issued claim before pushing a replayed head. Its DELETE may have
// beaten a POST still in flight, so it never clears an unconfirmed add
// or a value this build does not understand.
func (s *Store) SetReadyLabel(ctx context.Context, taskID int64, issued bool) error {
	return s.deliveryWrite(ctx, "set ready label claim", func(tx *sql.Tx) (string, error) {
		return fmt.Sprint(taskID), changed(tx.ExecContext(ctx, `UPDATE pull_requests SET ready_label=CASE
 WHEN ready_label IN (0,1) THEN ? ELSE ready_label END WHERE task_id=?`, issued, taskID))
	})
}
