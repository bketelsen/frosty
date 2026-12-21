package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type PR struct {
	TaskID                                  int64
	Repo                                    string
	Number                                  int
	URL, Branch, HeadSHA, BaseBranch, State string
	Draft                                   bool
	CIState, CISummary                      string
	CreatedAt, UpdatedAt                    time.Time
}

// PRDetails includes the failing check links shown on the dashboard.
type PRDetails struct {
	PR
	Failures []CheckFailure
}

type CheckFailure struct{ Name, URL string }

const prCols = "task_id,repo,number,url,branch,head_sha,base_branch,state,draft,ci_state,ci_summary,failures,created_at,updated_at"

func scanPR(row scanner) (PR, error) {
	p, err := scanPRDetails(row)
	return p.PR, err
}

func scanPRDetails(row scanner) (PRDetails, error) {
	var p PRDetails
	var failures string
	err := row.Scan(&p.TaskID, &p.Repo, &p.Number, &p.URL, &p.Branch, &p.HeadSHA, &p.BaseBranch, &p.State, &p.Draft, &p.CIState, &p.CISummary, &failures, (*timestamp)(&p.CreatedAt), (*timestamp)(&p.UpdatedAt))
	if err == nil {
		err = json.Unmarshal([]byte(failures), &p.Failures)
	}
	return p, err
}

func (s *Store) SavePR(ctx context.Context, p PR) error {
	return s.deliveryWrite(ctx, "saved PR", func(tx *sql.Tx) (string, error) {
		return fmt.Sprintf("%s#%d", p.Repo, p.Number), savePR(ctx, tx, p)
	})
}

func savePR(ctx context.Context, tx *sql.Tx, p PR) error {
	repo, err := repository(p.Repo)
	if err != nil {
		return err
	}
	now := time.Now()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if err = ensureRepository(ctx, tx, repo); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO pull_requests (`+prCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(task_id) DO UPDATE SET repo=excluded.repo,number=excluded.number,url=excluded.url,branch=excluded.branch,
 head_sha=excluded.head_sha,base_branch=excluded.base_branch,state=excluded.state,draft=excluded.draft,
 ci_state=excluded.ci_state,ci_summary=excluded.ci_summary,failures=CASE WHEN excluded.head_sha=head_sha AND excluded.ci_state='failed' THEN failures ELSE '[]' END,updated_at=excluded.updated_at`,
		p.TaskID, repo, p.Number, p.URL, p.Branch, p.HeadSHA, p.BaseBranch, p.State, p.Draft, p.CIState, p.CISummary, "[]", stamp(p.CreatedAt), stamp(now))
	return err
}

// BeginCI records the PR and hands the task from publishing to CI atomically.
// There is no interval where a tracked PR can close before the wait exists.
func (s *Store) BeginCI(ctx context.Context, p PR, step Step) error {
	return s.deliveryWrite(ctx, "published task", func(tx *sql.Tx) (string, error) {
		p.CreatedAt = time.Now().UTC()
		now := stamp(p.CreatedAt)
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status='ci',step='ci',updated_at=?,finished_at='',error=''
 WHERE id=? AND status='publishing' AND candidate=?`, now, p.TaskID, p.HeadSHA)); err != nil {
			return "", err
		}
		if err := savePR(ctx, tx, p); err != nil {
			return "", err
		}
		if err := changed(tx.ExecContext(ctx, `UPDATE steps SET status='succeeded',outcome=?,finished_at=? WHERE id=? AND task_id=? AND name='publish'`,
			fmt.Sprintf("Draft PR #%d and both checks published", p.Number), now, step.ID, p.TaskID)); err != nil {
			return "", err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 VALUES(?,'ci',?,1,'','','','running',0,?,'','')`, p.TaskID, step.Round, now)
		return fmt.Sprint(p.TaskID), err
	})
}

func (s *Store) lookupPR(ctx context.Context, where string, args ...any) (PR, bool, error) {
	p, err := scanPR(s.db.QueryRowContext(ctx, "SELECT "+prCols+" FROM pull_requests WHERE "+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return PR{}, false, nil
	}
	return p, err == nil, err
}

func (s *Store) PRByTask(ctx context.Context, id int64) (PR, bool, error) {
	return s.lookupPR(ctx, "task_id=?", id)
}

func (s *Store) PRByNumber(ctx context.Context, repo string, n int) (PR, bool, error) {
	return s.lookupPR(ctx, "repo=? AND number=?", strings.ToLower(repo), n)
}

func (s *Store) OpenPRs(ctx context.Context) ([]PR, error) {
	return collect(ctx, s, scanPR, "SELECT "+prCols+" FROM pull_requests WHERE state='open' ORDER BY task_id")
}

// OwnerWaitPRs lists every open PR whatever its task's status, except tasks in
// ci or merging, which the CI watcher already polls. Without this a missed
// pull_request webhook would leave a merge, close or outside push unrecorded.
func (s *Store) OwnerWaitPRs(ctx context.Context) ([]PR, error) {
	return collect(ctx, s, scanPR, "SELECT "+prCols+` FROM pull_requests WHERE state='open'
 AND task_id NOT IN (SELECT id FROM tasks WHERE status IN ('ci','merging')) ORDER BY task_id`)
}

type PendingPR struct {
	TaskID        int64
	Repo, HeadSHA string
	Number        int
	Merging       bool
	StartedAt     time.Time
}

// PendingCI schedules every merging task for reconciliation. Only a recorded
// wait authorizes a mutation. Never use the PR creation time for a merge.
func (s *Store) PendingCI(ctx context.Context) ([]PendingPR, error) {
	return collect(ctx, s, func(r scanner) (PendingPR, error) {
		var p PendingPR
		err := r.Scan(&p.TaskID, &p.Repo, &p.HeadSHA, &p.Number, &p.Merging, (*timestamp)(&p.StartedAt))
		return p, err
	}, `SELECT p.task_id,p.repo,p.head_sha,p.number,t.status='merging',
 CASE WHEN t.status='merging' THEN COALESCE(m.started_at,t.updated_at) ELSE p.created_at END
 FROM pull_requests p JOIN tasks t ON t.id=p.task_id LEFT JOIN merge_waits m ON m.task_id=p.task_id
 WHERE p.state='open' AND t.status IN ('ci','merging') ORDER BY p.task_id`)
}

func (s *Store) PRDetailsByTask(ctx context.Context, id int64) (PRDetails, bool, error) {
	p, err := scanPRDetails(s.db.QueryRowContext(ctx, "SELECT "+prCols+" FROM pull_requests WHERE task_id=?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return PRDetails{}, false, nil
	}
	return p, err == nil, err
}

func (s *Store) PRs(ctx context.Context) ([]PRDetails, error) {
	return collect(ctx, s, scanPRDetails, "SELECT "+prCols+" FROM pull_requests ORDER BY task_id")
}

// RecordCI commits the decision with its evidence. A late check cannot resurrect
// a closed PR or report success for a head changed by a synchronize notice.
func (s *Store) RecordCI(ctx context.Context, p PR, status, summary string, failures []CheckFailure) error {
	var finished, reason string
	step := "running"
	now := stamp(time.Now())
	switch status {
	case "ci":
	case "your_review":
		finished, step = now, "succeeded"
	case "ci_failed", "stale_base":
		finished, step, reason = now, "failed", summary
	default:
		return errors.New("invalid CI transition")
	}
	data, err := json.Marshal(failures)
	if err != nil {
		return err
	}
	err = s.deliveryWrite(ctx, status+" task", func(tx *sql.Tx) (string, error) {
		err := changed(tx.ExecContext(ctx, `UPDATE pull_requests SET ci_state=?,ci_summary=?,failures=?,updated_at=?
 WHERE task_id=? AND state='open' AND head_sha=? AND (ci_state<>? OR ci_summary<>?)`,
			p.CIState, summary, string(data), now, p.TaskID, p.HeadSHA, p.CIState, summary))
		if errors.Is(err, ErrNotFound) {
			// Distinguish an unchanged decision from a closed or superseded head.
			var open bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pull_requests WHERE task_id=? AND state='open' AND head_sha=?)`, p.TaskID, p.HeadSHA).Scan(&open); err != nil {
				return "", err
			}
			if open {
				return "", sql.ErrNoRows
			}
		}
		if err != nil {
			return "", err
		}
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status=?,step='ci',error=?,updated_at=?,finished_at=? WHERE id=? AND status='ci'`,
			status, reason, now, finished, p.TaskID)); err != nil {
			return "", err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 SELECT id,'ci',round,1,'','','',?,0,?,?,? FROM tasks WHERE id=?
 ON CONFLICT(task_id,round,name,try) DO UPDATE SET status=excluded.status,finished_at=excluded.finished_at,outcome=excluded.outcome`, step, stamp(p.CreatedAt), finished, summary, p.TaskID)
		return fmt.Sprint(p.TaskID), err
	})
	if err == sql.ErrNoRows {
		return nil
	}
	return err
}

const HeadChanged = "PR head changed outside Frosty"

// BaseChangedCarried is the task error when a base change canceled a merge
// wait and its approval carries to a same-patch replay (ADR-0024).
const BaseChangedCarried = "PR base changed before merge; the approval carries to a same-patch replay"

// CINotRecorded is the CI summary of a merged or closed PR whose final head
// never got a final CI result recorded.
const CINotRecorded = "CI on the final head was not recorded"

// ApplyPRNotice updates the PR and stops any in-flight wait in one transaction.
// Ignore unrelated repositories, duplicate closes and unchanged synchronizations outside merge waits.
func (s *Store) ApplyPRNotice(ctx context.Context, repo string, number int, action, head string, merged bool) error {
	if action != "closed" && action != "base_changed" && (action != "synchronize" || head == "") {
		return nil
	}
	err := s.deliveryWrite(ctx, "updated PR", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		var taskID int64
		var err error
		status, reason := "closed", ""
		switch action {
		case "closed":
			if merged {
				status = "merged"
			}
			err = tx.QueryRowContext(ctx, `UPDATE pull_requests SET state=?,updated_at=?,
 ci_state=CASE WHEN ci_state IN ('passed','failed') AND head_sha=COALESCE(NULLIF(?,''),head_sha) THEN ci_state ELSE 'pending' END,
 ci_summary=CASE WHEN ci_state IN ('passed','failed') AND head_sha=COALESCE(NULLIF(?,''),head_sha) THEN ci_summary ELSE ? END,
 failures=CASE WHEN ci_state IN ('passed','failed') AND head_sha=COALESCE(NULLIF(?,''),head_sha) THEN failures ELSE '[]' END,
 head_sha=COALESCE(NULLIF(?,''),head_sha)
 WHERE repo=? AND number=? AND state='open' RETURNING task_id`, status, now, head, head, CINotRecorded, head, head, repo, number).Scan(&taskID)
		case "base_changed":
			status, reason = "stale_base", "PR base changed before merge"
			err = tx.QueryRowContext(ctx, `UPDATE pull_requests SET ci_state='pending',ci_summary=?,failures='[]',updated_at=?
 WHERE repo=? AND number=? AND state='open' AND task_id IN (SELECT id FROM tasks WHERE status IN ('merging','your_review','approved')) RETURNING task_id`, reason, now, repo, number).Scan(&taskID)
		default:
			status, reason = "error", HeadChanged
			err = tx.QueryRowContext(ctx, `UPDATE pull_requests SET head_sha=?,ci_state='pending',ci_summary='',failures='[]',updated_at=?
 WHERE repo=? AND number=? AND state='open' AND (head_sha<>? OR task_id IN (SELECT task_id FROM merge_waits))
 AND NOT EXISTS (SELECT 1 FROM tasks WHERE id=pull_requests.task_id AND candidate=? AND step='publish'
 AND (status='updating' OR (status='error' AND EXISTS(SELECT 1 FROM steps WHERE task_id=tasks.id AND name='replay')))) RETURNING task_id`, head, now, repo, number, head, head).Scan(&taskID)
		}
		if err != nil {
			return "", err
		}
		if action == "synchronize" {
			var updating bool
			if err := tx.QueryRowContext(ctx, "SELECT status='updating' FROM tasks WHERE id=?", taskID).Scan(&updating); err != nil {
				return "", err
			}
			if updating {
				reason = BranchChanged
			}
		}
		carried := false
		if action == "base_changed" {
			// Only the base moved: keep the approval for a clean same-patch
			// replay of the approved head (ADR-0024). External tasks are never
			// replayed, so their approvals are not carried.
			res, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO carried_approvals(task_id,approval_id,head,method,replay_commit,approved_at,created_at)
 SELECT m.task_id,m.approval_id,m.head,m.method,'',a.at,? FROM merge_waits m JOIN approvals a ON a.id=m.approval_id JOIN tasks t ON t.id=m.task_id
 WHERE m.task_id=? AND t.external=0`, now, taskID)
			if err != nil {
				return "", err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return "", err
			}
			carried = n > 0
		} else if _, err = tx.ExecContext(ctx, "DELETE FROM carried_approvals WHERE task_id=?", taskID); err != nil {
			return "", err
		}
		if action != "closed" {
			// Audit the canceled authorization with its original owner and binding.
			outcome := "refused: head moved before merge"
			if carried {
				outcome = "carried: base moved before merge; waiting for a same-patch replay"
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO approvals(kind,targets,binding,login,node,credential_id,outcome,at)
 SELECT a.kind,a.targets,m.head,a.login,a.node,a.credential_id,?,?
 FROM merge_waits m JOIN approvals a ON a.id=m.approval_id WHERE m.task_id=?`, outcome, now, taskID); err != nil {
				return "", err
			}
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM merge_waits WHERE task_id=?", taskID); err != nil {
			return "", err
		}
		var finished bool
		if err = tx.QueryRowContext(ctx, "SELECT status IN ('withdrawn','merged','closed','denied') FROM tasks WHERE id=?", taskID).Scan(&finished); err != nil {
			return "", err
		}
		if finished {
			// A finished task stays finished; the PR row and wait cleanup above still apply.
			return fmt.Sprint(taskID), nil
		}
		taskError := reason
		if carried {
			taskError = BaseChangedCarried
		}
		if _, err = tx.ExecContext(ctx, `UPDATE tasks SET status=?,error=?,updated_at=?,finished_at=? WHERE id=?`, status, taskError, now, now, taskID); err != nil {
			return "", err
		}
		_, err = tx.ExecContext(ctx, `UPDATE steps SET status=?,outcome=?,finished_at=? WHERE task_id=? AND name IN ('ci','publish') AND finished_at=''`, status, reason, now, taskID)
		return fmt.Sprint(taskID), err
	})
	if err == sql.ErrNoRows {
		return nil
	}
	return err
}
