package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type Approval struct {
	Kind, Targets, Binding, Login, Node, CredentialID, Outcome string
	At                                                         time.Time
}

// Write ahead of external calls. Even a crash after a GitHub mutation leaves
// the binding and identity, without claiming the outcome is known.
func (s *Store) StartApproval(ctx context.Context, a Approval) (int64, error) {
	r, err := s.db.ExecContext(ctx, `INSERT INTO approvals(kind,targets,binding,login,node,credential_id,outcome,at) VALUES(?,?,?,?,?,?,'error: interrupted',?)`, a.Kind, a.Targets, a.Binding, a.Login, a.Node, a.CredentialID, stamp(time.Now()))
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}
func (s *Store) FinishApproval(ctx context.Context, id int64, outcome string) error {
	return changed(s.db.ExecContext(ctx, "UPDATE approvals SET outcome=? WHERE id=?", outcome, id))
}
func (s *Store) Approvals(ctx context.Context) ([]Approval, error) {
	return collect(ctx, s, func(r scanner) (Approval, error) {
		var a Approval
		err := r.Scan(&a.Kind, &a.Targets, &a.Binding, &a.Login, &a.Node, &a.CredentialID, &a.Outcome, (*timestamp)(&a.At))
		return a, err
	}, "SELECT kind,targets,binding,login,node,credential_id,outcome,at FROM approvals ORDER BY id")
}

type MergeWait struct {
	ApprovalID               int64
	Head, BaseSHA, Method    string
	WorkflowSince, StartedAt time.Time
}

func (s *Store) RecordPRDecision(ctx context.Context, p PR, wait *MergeWait) error {
	status := "approved"
	if wait != nil {
		if wait.Head != p.HeadSHA || wait.BaseSHA == "" || wait.StartedAt.IsZero() || wait.WorkflowSince.IsZero() || p.Draft {
			return errors.New("invalid merge wait")
		}
		status = "merging"
		p.CIState, p.CISummary = "pending", "Waiting for required merge checks"
	}
	return s.deliveryWrite(ctx, status+" task", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		if err := changed(tx.ExecContext(ctx, `UPDATE pull_requests SET draft=?,ci_state=?,ci_summary=?,updated_at=? WHERE task_id=? AND repo=? AND number=? AND state='open' AND head_sha=? AND ci_state='passed' AND base_branch=?`, p.Draft, p.CIState, p.CISummary, now, p.TaskID, p.Repo, p.Number, p.HeadSHA, p.BaseBranch)); err != nil {
			return "", err
		}
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status=?,updated_at=?,finished_at='',error='' WHERE id=? AND status IN ('your_review','approved')`, status, now, p.TaskID)); err != nil {
			return "", err
		}
		// A fresh passkey decision replaces any approval carried from an
		// earlier head (ADR-0024).
		if _, err := tx.ExecContext(ctx, "DELETE FROM carried_approvals WHERE task_id=?", p.TaskID); err != nil {
			return "", err
		}
		if wait != nil {
			if _, err := tx.ExecContext(ctx, `INSERT INTO merge_waits(task_id,approval_id,head,base_sha,method,workflow_since,started_at)
 VALUES(?,?,?,?,?,?,?)`, p.TaskID, wait.ApprovalID, wait.Head, wait.BaseSHA, wait.Method, stamp(wait.WorkflowSince), stamp(wait.StartedAt)); err != nil {
				return "", err
			}
		}
		return fmt.Sprint(p.TaskID), nil
	})
}

// CarriedApproval is an owner's merge approval whose wait ended only because
// the base moved (ADR-0024). It can become a merge wait again only for the
// clean same-patch replay of Head that BeginUpdate recorded in ReplayCommit.
type CarriedApproval struct {
	TaskID, ApprovalID         int64
	Head, Method, ReplayCommit string
	ApprovedAt, CreatedAt      time.Time
}

func (s *Store) CarriedApproval(ctx context.Context, taskID int64) (CarriedApproval, bool, error) {
	var c CarriedApproval
	err := s.db.QueryRowContext(ctx, `SELECT task_id,approval_id,head,method,replay_commit,approved_at,created_at FROM carried_approvals WHERE task_id=?`, taskID).
		Scan(&c.TaskID, &c.ApprovalID, &c.Head, &c.Method, &c.ReplayCommit, (*timestamp)(&c.ApprovedAt), (*timestamp)(&c.CreatedAt))
	if errors.Is(err, sql.ErrNoRows) {
		return CarriedApproval{}, false, nil
	}
	return c, err == nil, err
}

// DropCarriedApproval deletes exactly the carry that was read, so a stale
// caller never removes a newer one.
func (s *Store) DropCarriedApproval(ctx context.Context, c CarriedApproval) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM carried_approvals WHERE task_id=? AND approval_id=? AND head=? AND replay_commit=?`,
		c.TaskID, c.ApprovalID, c.Head, c.ReplayCommit)
	return err
}

// CarryToMergeWait turns a carried approval into a merge wait for the replayed
// head, with the same guards RecordPRDecision applies to a wait. The wait keeps
// the original approval's ID; a separate approvals row audits the carry. Any
// guard miss returns ErrNotFound and changes nothing.
func (s *Store) CarryToMergeWait(ctx context.Context, p PR, c CarriedApproval, wait MergeWait) error {
	if wait.Head != p.HeadSHA || wait.ApprovalID != c.ApprovalID || c.TaskID != p.TaskID || wait.BaseSHA == "" || wait.StartedAt.IsZero() || wait.WorkflowSince.IsZero() {
		return errors.New("invalid merge wait")
	}
	return s.deliveryWrite(ctx, "merging task", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		if err := changed(tx.ExecContext(ctx, `DELETE FROM carried_approvals WHERE task_id=? AND replay_commit=? AND approval_id=?`, p.TaskID, p.HeadSHA, c.ApprovalID)); err != nil {
			return "", err
		}
		if err := changed(tx.ExecContext(ctx, `UPDATE pull_requests SET draft=0,ci_state='pending',ci_summary='Waiting for required merge checks',updated_at=? WHERE task_id=? AND repo=? AND number=? AND state='open' AND head_sha=? AND ci_state='passed' AND base_branch=?`, now, p.TaskID, p.Repo, p.Number, p.HeadSHA, p.BaseBranch)); err != nil {
			return "", err
		}
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status='merging',updated_at=?,finished_at='',error='' WHERE id=? AND status='your_review'`, now, p.TaskID)); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO merge_waits(task_id,approval_id,head,base_sha,method,workflow_since,started_at)
 VALUES(?,?,?,?,?,?,?)`, p.TaskID, wait.ApprovalID, wait.Head, wait.BaseSHA, wait.Method, stamp(wait.WorkflowSince), stamp(wait.StartedAt)); err != nil {
			return "", err
		}
		if err := changed(tx.ExecContext(ctx, `INSERT INTO approvals(kind,targets,binding,login,node,credential_id,outcome,at)
 SELECT kind,targets,?,login,node,credential_id,?,? FROM approvals WHERE id=?`, wait.Head, fmt.Sprintf("carried from %.7s (same patch); merging", c.Head), now, c.ApprovalID)); err != nil {
			return "", err
		}
		return fmt.Sprint(p.TaskID), nil
	})
}

func (s *Store) MergeWait(ctx context.Context, id int64) (MergeWait, bool, error) {
	var m MergeWait
	err := s.db.QueryRowContext(ctx, `SELECT approval_id,head,base_sha,method,workflow_since,started_at FROM merge_waits WHERE task_id=?`, id).Scan(&m.ApprovalID, &m.Head, &m.BaseSHA, &m.Method, (*timestamp)(&m.WorkflowSince), (*timestamp)(&m.StartedAt))
	if errors.Is(err, sql.ErrNoRows) {
		return MergeWait{}, false, nil
	}
	return m, err == nil, err
}

func (s *Store) EndMergeWait(ctx context.Context, p PR, approvalID int64, reason string) error {
	return s.deliveryWrite(ctx, "finished merge wait for task", func(tx *sql.Tx) (string, error) {
		if approvalID != 0 {
			if err := changed(tx.ExecContext(ctx, "DELETE FROM merge_waits WHERE task_id=? AND head=? AND approval_id=?", p.TaskID, p.HeadSHA, approvalID)); err != nil {
				return "", err
			}
		} else if reason == "" {
			return "", ErrNotFound
		}
		now := stamp(time.Now())
		if reason == "" {
			if err := changed(tx.ExecContext(ctx, "UPDATE tasks SET status='merged',updated_at=?,finished_at=? WHERE id=? AND status='merging'", now, now, p.TaskID)); err != nil {
				return "", err
			}
			if err := changed(tx.ExecContext(ctx, "UPDATE pull_requests SET state='merged',ci_state='passed',ci_summary='Required merge checks passed',updated_at=? WHERE task_id=? AND head_sha=? AND state='open'", now, p.TaskID, p.HeadSHA)); err != nil {
				return "", err
			}
		} else {
			if err := changed(tx.ExecContext(ctx, "UPDATE tasks SET status='ci_failed',error=?,updated_at=?,finished_at=? WHERE id=? AND status='merging' AND NOT EXISTS (SELECT 1 FROM merge_waits WHERE task_id=tasks.id)", reason, now, now, p.TaskID)); err != nil {
				return "", err
			}
			if err := changed(tx.ExecContext(ctx, "UPDATE pull_requests SET ci_state='failed',ci_summary=?,updated_at=? WHERE task_id=? AND head_sha=? AND state='open'", reason, now, p.TaskID, p.HeadSHA)); err != nil {
				return "", err
			}
		}
		return fmt.Sprint(p.TaskID), nil
	})
}

// SetMergeWaitSummary shows why a merge wait is blocked. It writes only while
// that wait is still active on the open head, so a late write never touches a
// PR whose wait has ended or moved. It changes neither ci_state nor the task.
func (s *Store) SetMergeWaitSummary(ctx context.Context, p PR, approvalID int64, summary string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE pull_requests SET ci_summary=?,updated_at=?
 WHERE task_id=? AND head_sha=? AND state='open' AND ci_summary<>?
 AND EXISTS (SELECT 1 FROM merge_waits WHERE task_id=? AND head=? AND approval_id=?)`,
		summary, stamp(time.Now()), p.TaskID, p.HeadSHA, summary, p.TaskID, p.HeadSHA, approvalID)
	return err
}
