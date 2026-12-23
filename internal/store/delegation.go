package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Outcomes a delegate call can leave in the audit. They are fixed codes: no
// text from the agent, GitHub or an error reaches the audit.
const (
	DelegateQueued  = "queued"
	DelegateWaiting = "waiting_for_owner"
)

var ErrDelegationActive = errors.New("a delegation is already active; disable it first")

type Delegation struct {
	ID        int64
	Node      string
	CreatedAt time.Time
}

// EnableDelegation records the one active delegation. The caller supplies the
// credential's SHA-256 digest in hex; the credential itself is never stored.
func (s *Store) EnableDelegation(ctx context.Context, node, digest string) (int64, error) {
	node = strings.TrimSpace(node)
	if node == "" || len(digest) != 64 {
		return 0, errors.New("invalid delegation")
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO delegations(node,secret_digest,created_at) VALUES(?,?,?)`, node, digest, stamp(time.Now()))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, ErrDelegationActive
		}
		return 0, err
	}
	return res.LastInsertId()
}

// RevokeDelegation ends the active delegation, if any. It reports whether one
// was active.
func (s *Store) RevokeDelegation(ctx context.Context) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE delegations SET revoked_at=? WHERE revoked_at=''`, stamp(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) ActiveDelegation(ctx context.Context) (Delegation, bool, error) {
	var d Delegation
	err := s.db.QueryRowContext(ctx, `SELECT id,node,created_at FROM delegations WHERE revoked_at=''`).Scan(&d.ID, &d.Node, (*timestamp)(&d.CreatedAt))
	if errors.Is(err, sql.ErrNoRows) {
		return Delegation{}, false, nil
	}
	return d, err == nil, err
}

// VerifyDelegate returns the active delegation's id when the credential digest
// and the node both match it. The digest is compared in constant time.
func (s *Store) VerifyDelegate(ctx context.Context, digest, node string) (int64, bool, error) {
	var id int64
	var pinned, stored string
	err := s.db.QueryRowContext(ctx, `SELECT id,node,secret_digest FROM delegations WHERE revoked_at=''`).Scan(&id, &pinned, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	okDigest := subtle.ConstantTimeCompare([]byte(stored), []byte(digest)) == 1
	okNode := node != "" && strings.EqualFold(pinned, node)
	if !okDigest || !okNode {
		return 0, false, nil
	}
	return id, true, nil
}

// DelegateAudit is one row of delegate_audit.
type DelegateAudit struct {
	ID, DelegationID, TaskID int64
	Head, CommentsDigest     string
	Outcome                  string
	At                       time.Time
}

// AuditDelegate records a call that changed nothing.
func (s *Store) AuditDelegate(ctx context.Context, delegation, task int64, head, digest, outcome string) error {
	_, err := s.db.ExecContext(context.WithoutCancel(ctx), `INSERT INTO delegate_audit(delegation_id,task_id,head,comments_digest,outcome,at) VALUES(?,?,?,?,?,?)`,
		delegation, task, head, digest, outcome, stamp(time.Now()))
	return err
}

func (s *Store) DelegateAudits(ctx context.Context) ([]DelegateAudit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,delegation_id,task_id,head,comments_digest,outcome,at FROM delegate_audit ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DelegateAudit
	for rows.Next() {
		var a DelegateAudit
		if err := rows.Scan(&a.ID, &a.DelegationID, &a.TaskID, &a.Head, &a.CommentsDigest, &a.Outcome, (*timestamp)(&a.At)); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DelegatedSendBack is the one transition a delegate can cause. It holds the
// PR decision lock, so it cannot interleave with an approval POST or a merge
// wait, runs check under that lock (the live GitHub read), then moves the task
// only if it still is in your_review or ci_failed at exactly head, and records
// the audit row in the same transaction. A second round for the same task and
// head fails on the audit's unique index. feedback is what the coder sees;
// digest is the digest of the original comments. It returns the task's status
// afterwards: updating, or needs_scope when no attempt is left.
func (s *Store) DelegatedSendBack(ctx context.Context, delegation, id int64, target DelegateTarget, digest, feedback string, check func() error) (string, error) {
	head := target.Head
	unlock := s.LockPRDecision()
	defer unlock()
	if check != nil {
		if err := check(); err != nil {
			return "", err
		}
	}
	// A cancelled request must not leave a half-recorded round.
	ctx = context.WithoutCancel(ctx)
	var outcome string
	status, err := s.beginUpdate(ctx, id, Replay{Kind: "send_back", Old: head, Commit: head, Feedback: feedback, Delegated: true}, func(tx *sql.Tx, now string) error {
		// Revocation that finished before this commit must win, however long
		// the live read took.
		var active int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM delegations WHERE id=? AND revoked_at=''`, delegation).Scan(&active); err != nil {
			return err
		}
		if active != 1 {
			return ErrDelegationRevoked
		}
		// The target the live read checked must be the one this transaction
		// moves: Frosty's own task, and the exact PR, branch and base.
		var bound int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tasks t JOIN pull_requests p ON p.task_id=t.id
 WHERE t.id=? AND t.external=0 AND t.repo=? AND p.repo=? AND p.number=? AND p.branch=? AND p.base_branch=? AND p.state='open' AND p.head_sha=? AND t.candidate=?`,
			id, target.Repo, target.Repo, target.Number, target.Branch, target.BaseBranch, head, head).Scan(&bound); err != nil {
			return err
		}
		if bound != 1 {
			return ErrNotFound
		}
		var st string
		if err := tx.QueryRowContext(ctx, "SELECT status FROM tasks WHERE id=?", id).Scan(&st); err != nil {
			return err
		}
		outcome = DelegateQueued
		if st == "needs_scope" {
			outcome = DelegateWaiting
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO delegate_audit(delegation_id,task_id,head,comments_digest,outcome,at) VALUES(?,?,?,?,?,?)`,
			delegation, id, head, digest, outcome, now)
		return err
	})
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return "", ErrDelegateReplay
	}
	return status, err
}

// DelegateTarget is the pull request a delegate's live read checked. The
// accepting transaction moves the task only if the stored rows still match it.
type DelegateTarget struct {
	Repo, Branch, BaseBranch, Head string
	Number                         int
}

var ErrDelegationRevoked = errors.New("the delegation was revoked")

var ErrDelegateReplay = errors.New("this head was already sent back")
