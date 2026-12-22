package store

import (
	"context"
	"database/sql"
	"fmt"
)

// ReadyLabel is one open PR whose ready-for-human label, as Frosty last set
// it, differs from what its task's state calls for. Want is the label state
// to reach.
type ReadyLabel struct {
	TaskID  int64
	Repo    string
	Number  int
	HeadSHA string
	Want    bool
}

// readyWanted is true when every gate has passed at the PR head: the
// independent review approved it and CI passed on it (your_review), the owner
// approved it, or the owner's merge is in progress (which resets ci_state).
const readyWanted = `(t.status IN ('your_review','approved') AND p.ci_state='passed') OR t.status='merging'`

// readyKnown is true for the ready_label values this build writes: 0 for
// removed and 1 for added. A newer build may store others, such as 2 for a
// label request whose outcome is unconfirmed. After a fallback to this build
// only that newer build can settle them, so leave them alone.
const readyKnown = `ready_label IN (0,1)`

// ReadyLabelWork lists open PRs whose label needs adding or removing. Closed
// and merged PRs keep whatever label they have, and so do PRs with a claim
// this build does not know.
func (s *Store) ReadyLabelWork(ctx context.Context) ([]ReadyLabel, error) {
	return collect(ctx, s, func(r scanner) (ReadyLabel, error) {
		var l ReadyLabel
		err := r.Scan(&l.TaskID, &l.Repo, &l.Number, &l.HeadSHA, &l.Want)
		return l, err
	}, `SELECT p.task_id,p.repo,p.number,p.head_sha,(`+readyWanted+`) AS want
 FROM pull_requests p JOIN tasks t ON t.id=p.task_id
 WHERE p.state='open' AND t.external=0 AND p.`+readyKnown+` AND (`+readyWanted+`) <> p.ready_label ORDER BY p.task_id`)
}

// SetReadyLabel records that Frosty added or removed the label on the task's
// PR. The label belongs to the PR, not a commit, so a head change since the
// call does not guard the update: the next pass removes a label that no
// longer applies. A claim this build does not know stays as it is, without an
// error: removing the label does not settle a request still in flight.
func (s *Store) SetReadyLabel(ctx context.Context, taskID int64, on bool) error {
	kind := "removed ready label"
	if on {
		kind = "added ready label"
	}
	return s.deliveryWrite(ctx, kind, func(tx *sql.Tx) (string, error) {
		return fmt.Sprint(taskID), changed(tx.ExecContext(ctx, `UPDATE pull_requests SET ready_label=CASE
 WHEN `+readyKnown+` THEN ? ELSE ready_label END WHERE task_id=?`, on, taskID))
	})
}
