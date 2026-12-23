package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bketelsen/frosty/internal/redact"
)

// Classes of an outside pull request (ADR-0033).
const (
	ClassContributor = "contributor"
	ClassAutomation  = "automation"
	ClassDependabot  = "dependabot"
)

// MaxActiveReviews is the limit on queued, running or stopping advisory
// reviews, shared by manual and automatic requests.
const MaxActiveReviews = 5

// ExternalObs is one open pull request that Frosty did not create, as the
// watch loop last read it. Text fields are scrubbed before they are stored.
type ExternalObs struct {
	Repo                                   string
	Number                                 int
	Class                                  string
	AuthorLogin, AuthorType                string
	AuthorID                               int64
	Draft                                  bool
	HeadSHA, HeadRepo, BaseSHA, Title, URL string
	GitHubCreatedAt, GitHubUpdatedAt       time.Time
	State                                  string
	Stale                                  bool
	FirstSeen, LastSeen                    time.Time
}

// ExternalScan is the outcome of one read of a repository's open pull
// requests. Seen holds what the read confirmed. Closed lists numbers GitHub
// itself reported closed. Complete is true only when the read reached the
// last page without error. Everything else that is open in the store and
// not named here becomes stale, never closed.
type ExternalScan struct {
	Repo     string
	At       time.Time
	Seen     []ExternalObs
	Closed   []int
	Complete bool
	Err      string
}

const externalCols = `e.repo,e.number,e.class,e.author_login,e.author_type,e.author_id,e.draft,e.head_sha,e.head_repo,e.base_sha,e.title,e.url,
 e.github_created_at,e.github_updated_at,e.state,e.stale,e.first_seen,e.last_seen`

func scanExternal(row scanner) (ExternalObs, error) {
	var o ExternalObs
	err := row.Scan(&o.Repo, &o.Number, &o.Class, &o.AuthorLogin, &o.AuthorType, &o.AuthorID, &o.Draft, &o.HeadSHA, &o.HeadRepo, &o.BaseSHA,
		&o.Title, &o.URL, (*timestamp)(&o.GitHubCreatedAt), (*timestamp)(&o.GitHubUpdatedAt), &o.State, &o.Stale, (*timestamp)(&o.FirstSeen), (*timestamp)(&o.LastSeen))
	return o, err
}

// notOwned is true for a pull request with no row of a Frosty-created task.
// A task marked external is a pull request from outside (ADR-0019).
const notOwned = ` NOT EXISTS (SELECT 1 FROM pull_requests p JOIN tasks t ON t.id=p.task_id
 WHERE p.repo=e.repo AND p.number=e.number AND t.external=0)`

// SaveExternalScan applies one read atomically: seen rows are upserted and
// confirmed, reported-closed rows are closed, every other open row of the
// repository is marked stale.
func (s *Store) SaveExternalScan(ctx context.Context, scan ExternalScan) (err error) {
	repo, err := repository(scan.Repo)
	if err != nil {
		return err
	}
	keep := make([]int, 0, len(scan.Seen)+len(scan.Closed))
	for _, o := range scan.Seen {
		keep = append(keep, o.Number)
	}
	keep = append(keep, scan.Closed...)
	list, err := json.Marshal(keep)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx, &err)
	at := stamp(scan.At)
	for _, o := range scan.Seen {
		if o.Number < 1 || o.Class == "" {
			return errors.New("incomplete pull request observation")
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO external_prs(repo,number,class,author_login,author_type,author_id,draft,head_sha,head_repo,base_sha,title,url,
 github_created_at,github_updated_at,state,stale,first_seen,last_seen) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,'open',0,?,?)
 ON CONFLICT(repo,number) DO UPDATE SET class=excluded.class,author_login=excluded.author_login,author_type=excluded.author_type,author_id=excluded.author_id,
 draft=excluded.draft,head_sha=excluded.head_sha,head_repo=excluded.head_repo,base_sha=excluded.base_sha,title=excluded.title,url=excluded.url,
 github_created_at=excluded.github_created_at,github_updated_at=excluded.github_updated_at,state='open',stale=0,last_seen=excluded.last_seen`,
			repo, o.Number, o.Class, redact.Scrub(o.AuthorLogin), redact.Scrub(o.AuthorType), o.AuthorID, o.Draft, o.HeadSHA, redact.Scrub(o.HeadRepo), o.BaseSHA,
			redact.Scrub(o.Title), redact.Scrub(o.URL), stamp(o.GitHubCreatedAt), stamp(o.GitHubUpdatedAt), at, at); err != nil {
			return err
		}
	}
	for _, n := range scan.Closed {
		if _, err = tx.ExecContext(ctx, `UPDATE external_prs SET state='closed',stale=0,last_seen=? WHERE repo=? AND number=?`, at, repo, n); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE external_prs SET stale=1 WHERE repo=? AND state='open' AND number NOT IN (SELECT value FROM json_each(?))`, repo, string(list)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO external_pr_scans(repo,scanned_at,complete,error) VALUES(?,?,?,?)
 ON CONFLICT(repo) DO UPDATE SET scanned_at=excluded.scanned_at,complete=excluded.complete,error=excluded.error`, repo, at, scan.Complete, redact.Scrub(scan.Err)); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		s.notify()
	}
	return err
}

// FailExternalScan records a read that produced nothing usable. Every open
// observation is kept and marked stale; nothing is closed.
func (s *Store) FailExternalScan(ctx context.Context, repo string, at time.Time, reason string) error {
	return s.SaveExternalScan(ctx, ExternalScan{Repo: repo, At: at, Err: reason})
}

// OpenExternalNumbers lists the numbers the store believes open in repo.
func (s *Store) OpenExternalNumbers(ctx context.Context, repo string) ([]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT number FROM external_prs WHERE repo=? AND state='open' ORDER BY number`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// OpenExternalCount counts the open outside pull requests of repo, stale ones
// included, with Frosty's own PRs excluded by the same ownership rule the
// inbox uses.
func (s *Store) OpenExternalCount(ctx context.Context, repo string) (n int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM external_prs e WHERE e.repo=? AND e.state='open' AND`+notOwned, repo).Scan(&n)
	return n, err
}

// ExternalScanRow is the latest read of one enabled watch's pull requests. A
// watch that has never been read has Read false.
type ExternalScanRow struct {
	Repo string
	Read bool
	ExternalScanState
}

// ExternalScans lists the pull request read state of every enabled watch, so
// a failed or missing read shows even when no observation carries it.
func (s *Store) ExternalScans(ctx context.Context) ([]ExternalScanRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.repo, sc.repo IS NOT NULL, coalesce(sc.scanned_at,''), coalesce(sc.complete,0), coalesce(sc.error,'')
 FROM watches w LEFT JOIN external_pr_scans sc ON sc.repo=w.repo WHERE w.enabled=1 ORDER BY w.repo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExternalScanRow
	for rows.Next() {
		var r ExternalScanRow
		if err := rows.Scan(&r.Repo, &r.Read, (*timestamp)(&r.At), &r.Complete, &r.Error); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ExternalScanState is how the latest read of one repository ended.
type ExternalScanState struct {
	At       time.Time
	Complete bool
	Error    string
}

// ExternalPRView is an observation with its matching advisory review: the
// review of the same repository and number that best matches: one of the
// observed head and base first, then one of the head, then the newest.
type ExternalPRView struct {
	ExternalObs
	Review    PRReview
	HasReview bool
	Scan      ExternalScanState
}

// ExternalPRs lists open outside pull requests of enabled watches, with
// Frosty's own PRs excluded. Stale rows are included and marked.
func (s *Store) ExternalPRs(ctx context.Context) ([]ExternalPRView, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+externalCols+`, coalesce(sc.scanned_at,''), coalesce(sc.complete,0), coalesce(sc.error,''),
 coalesce(r.id,0), coalesce(r.head_sha,''), coalesce(r.base_sha,''), coalesce(r.status,''), coalesce(r.verdict,'')
 FROM external_prs e JOIN watches w ON w.repo=e.repo AND w.enabled=1
 LEFT JOIN external_pr_scans sc ON sc.repo=e.repo
 LEFT JOIN pr_reviews r ON r.id=(SELECT id FROM pr_reviews WHERE repo=e.repo AND number=e.number
 ORDER BY (head_sha=e.head_sha AND base_sha=e.base_sha) DESC, (head_sha=e.head_sha) DESC, id DESC LIMIT 1)
 WHERE e.state='open' AND`+notOwned+` ORDER BY e.repo,e.number`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExternalPRView
	for rows.Next() {
		var v ExternalPRView
		var o ExternalObs
		var r PRReview
		var scanned time.Time
		args := []any{&o.Repo, &o.Number, &o.Class, &o.AuthorLogin, &o.AuthorType, &o.AuthorID, &o.Draft, &o.HeadSHA, &o.HeadRepo, &o.BaseSHA,
			&o.Title, &o.URL, (*timestamp)(&o.GitHubCreatedAt), (*timestamp)(&o.GitHubUpdatedAt), &o.State, &o.Stale, (*timestamp)(&o.FirstSeen), (*timestamp)(&o.LastSeen),
			(*timestamp)(&scanned), &v.Scan.Complete, &v.Scan.Error, &r.ID, &r.HeadSHA, &r.BaseSHA, &r.Status, &r.Verdict}
		if err := rows.Scan(args...); err != nil {
			return nil, err
		}
		v.ExternalObs, v.Review, v.HasReview, v.Scan.At = o, r, r.ID != 0, scanned
		out = append(out, v)
	}
	return out, rows.Err()
}

// VetCandidates lists open, fresh, non-draft Dependabot PRs of repo whose head
// has no recorded vet and no advisory review of any status, oldest first.
func (s *Store) VetCandidates(ctx context.Context, repo string) ([]ExternalObs, error) {
	return collect(ctx, s, scanExternal, `SELECT `+externalCols+` FROM external_prs e
 WHERE e.repo=? AND e.state='open' AND e.stale=0 AND EXISTS (SELECT 1 FROM watches w WHERE w.repo=e.repo AND w.enabled=1) AND e.draft=0 AND e.class='dependabot' AND lower(e.head_repo)=e.repo AND`+notOwned+`
 AND NOT EXISTS (SELECT 1 FROM dependabot_vets v WHERE v.repo=e.repo AND v.number=e.number AND v.head_sha=e.head_sha)
 AND NOT EXISTS (SELECT 1 FROM pr_reviews r WHERE r.repo=e.repo AND r.number=e.number AND r.head_sha=e.head_sha)
 ORDER BY coalesce((SELECT a.attempted_at FROM dependabot_vet_attempts a WHERE a.repo=e.repo AND a.number=e.number AND a.head_sha=e.head_sha),''), e.first_seen, e.number`, repo)
}

// NoteVetAttempt records that a live revalidation of a head did not authorise
// a review, so the next pass tries other candidates first.
func (s *Store) NoteVetAttempt(ctx context.Context, repo string, number int, head string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO dependabot_vet_attempts(repo,number,head_sha,attempted_at) VALUES(?,?,?,?)
 ON CONFLICT(repo,number,head_sha) DO UPDATE SET attempted_at=excluded.attempted_at`, repo, number, head, stamp(at))
	return err
}

// VetResult says what QueueVet did.
type VetResult int

const (
	VetQueued   VetResult = iota // a review was queued
	VetRecorded                  // this head already had a vet or a review
	VetDeferred                  // no review slot is free; nothing recorded
	VetOwned                     // the PR is one of Frosty's own
	VetPaused                    // the repository has no enabled watch
)

// QueueVet queues one advisory review for a Dependabot head and records the
// once-only ledger row in one transaction. Review carries the live data.
func (s *Store) QueueVet(ctx context.Context, r PRReview) (id int64, res VetResult, err error) {
	if r.Repo == "" || r.Number < 1 || r.HeadSHA == "" {
		return 0, 0, errors.New("incomplete advisory review request")
	}
	if err = ensureRepository(ctx, s.db, r.Repo); err != nil {
		return 0, 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer rollback(tx, &err)
	var n int
	// A paused or removed watch never queues anything on its own.
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM watches WHERE repo=? AND enabled=1`, r.Repo).Scan(&n); err != nil {
		return 0, 0, err
	}
	if n == 0 {
		return 0, VetPaused, nil
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM pull_requests p JOIN tasks t ON t.id=p.task_id WHERE p.repo=? AND p.number=? AND t.external=0`, r.Repo, r.Number).Scan(&n); err != nil {
		return 0, 0, err
	}
	if n > 0 {
		return 0, VetOwned, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT review_id FROM dependabot_vets WHERE repo=? AND number=? AND head_sha=?`, r.Repo, r.Number, r.HeadSHA).Scan(&id)
	if err == nil {
		return id, VetRecorded, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	now := stamp(time.Now())
	err = tx.QueryRowContext(ctx, `SELECT id FROM pr_reviews WHERE repo=? AND number=? AND head_sha=? ORDER BY id DESC LIMIT 1`, r.Repo, r.Number, r.HeadSHA).Scan(&id)
	if err == nil {
		// An earlier review of this head, however it ended, counts.
		if _, err = tx.ExecContext(ctx, `INSERT INTO dependabot_vets(repo,number,head_sha,review_id,queued_at) VALUES(?,?,?,?,?)`, r.Repo, r.Number, r.HeadSHA, id, now); err != nil {
			return 0, 0, err
		}
		return id, VetRecorded, commit(tx, s, &err)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM pr_reviews WHERE status IN ('queued','running','cancelling')`).Scan(&n); err != nil {
		return 0, 0, err
	}
	if n >= MaxActiveReviews {
		return 0, VetDeferred, nil
	}
	if err = tx.QueryRowContext(ctx, `INSERT INTO pr_reviews(repo,number,focus,reviewer,title,body,branch,head_sha,base_sha,status)
 VALUES(?,?,?,?,?,?,?,?,?,'queued') RETURNING id`, r.Repo, r.Number, r.Focus, r.Reviewer, r.Title, r.Body, r.Branch, r.HeadSHA, r.BaseSHA).Scan(&id); err != nil {
		return 0, 0, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO dependabot_vets(repo,number,head_sha,review_id,queued_at) VALUES(?,?,?,?,?)`, r.Repo, r.Number, r.HeadSHA, id, now); err != nil {
		return 0, 0, err
	}
	subject := fmt.Sprintf("%s#%d", r.Repo, r.Number)
	if _, err = insertEvent(ctx, tx, Event{Kind: "delivery.queued.dependabot.review", Subject: subject, Summary: "queued Dependabot advisory review " + subject}); err != nil {
		return 0, 0, err
	}
	return id, VetQueued, commit(tx, s, &err)
}

func commit(tx *sql.Tx, s *Store, err *error) error {
	if e := tx.Commit(); e != nil {
		return e
	}
	s.notify()
	return *err
}

// ExternalPRCounts returns the open outside PRs of enabled watches by class.
func (s *Store) ExternalPRCounts(ctx context.Context) (map[string]int, error) {
	pulls, err := s.ExternalPRs(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, p := range pulls {
		out[p.Class]++
	}
	return out, nil
}
