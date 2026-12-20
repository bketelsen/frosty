package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type PRReview struct {
	ID        int64     `json:"id"`
	Repo      string    `json:"repo"`
	Number    int       `json:"number"`
	Focus     string    `json:"focus"`
	Reviewer  string    `json:"-"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Branch    string    `json:"branch"`
	HeadSHA   string    `json:"head_sha"`
	BaseSHA   string    `json:"base_sha"`
	MergeBase string    `json:"merge_base"`
	RunID     string    `json:"-"`
	Status    string    `json:"status"`
	Verdict   string    `json:"verdict"`
	Summary   string    `json:"summary"`
	Findings  string    `json:"findings"`
	StartedAt time.Time `json:"-"`
}

const reviewCols = "id,repo,number,focus,reviewer,title,body,branch,head_sha,base_sha,merge_base,run_id,status,verdict,summary,findings,started_at"

func scanPRReview(row scanner) (PRReview, error) {
	var r PRReview
	err := row.Scan(&r.ID, &r.Repo, &r.Number, &r.Focus, &r.Reviewer, &r.Title, &r.Body, &r.Branch, &r.HeadSHA, &r.BaseSHA, &r.MergeBase, &r.RunID, &r.Status, &r.Verdict, &r.Summary, &r.Findings, (*timestamp)(&r.StartedAt))
	return r, err
}

func (s *Store) QueuePRReview(ctx context.Context, r PRReview) (int64, error) {
	row, err := saved(s, s.db.QueryRowContext(ctx, `INSERT INTO pr_reviews(repo,number,focus,reviewer,title,body,branch,head_sha,base_sha,status)
 VALUES(?,?,?,?,?,?,?,?,?,'queued') RETURNING `+reviewCols, r.Repo, r.Number, r.Focus, r.Reviewer, r.Title, r.Body, r.Branch, r.HeadSHA, r.BaseSHA), scanPRReview)
	return row.ID, err
}

func (s *Store) PRReview(ctx context.Context, id int64) (PRReview, error) {
	return one(s.db.QueryRowContext(ctx, "SELECT "+reviewCols+" FROM pr_reviews WHERE id=?", id), scanPRReview)
}

func (s *Store) PRReviews(ctx context.Context) ([]PRReview, error) {
	return collect(ctx, s, scanPRReview, "SELECT "+reviewCols+" FROM pr_reviews ORDER BY id DESC")
}

func (s *Store) RunningPRReviews(ctx context.Context) ([]PRReview, error) {
	return collect(ctx, s, scanPRReview, "SELECT "+reviewCols+" FROM pr_reviews WHERE status='running'")
}

// Both queues reserve capacity in the same statement that claims the work.
// A refresh may already be in updating, so count its task only once.
const occupiedSlots = `WITH busy(repo) AS (
 SELECT repo FROM tasks WHERE status IN ('running','publishing','updating','question') OR id IN (SELECT value FROM json_each(?))
 UNION ALL SELECT repo FROM pr_reviews WHERE status='running'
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
	return s.deliveryWrite(ctx, "finished advisory review", func(tx *sql.Tx) (string, error) {
		return r.Repo, changed(tx.ExecContext(ctx, `UPDATE pr_reviews SET status=?,verdict=?,summary=?,findings=? WHERE id=? AND status='running'`, status, r.Verdict, r.Summary, r.Findings, r.ID))
	})
}
