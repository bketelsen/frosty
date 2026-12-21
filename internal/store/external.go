package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/redact"
)

// ErrFrostyPR is returned when a pull request that Frosty created is offered
// for the external-PR path. Its own page and task already decide it.
var ErrFrostyPR = errors.New("pull request was created by Frosty")

// ExternalPR is what the owner saw of a pull request Frosty did not create.
// MergeBase is the commit the branch forked from; it plays the part of the
// approved base that Frosty's own tasks record in their plan.
type ExternalPR struct {
	Repo, Title, URL, Branch, BaseBranch, Head, MergeBase string
	Number                                                int
	Draft                                                 bool
}

// AdoptExternalPR records the pull request as an external task in
// your_review with passed checks at Head, and returns the task ID. The
// caller has already established, from live GitHub state, that the head is
// approved by an advisory review and that its checks are green. Adopting a
// PR whose merge wait is running changes nothing. A PR created by Frosty is
// refused.
func (s *Store) AdoptExternalPR(ctx context.Context, e ExternalPR, by string) (int64, error) {
	repo, err := repository(e.Repo)
	if err != nil {
		return 0, err
	}
	if e.Head == "" || e.MergeBase == "" || e.Number < 1 || e.Branch == "" || e.BaseBranch == "" {
		return 0, errors.New("incomplete external pull request")
	}
	plan, err := json.Marshal(map[string]string{"base_sha": e.MergeBase})
	if err != nil {
		return 0, err
	}
	title := strings.Join(strings.Fields(redact.Scrub(e.Title)), " ")
	var id int64
	err = s.deliveryWrite(ctx, "tracked external PR", func(tx *sql.Tx) (string, error) {
		now := stamp(time.Now())
		var external bool
		var status string
		err := tx.QueryRowContext(ctx, `SELECT p.task_id,t.external,t.status FROM pull_requests p JOIN tasks t ON t.id=p.task_id
 WHERE p.repo=? AND p.number=?`, repo, e.Number).Scan(&id, &external, &status)
		pr := PR{Repo: repo, Number: e.Number, URL: e.URL, Branch: e.Branch, HeadSHA: e.Head, BaseBranch: e.BaseBranch,
			State: "open", Draft: e.Draft, CIState: "passed", CISummary: "CI passed"}
		switch {
		case errors.Is(err, sql.ErrNoRows):
			var batch int64
			if err = tx.QueryRowContext(ctx, `INSERT INTO batches(digest,status,created_at,decided_at,decided_by) VALUES(?,'approved',?,?,?) RETURNING id`,
				fmt.Sprintf("external:%s#%d@%s", repo, e.Number, e.Head), now, now, by).Scan(&batch); err != nil {
				return "", err
			}
			if err = ensureRepository(ctx, tx, repo); err != nil {
				return "", err
			}
			err = tx.QueryRowContext(ctx, `INSERT INTO tasks(batch_id,position,name,title,repo,plan_json,plan_digest,status,budget,created_at,updated_at,external)
 VALUES(?,1,?,?,?,?, '','your_review',1,?,?,1) RETURNING id`, batch, fmt.Sprintf("%s#%d", repo, e.Number), title, repo, string(plan), now, now).Scan(&id)
			if err != nil {
				return "", err
			}
		case err != nil:
			return "", err
		case !external:
			return "", ErrFrostyPR
		case status == "merging":
			return fmt.Sprint(id), nil
		default:
			if err = changed(tx.ExecContext(ctx, `UPDATE tasks SET status='your_review',title=?,plan_json=?,error='',updated_at=?,finished_at='' WHERE id=?`,
				title, string(plan), now, id)); err != nil {
				return "", err
			}
		}
		pr.TaskID = id
		if _, err = tx.ExecContext(ctx, "DELETE FROM merge_waits WHERE task_id=?", id); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s#%d", repo, e.Number), savePR(ctx, tx, pr)
	})
	return id, err
}
