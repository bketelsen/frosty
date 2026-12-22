package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/redact"
)

type Target struct {
	MergeMethod string    `json:"merge_method,omitempty"`
	Repo        string    `json:"repo"`
	BaseBranch  string    `json:"base_branch"`
	Check       string    `json:"check"`
	Coder       string    `json:"coder"`
	Reviewer    string    `json:"reviewer"`
	Budget      int       `json:"budget"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Draft struct {
	Name       string    `json:"name"`
	Title      string    `json:"title"`
	Repo       string    `json:"repo"`
	BaseBranch string    `json:"base_branch"`
	Spec       string    `json:"spec"`
	Check      string    `json:"check"`
	Coder      string    `json:"coder"`
	Reviewer   string    `json:"reviewer"`
	Budget     int       `json:"budget"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type Batch struct {
	ID        int64      `json:"id"`
	Digest    string     `json:"digest"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	DecidedAt *time.Time `json:"decided_at"`
	DecidedBy string     `json:"decided_by"`
}

type Task struct {
	ID           int64  `json:"id"`
	BatchID      int64  `json:"batch_id"`
	Position     int    `json:"position"`
	Name         string `json:"name"`
	Title        string `json:"title"`
	Repo         string `json:"repo"`
	PlanJSON     string `json:"plan_json"`
	PlanDigest   string `json:"plan_digest"`
	Status       string `json:"status"`
	Step         string `json:"step"`
	AttemptsUsed int    `json:"attempts_used"`
	Round        int    `json:"round"`
	Budget       int    `json:"budget"`
	UpdateBase   string `json:"update_base,omitempty"`
	// External marks a task that only tracks a pull request Frosty did not
	// create. Nothing runs for it and it is never replayed or sent back.
	External bool `json:"external,omitempty"`
	// Granted counts extra attempts the owner gave with a passkey after the
	// task stopped (ADR-0020). Budget stays the approved plan's budget.
	Granted int `json:"granted,omitempty"`
	// Priority 1 puts a queued task ahead of the others (ADR-0023).
	Priority  int    `json:"priority,omitempty"`
	Candidate string `json:"candidate"`
	Verdict   string `json:"verdict"`
	Feedback  string `json:"feedback"`
	Summary   string `json:"summary"`
	PRSummary string `json:"pr_summary"`
	Error     string `json:"error"`
	// RefreshError is the last finished PR refresh's failure note. It is not
	// serialized, so MCP get_work never shows it.
	RefreshError string     `json:"-"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	StartedAt    *time.Time `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at"`
}

type Step struct {
	ID              int64      `json:"id"`
	TaskID          int64      `json:"task_id"`
	Name            string     `json:"name"`
	Round           int        `json:"round"`
	Try             int        `json:"try"`
	StageflowTaskID string     `json:"stageflow_task_id"`
	RunID           string     `json:"run_id"`
	Checkout        string     `json:"checkout"`
	Status          string     `json:"status"`
	Attempts        int        `json:"attempts"`
	StartedAt       time.Time  `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	Outcome         string     `json:"outcome"`
	// Excerpt is the end of a failing acceptance check's output, scrubbed. It
	// is for the task page only, so agents never see it.
	Excerpt string `json:"-"`
	// Usage is the adapter's sanitized receipt for RunID, not proof of work.
	Usage json.RawMessage `json:"usage,omitempty"`
}

// Commit the audit event with the state change, then wake subscribers.
func (s *Store) deliveryWrite(ctx context.Context, kind string, fn func(*sql.Tx) (string, error)) (err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	subject, err := fn(tx)
	if err != nil {
		return err
	}
	subject = redact.Scrub(subject)
	if _, err = insertEvent(ctx, tx, Event{Kind: "delivery." + strings.ReplaceAll(kind, " ", "."), Subject: subject, Summary: kind + " " + subject}); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		s.notify()
	}
	return err
}

func changed(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func defaultBudget(n int) int {
	if n == 0 {
		return 4
	}
	return n
}

const targetCols = "repo,base_branch,check_command,coder,reviewer,budget,updated_at,merge_method"

func scanTarget(row scanner) (Target, error) {
	var t Target
	err := row.Scan(&t.Repo, &t.BaseBranch, &t.Check, &t.Coder, &t.Reviewer, &t.Budget, (*timestamp)(&t.UpdatedAt), &t.MergeMethod)
	return t, err
}

func (s *Store) SaveTarget(ctx context.Context, t Target) error {
	repo, err := repository(t.Repo)
	if err != nil {
		return err
	}
	return s.deliveryWrite(ctx, "saved target", func(tx *sql.Tx) (string, error) {
		if err := ensureRepository(ctx, tx, repo); err != nil {
			return "", err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO targets (`+targetCols+`) VALUES(?,?,?,?,?,?,?,?)
 ON CONFLICT(repo) DO UPDATE SET base_branch=excluded.base_branch,check_command=excluded.check_command,
 coder=excluded.coder,reviewer=excluded.reviewer,budget=excluded.budget,updated_at=excluded.updated_at,merge_method=excluded.merge_method`,
			repo, t.BaseBranch, t.Check, t.Coder, t.Reviewer, defaultBudget(t.Budget), stamp(time.Now()), t.MergeMethod)
		return repo, err
	})
}

func (s *Store) Targets(ctx context.Context) ([]Target, error) {
	return collect(ctx, s, scanTarget, "SELECT "+targetCols+" FROM targets ORDER BY repo")
}

func (s *Store) Target(ctx context.Context, repo string) (Target, bool, error) {
	t, err := scanTarget(s.db.QueryRowContext(ctx, "SELECT "+targetCols+" FROM targets WHERE repo=?", strings.ToLower(repo)))
	if errors.Is(err, sql.ErrNoRows) {
		return Target{}, false, nil
	}
	return t, err == nil, err
}

const draftCols = "name,title,repo,base_branch,spec,check_command,coder,reviewer,budget,created_at,updated_at"

func (s *Store) SaveDraft(ctx context.Context, d Draft) error {
	repo, err := repository(d.Repo)
	if err != nil {
		return err
	}
	if err = required("name", d.Name, "spec", d.Spec, "check", d.Check); err != nil {
		return err
	}
	return s.deliveryWrite(ctx, "saved draft", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		if err := ensureRepository(ctx, tx, repo); err != nil {
			return "", err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO drafts (`+draftCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(name) DO UPDATE SET title=excluded.title,repo=excluded.repo,base_branch=excluded.base_branch,spec=excluded.spec,check_command=excluded.check_command,
 coder=excluded.coder,reviewer=excluded.reviewer,budget=excluded.budget,updated_at=excluded.updated_at`,
			d.Name, d.Title, repo, d.BaseBranch, d.Spec, d.Check, d.Coder, d.Reviewer, defaultBudget(d.Budget), now, now)
		return d.Name, err
	})
}

func (s *Store) DeleteDraft(ctx context.Context, name string) error {
	return s.deliveryWrite(ctx, "deleted draft", func(tx *sql.Tx) (string, error) {
		return name, changed(tx.ExecContext(ctx, "DELETE FROM drafts WHERE name=?", name))
	})
}

func (s *Store) Drafts(ctx context.Context) ([]Draft, error) {
	return collect(ctx, s, func(row scanner) (Draft, error) {
		var d Draft
		err := row.Scan(&d.Name, &d.Title, &d.Repo, &d.BaseBranch, &d.Spec, &d.Check, &d.Coder, &d.Reviewer, &d.Budget, (*timestamp)(&d.CreatedAt), (*timestamp)(&d.UpdatedAt))
		return d, err
	}, "SELECT "+draftCols+" FROM drafts ORDER BY name")
}

func optionalTime(t timestamp) *time.Time {
	v := time.Time(t)
	if v.IsZero() {
		return nil
	}
	return &v
}

func optionalStamp(t *time.Time) string {
	if t == nil {
		return ""
	}
	return stamp(*t)
}

const batchCols = "id,digest,status,created_at,decided_at,decided_by"

func scanBatch(row scanner) (Batch, error) {
	var b Batch
	var at timestamp
	err := row.Scan(&b.ID, &b.Digest, &b.Status, (*timestamp)(&b.CreatedAt), &at, &b.DecidedBy)
	b.DecidedAt = optionalTime(at)
	return b, err
}

func (s *Store) CreateBatch(ctx context.Context, digest string, tasks []Task) (Batch, error) {
	if len(tasks) == 0 || digest == "" {
		return Batch{}, errors.New("batch needs tasks and digest")
	}
	b := Batch{Digest: digest, Status: "awaiting_approval", CreatedAt: time.Now().UTC()}
	err := s.deliveryWrite(ctx, "submitted batch", func(tx *sql.Tx) (string, error) {
		now := stamp(b.CreatedAt)
		if err := tx.QueryRowContext(ctx, "INSERT INTO batches(digest,status,created_at) VALUES(?,?,?) RETURNING id", digest, b.Status, now).Scan(&b.ID); err != nil {
			return "", err
		}
		for i, t := range tasks {
			repo, err := repository(t.Repo)
			if err != nil {
				return "", err
			}
			if err = ensureRepository(ctx, tx, repo); err != nil {
				return "", err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO tasks(batch_id,position,name,title,repo,plan_json,plan_digest,status,budget,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, b.ID, i+1, t.Name, t.Title, repo, t.PlanJSON, t.PlanDigest, b.Status, defaultBudget(t.Budget), now, now); err != nil {
				return "", err
			}
		}
		return fmt.Sprint(b.ID), nil
	})
	if err != nil {
		return Batch{}, err
	}
	return b, nil
}

func (s *Store) DecideBatch(ctx context.Context, id int64, digest, status, by string) error {
	taskStatus := status
	switch status {
	case "approved":
		taskStatus = "queued"
	case "withdrawn", "denied":
	default:
		return errors.New("invalid batch decision")
	}
	return s.deliveryWrite(ctx, status+" batch", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		if err := changed(tx.ExecContext(ctx, `UPDATE batches SET status=?,decided_by=?,decided_at=? WHERE id=? AND digest=? AND status='awaiting_approval'`, status, by, now, id, digest)); err != nil {
			return "", err
		}
		_, err := tx.ExecContext(ctx, `UPDATE tasks SET status=?,updated_at=?,finished_at=CASE WHEN ?='queued' THEN '' ELSE ? END WHERE batch_id=? AND status='awaiting_approval'`, taskStatus, now, taskStatus, now, id)
		if err != nil || status != "approved" {
			return fmt.Sprint(id), err
		}
		// Each task keeps its own copy of the approved plan, so its draft is
		// done. A draft saved after the batch was submitted is newer work.
		_, err = tx.ExecContext(ctx, `DELETE FROM drafts WHERE name IN (SELECT name FROM tasks WHERE batch_id=?)
 AND updated_at <= (SELECT created_at FROM batches WHERE id=?)`, id, id)
		return fmt.Sprint(id), err
	})
}

func (s *Store) Batch(ctx context.Context, id int64) (Batch, []Task, error) {
	b, err := one(s.db.QueryRowContext(ctx, "SELECT "+batchCols+" FROM batches WHERE id=?", id), scanBatch)
	if err != nil {
		return Batch{}, nil, err
	}
	tasks, err := collect(ctx, s, scanTask, "SELECT "+taskCols+" FROM tasks WHERE batch_id=? ORDER BY position", id)
	return b, tasks, err
}

func (s *Store) BatchesAwaiting(ctx context.Context) ([]Batch, error) {
	return collect(ctx, s, scanBatch, "SELECT "+batchCols+" FROM batches WHERE status='awaiting_approval' ORDER BY id")
}

const taskCols = `id,batch_id,position,name,title,repo,plan_json,plan_digest,status,step,attempts_used,round,budget,
 candidate,verdict,feedback,summary,pr_summary,error,created_at,updated_at,started_at,finished_at,update_base,external,granted,priority,refresh_error`

func scanTask(row scanner) (Task, error) {
	var t Task
	var start, end timestamp
	err := row.Scan(&t.ID, &t.BatchID, &t.Position, &t.Name, &t.Title, &t.Repo, &t.PlanJSON, &t.PlanDigest, &t.Status, &t.Step, &t.AttemptsUsed, &t.Round, &t.Budget,
		&t.Candidate, &t.Verdict, &t.Feedback, &t.Summary, &t.PRSummary, &t.Error, (*timestamp)(&t.CreatedAt), (*timestamp)(&t.UpdatedAt), &start, &end, &t.UpdateBase, &t.External, &t.Granted, &t.Priority, &t.RefreshError)
	t.StartedAt, t.FinishedAt = optionalTime(start), optionalTime(end)
	return t, err
}

// NextQueued atomically reserves a slot, skipping repos already at capacity.
func (s *Store) NextQueued(ctx context.Context, maxTasks, maxPerRepo int) (Task, bool, error) {
	return s.NextDelivery(ctx, maxTasks, maxPerRepo, false)
}

// NextDelivery reserves a single shared worker slot. Without a configured
// publisher, reviewed work stays put and cannot starve queued implementations.
func (s *Store) NextDelivery(ctx context.Context, maxTasks, maxPerRepo int, publish bool) (Task, bool, error) {
	return s.NextDeliveryWithRefresh(ctx, maxTasks, maxPerRepo, publish, nil)
}

// A preview owns a worker slot before it knows whether the PR needs updating.
// Count distinct tasks so the transition to updating never costs a second slot.
func (s *Store) NextDeliveryWithRefresh(ctx context.Context, maxTasks, maxPerRepo int, publish bool, refreshing []int64) (Task, bool, error) {
	reservations, err := json.Marshal(refreshing)
	if err != nil {
		return Task{}, false, err
	}
	var t Task
	err = s.deliveryWrite(ctx, "started task", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		var err error
		t, err = scanTask(tx.QueryRowContext(ctx, occupiedSlots+`UPDATE tasks SET
 status=CASE WHEN status='reviewed' THEN 'publishing' ELSE 'running' END,
 step=CASE WHEN status='reviewed' THEN 'publish' ELSE step END,
 finished_at='',updated_at=?,started_at=coalesce(nullif(started_at,''),?)
 WHERE id=(SELECT q.id FROM tasks q WHERE (q.status='queued' OR (? AND q.status='reviewed'))
`+hasSlot+` ORDER BY q.priority DESC, q.id LIMIT 1) RETURNING `+taskCols, string(reservations), now, now, publish, maxTasks, maxPerRepo))
		return fmt.Sprint(t.ID), err
	})
	if err == sql.ErrNoRows {
		return Task{}, false, nil
	}
	return t, err == nil, err
}

func (s *Store) Task(ctx context.Context, id int64) (Task, error) {
	return one(s.db.QueryRowContext(ctx, "SELECT "+taskCols+" FROM tasks WHERE id=?", id), scanTask)
}

func (s *Store) TasksByStatus(ctx context.Context, statuses ...string) ([]Task, error) {
	query := "SELECT " + taskCols + " FROM tasks"
	var args []any
	if len(statuses) > 0 {
		query += " WHERE status IN (?" + strings.Repeat(",?", len(statuses)-1) + ")"
		for _, status := range statuses {
			args = append(args, status)
		}
	}
	return collect(ctx, s, scanTask, query+" ORDER BY id", args...)
}

// Plan columns are immutable. In particular, a late worker cannot undo withdrawal.
func (s *Store) UpdateTask(ctx context.Context, t Task) error {
	return s.deliveryWrite(ctx, t.Status+" task", func(tx *sql.Tx) (string, error) {
		return fmt.Sprint(t.ID), changed(tx.ExecContext(ctx, `UPDATE tasks SET status=?,step=?,attempts_used=?,round=?,candidate=?,verdict=?,feedback=?,
 summary=?,pr_summary=?,error=?,updated_at=?,started_at=?,finished_at=?
 WHERE id=? AND (status='running' OR (status='updating' AND ? IN ('updating','needs_scope','error','publish_refused')) OR (status='reviewed' AND ?='publishing')
 OR (status='publishing' AND ? IN ('error','publish_refused','ci')) OR (status='queued' AND ? IN ('withdrawn','running')) OR (status='error' AND ? IN ('queued','withdrawn')))`,
			t.Status, t.Step, t.AttemptsUsed, t.Round, t.Candidate, t.Verdict, t.Feedback, t.Summary, t.PRSummary, t.Error, stamp(time.Now()), optionalStamp(t.StartedAt), optionalStamp(t.FinishedAt), t.ID, t.Status, t.Status, t.Status, t.Status, t.Status))
	})
}

const stepCols = "id,task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome,excerpt,usage"

func scanStep(row scanner) (Step, error) {
	var st Step
	var end timestamp
	err := row.Scan(&st.ID, &st.TaskID, &st.Name, &st.Round, &st.Try, &st.StageflowTaskID, &st.RunID, &st.Checkout, &st.Status, &st.Attempts, (*timestamp)(&st.StartedAt), &end, &st.Outcome, &st.Excerpt, (*[]byte)(&st.Usage))
	st.FinishedAt = optionalTime(end)
	return st, err
}

// A malformed or credential-bearing receipt must not block saving a step.
func stepUsage(st Step) any {
	raw := bytes.TrimSpace(st.Usage)
	if st.RunID == "" || len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return nil
	}
	if clean, changed, err := redact.ScrubJSON(raw); err != nil || changed || clean == "{}" {
		return nil
	}
	return string(raw)
}

func (s *Store) SaveStep(ctx context.Context, st Step) (Step, error) {
	if st.Try == 0 {
		st.Try = 1
	}
	if st.StartedAt.IsZero() {
		st.StartedAt = time.Now().UTC()
	}
	err := s.deliveryWrite(ctx, st.Status+" "+st.Name+" for task", func(tx *sql.Tx) (string, error) {
		var err error
		st, err = scanStep(tx.QueryRowContext(ctx, `INSERT INTO steps(task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome,excerpt,usage)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(task_id,round,name,try) DO UPDATE SET
 run_id=excluded.run_id,status=excluded.status,attempts=excluded.attempts,finished_at=excluded.finished_at,outcome=excluded.outcome,excerpt=excluded.excerpt,
 usage=CASE WHEN steps.run_id=excluded.run_id THEN coalesce(excluded.usage,steps.usage) ELSE NULL END
 RETURNING `+stepCols, st.TaskID, st.Name, st.Round, st.Try, st.StageflowTaskID, st.RunID, st.Checkout, st.Status, st.Attempts, stamp(st.StartedAt), optionalStamp(st.FinishedAt), st.Outcome, st.Excerpt, stepUsage(st)))
		subject := fmt.Sprint(st.TaskID)
		if st.Status == "withdrawn" && st.Outcome != "" {
			subject += " — " + st.Outcome
		}
		return subject, err
	})
	return st, err
}

func (s *Store) Steps(ctx context.Context, id int64) ([]Step, error) {
	return collect(ctx, s, scanStep, "SELECT "+stepCols+" FROM steps WHERE task_id=? ORDER BY id", id)
}

func (s *Store) OpenSteps(ctx context.Context) ([]Step, error) {
	return collect(ctx, s, scanStep, "SELECT "+stepCols+" FROM steps WHERE finished_at='' ORDER BY id")
}

func (s *Store) Limits(ctx context.Context, defaults config.Limits) (config.Limits, error) {
	l, _, err := s.LimitState(ctx, defaults)
	return l, err
}

// LimitState returns the effective limits and which keys are overridden. One
// statement reads one snapshot, so a concurrent ApplySettings is seen whole or
// not at all, and values and override markers always agree.
func (s *Store) LimitState(ctx context.Context, defaults config.Limits) (config.Limits, map[string]bool, error) {
	over := map[string]bool{}
	rows, err := s.db.QueryContext(ctx, "SELECT key, value FROM settings WHERE key IN ('max_tasks','max_tasks_per_repo','budget')")
	if err != nil {
		return defaults, nil, err
	}
	defer rows.Close()
	targets := map[string]*int{"max_tasks": &defaults.MaxTasks, "max_tasks_per_repo": &defaults.MaxTasksPerRepo, "budget": &defaults.Budget}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return defaults, nil, err
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || k == "budget" && n > 10 {
			return defaults, nil, fmt.Errorf("invalid setting %s", k)
		}
		*targets[k] = n
		over[k] = true
	}
	return defaults, over, rows.Err()
}

var ErrUpdatingPR = errors.New("the PR is being updated; try again in a moment")

// Narrow transitions keep a concurrent worker's last evidence intact.
func (s *Store) WithdrawTask(ctx context.Context, id int64) error {
	return s.deliveryWrite(ctx, "withdrew task", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status='withdrawn',updated_at=?,finished_at=? WHERE id=?
 AND (status IN ('queued','running','question','error') OR (status='updating' AND step<>'publish')
  OR (status IN ('budget_exhausted','publish_refused','needs_scope') AND NOT EXISTS (SELECT 1 FROM pull_requests WHERE task_id=tasks.id AND state='open')))`, now, now, id))
		if errors.Is(err, ErrNotFound) {
			var publishing bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=? AND status='updating' AND step='publish')`, id).Scan(&publishing); err != nil {
				return "", err
			}
			if publishing {
				return "", ErrUpdatingPR
			}
		}
		return fmt.Sprint(id), err
	})
}

// PrioritizeTask moves a queued task to the front of the queue (ADR-0023).
func (s *Store) PrioritizeTask(ctx context.Context, id int64) error {
	return s.deliveryWrite(ctx, "prioritized task", func(tx *sql.Tx) (string, error) {
		return fmt.Sprint(id), changed(tx.ExecContext(ctx, `UPDATE tasks SET priority=1,updated_at=? WHERE id=? AND status='queued' AND priority=0`, stamp(time.Now()), id))
	})
}

// FinishedTaskIDs lists tasks that will never run again, so their stage
// checkouts can be removed.
func (s *Store) FinishedTaskIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM tasks WHERE status IN ('merged','closed','withdrawn','denied','expired') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) RetryTask(ctx context.Context, id int64) error {
	return s.deliveryWrite(ctx, "retried task", func(tx *sql.Tx) (string, error) {
		if err := changed(tx.ExecContext(ctx, `UPDATE tasks SET status=CASE WHEN EXISTS(SELECT 1 FROM steps WHERE task_id=tasks.id AND name='replay') THEN 'updating' ELSE 'queued' END,error='',updated_at=?,finished_at='' WHERE id=? AND status='error' AND error NOT IN (?,?)`, stamp(time.Now()), id, HeadChanged, BranchChanged)); err != nil {
			return "", err
		}
		// Only an explicit retry authorizes replacing an interrupted or failed run.
		_, err := tx.ExecContext(ctx, `UPDATE steps SET status='retry_pending' WHERE id=(
 SELECT id FROM steps WHERE task_id=? AND finished_at='' ORDER BY id DESC LIMIT 1)`, id)
		return fmt.Sprint(id), err
	})
}

// MarkRunCancelled keeps the try open for Retry to read its verification
// history. A concurrent Retry owns the step once the task leaves error.
func (s *Store) MarkRunCancelled(ctx context.Context, step Step) error {
	return s.change(ctx, `UPDATE steps SET status='cancelled',run_id=?1,usage=CASE WHEN run_id=?1 THEN usage END
 WHERE id=? AND finished_at='' AND EXISTS (SELECT 1 FROM tasks WHERE id=steps.task_id AND status='error')`, step.RunID, step.ID)
}

// SetRefreshOutcome stores the note about the last finished PR refresh. An
// empty msg clears it. It changes nothing else and has no guard: whichever
// refresh finishes last wins.
func (s *Store) SetRefreshOutcome(ctx context.Context, taskID int64, msg string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET refresh_error=? WHERE id=?`, msg, taskID); err != nil {
		return err
	}
	s.notify()
	return nil
}
