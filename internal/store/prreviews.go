package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/bketelsen/frosty/internal/redact"
)

type PRReview struct {
	ID              int64     `json:"id"`
	Repo            string    `json:"repo"`
	Number          int       `json:"number"`
	Focus           string    `json:"focus"`
	Reviewer        string    `json:"-"`
	Title           string    `json:"title"`
	Body            string    `json:"body"`
	Branch          string    `json:"branch"`
	HeadSHA         string    `json:"head_sha"`
	BaseSHA         string    `json:"base_sha"`
	MergeBase       string    `json:"merge_base"`
	RunID           string    `json:"-"`
	Status          string    `json:"status"`
	Verdict         string    `json:"verdict"`
	Summary         string    `json:"summary"`
	Findings        string    `json:"findings"`
	Error           string    `json:"error,omitempty"`
	StartedAt       time.Time `json:"-"`
	StopRequestedAt time.Time `json:"-"`
}

const reviewCols = "id,repo,number,focus,reviewer,title,body,branch,head_sha,base_sha,merge_base,run_id,status,verdict,summary,findings,error,started_at,stop_requested_at"

func scanPRReview(row scanner) (PRReview, error) {
	var r PRReview
	err := row.Scan(&r.ID, &r.Repo, &r.Number, &r.Focus, &r.Reviewer, &r.Title, &r.Body, &r.Branch, &r.HeadSHA, &r.BaseSHA, &r.MergeBase, &r.RunID, &r.Status, &r.Verdict, &r.Summary, &r.Findings, &r.Error, (*timestamp)(&r.StartedAt), (*timestamp)(&r.StopRequestedAt))
	return r, err
}

func (s *Store) QueuePRReview(ctx context.Context, r PRReview) (int64, error) {
	// SQLite serializes writers. Check both limits in the INSERT so
	// concurrent requests cannot all observe the last free slot.
	const duplicate = `SELECT id FROM pr_reviews WHERE repo=? AND number=? AND head_sha=? AND base_sha=?
 AND (status IN ('queued','running','cancelling') OR (status='done' AND finished_at>=?)) ORDER BY id DESC LIMIT 1`
	cutoff := stamp(time.Now().Add(-24 * time.Hour))
	var id int64
	if err := ensureRepository(ctx, s.db, r.Repo); err != nil {
		return 0, err
	}
	err := s.db.QueryRowContext(ctx, `INSERT INTO pr_reviews(repo,number,focus,reviewer,title,body,branch,head_sha,base_sha,status)
 SELECT ?,?,?,?,?,?,?,?,?,'queued' WHERE NOT EXISTS (`+duplicate+`)
 AND (SELECT count(*) FROM pr_reviews WHERE status IN ('queued','running','cancelling')) < 5 RETURNING id`,
		r.Repo, r.Number, r.Focus, r.Reviewer, r.Title, r.Body, r.Branch, r.HeadSHA, r.BaseSHA, r.Repo, r.Number, r.HeadSHA, r.BaseSHA, cutoff).Scan(&id)
	if err == nil {
		s.notify()
		return id, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRowContext(ctx, duplicate, r.Repo, r.Number, r.HeadSHA, r.BaseSHA, cutoff).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, errors.New("at most 5 advisory reviews may be queued or running at once")
		}
	}
	return id, err
}

func (s *Store) CancelPRReview(ctx context.Context, id int64) error {
	now := stamp(time.Now())
	return s.change(ctx, `UPDATE pr_reviews SET status=CASE WHEN status='queued' THEN 'cancelled' ELSE 'cancelling' END,
 stop_requested_at=?,finished_at=CASE WHEN status='queued' THEN ? ELSE '' END
 WHERE id=? AND status IN ('queued','running')`, now, now, id)
}

func (s *Store) PRReview(ctx context.Context, id int64) (PRReview, error) {
	return one(s.db.QueryRowContext(ctx, "SELECT "+reviewCols+" FROM pr_reviews WHERE id=?", id), scanPRReview)
}

func (s *Store) PRReviews(ctx context.Context) ([]PRReview, error) {
	return collect(ctx, s, scanPRReview, "SELECT "+reviewCols+" FROM pr_reviews ORDER BY id DESC")
}

func (s *Store) RunningPRReviews(ctx context.Context) ([]PRReview, error) {
	return collect(ctx, s, scanPRReview, "SELECT "+reviewCols+" FROM pr_reviews WHERE status IN ('running','cancelling')")
}

// Both queues reserve capacity in the same statement that claims the work.
// A refresh may already be in updating, so count its task only once.
const occupiedSlots = `WITH busy(repo) AS (
 SELECT repo FROM tasks WHERE status IN ('running','publishing','updating','question') OR id IN (SELECT value FROM json_each(?))
 UNION ALL SELECT repo FROM pr_reviews WHERE status IN ('running','cancelling')
) `
const hasSlot = ` AND (SELECT count(*) FROM busy) < ?
 AND (SELECT count(*) FROM busy WHERE repo=q.repo) < ? `

func (s *Store) NextPRReview(ctx context.Context, maxTasks, maxPerRepo int, refreshing []int64) (PRReview, bool, error) {
	reservations, err := json.Marshal(refreshing)
	if err != nil {
		return PRReview{}, false, err
	}
	r, err := saved(s, s.db.QueryRowContext(ctx, occupiedSlots+`UPDATE pr_reviews SET status='running',started_at=?
 WHERE id=(SELECT q.id FROM pr_reviews q WHERE q.status='queued' `+hasSlot+`ORDER BY q.id LIMIT 1) RETURNING `+reviewCols, string(reservations), stamp(time.Now()), maxTasks, maxPerRepo), scanPRReview)
	if errors.Is(err, ErrNotFound) {
		return PRReview{}, false, nil
	}
	return r, err == nil, err
}

func (s *Store) SavePRReviewRun(ctx context.Context, r PRReview) error {
	return s.change(ctx, `UPDATE pr_reviews SET merge_base=?,run_id=? WHERE id=? AND status='running' AND run_id=''`, r.MergeBase, r.RunID, r.ID)
}

func (s *Store) FinishPRReview(ctx context.Context, r PRReview, status string) error {
	from := "running"
	if status == "cancelled" {
		from = "cancelling"
	}
	return s.deliveryWrite(ctx, "finished advisory review", func(tx *sql.Tx) (string, error) {
		return r.Repo, changed(tx.ExecContext(ctx, `UPDATE pr_reviews SET status=?,verdict=?,summary=?,findings=?,error=?,finished_at=? WHERE id=? AND status=?`, status, r.Verdict, r.Summary, r.Findings, redact.Scrub(r.Error), stamp(time.Now()), r.ID, from))
	})
}
