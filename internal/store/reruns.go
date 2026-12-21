package store

import (
	"context"
	"fmt"
)

type Rerun struct {
	ID, RunID                                  int64
	Attempt                                    int
	Workflow, Event                            string
	Repo, HeadSHA, RequestedBy, Reason, Status string
}

func (r Rerun) Binding() string {
	return fmt.Sprintf("%s:%d:%d:%s", r.Repo, r.RunID, r.Attempt, r.HeadSHA)
}

const rerunCols = "id,run_id,attempt,repo,head_sha,requested_by,reason,status,workflow,event"

func scanRerun(row scanner) (Rerun, error) {
	var r Rerun
	err := row.Scan(&r.ID, &r.RunID, &r.Attempt, &r.Repo, &r.HeadSHA, &r.RequestedBy, &r.Reason, &r.Status, &r.Workflow, &r.Event)
	return r, err
}

func (s *Store) RequestRerun(ctx context.Context, r Rerun) (int64, error) {
	if err := ensureRepository(ctx, s.db, r.Repo); err != nil {
		return 0, err
	}
	row, err := saved(s, s.db.QueryRowContext(ctx, `INSERT INTO reruns(run_id,attempt,repo,head_sha,requested_by,reason,status,workflow,event)
 SELECT ?,?,?,?,?,?,'requested',?,? WHERE
 EXISTS (SELECT 1 FROM watches WHERE repo=? AND enabled=1) OR
 EXISTS (SELECT 1 FROM pull_requests WHERE repo=? AND state='open' AND branch LIKE 'frosty/%' AND head_sha=?)
 ON CONFLICT DO NOTHING RETURNING `+rerunCols, r.RunID, r.Attempt, r.Repo, r.HeadSHA, r.RequestedBy, r.Reason, r.Workflow, r.Event, r.Repo, r.Repo, r.HeadSHA), scanRerun)
	return row.ID, err
}

func (s *Store) Rerun(ctx context.Context, id int64) (Rerun, error) {
	return one(s.db.QueryRowContext(ctx, "SELECT "+rerunCols+" FROM reruns WHERE id=?", id), scanRerun)
}

// Reruns lists every request, newest first, whatever its status.
func (s *Store) Reruns(ctx context.Context) ([]Rerun, error) {
	return collect(ctx, s, scanRerun, "SELECT "+rerunCols+" FROM reruns ORDER BY id DESC")
}

func (s *Store) RequestedReruns(ctx context.Context) ([]Rerun, error) {
	return collect(ctx, s, scanRerun, "SELECT "+rerunCols+" FROM reruns WHERE status='requested' OR (status='unknown' AND dismissed=0) ORDER BY id")
}

func (s *Store) TransitionRerun(ctx context.Context, id int64, from, to string) error {
	return s.change(ctx, "UPDATE reruns SET status=? WHERE id=? AND status=?", to, id, from)
}

// RecoverReruns runs once at startup before serving requests. A crash during
// the final GET needs a fresh decision. Unknown may already have reached GitHub.
func (s *Store) RecoverReruns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "UPDATE reruns SET status='requested' WHERE status='approved'")
	return err
}

// ClaimRerun checks local eligibility in the same write that consumes
// the request. A stale assertion must not overwrite another decision.
func (s *Store) ClaimRerun(ctx context.Context, id int64, installed bool) (bool, error) {
	row, err := saved(s, s.db.QueryRowContext(ctx, `UPDATE reruns SET status=CASE WHEN
 (? AND EXISTS (SELECT 1 FROM watches WHERE repo=reruns.repo AND enabled=1)) OR
 EXISTS (SELECT 1 FROM pull_requests WHERE repo=reruns.repo AND state='open' AND branch LIKE 'frosty/%' AND head_sha=reruns.head_sha)
 THEN 'approved' ELSE 'refused' END WHERE id=? AND status='requested' RETURNING `+rerunCols, installed, id), scanRerun)
	return row.Status == "approved", err
}

func (s *Store) DismissUnknownRerun(ctx context.Context, id int64) error {
	return s.change(ctx, "UPDATE reruns SET dismissed=1 WHERE id=? AND status='unknown' AND dismissed=0", id)
}
