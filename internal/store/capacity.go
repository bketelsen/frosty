package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
)

// Capacity is one read-only observation of worker slot use and delivery
// counts. It carries no task text, errors, run IDs or credentials.
type Capacity struct {
	// Occupied counts slots exactly as admission does (occupiedSlots), so
	// external occupants count. It is not clamped to any limit.
	Occupied int
	// Tasks counts nonterminal owned (not external) tasks by status.
	Tasks map[string]int
	// Reviews counts live advisory reviews by status.
	Reviews map[string]int
	// Repos lists, sorted, repositories with an occupied slot or with
	// active or queued owned work.
	Repos []RepoCapacity
}

type RepoCapacity struct {
	Repo     string
	Occupied int
}

// UnrecognizedStatus replaces a status value that is not a short lowercase
// word, so a corrupt row stays visible without echoing arbitrary text.
const UnrecognizedStatus = "unrecognized"

// knownStatuses is the closed set of statuses the schema allows for tasks and
// reviews. Anything else is reported as UnrecognizedStatus, so a corrupt row
// stays counted but its text (possibly a credential) is never emitted.
var knownStatuses = map[string]bool{}

func init() {
	for _, st := range []string{"awaiting_approval", "queued", "running", "reviewed", "needs_scope", "budget_exhausted",
		"withdrawn", "denied", "error", "publishing", "ci", "your_review", "ci_failed", "publish_refused", "stale_base",
		"merged", "closed", "approved", "merging", "updating", "question", "expired", "done", "cancelling", "cancelled"} {
		knownStatuses[st] = true
	}
}

// ObserveCapacity reads Capacity in one SELECT, hence one snapshot, and never
// writes or claims work. refreshing is the scheduler's reserved refresh IDs,
// passed the same way admission passes them. It reuses occupiedSlots so the
// occupancy rule has one implementation.
func (s *Store) ObserveCapacity(ctx context.Context, refreshing []int64) (Capacity, error) {
	reservations, err := json.Marshal(refreshing)
	if err != nil {
		return Capacity{}, err
	}
	rows, err := s.db.QueryContext(ctx, occupiedSlots+`
 SELECT 'slot', '', repo, count(*) FROM busy GROUP BY repo
 UNION ALL SELECT 'task', status, repo, count(*) FROM tasks
  WHERE external=0 AND status NOT IN ('merged','closed','withdrawn','denied','expired') GROUP BY status, repo
 UNION ALL SELECT 'review', status, repo, count(*) FROM pr_reviews
  WHERE status NOT IN ('done','error','cancelled') GROUP BY status, repo`, string(reservations))
	if err != nil {
		return Capacity{}, err
	}
	defer rows.Close()
	c := Capacity{Tasks: map[string]int{}, Reviews: map[string]int{}}
	repos := map[string]int{}
	for rows.Next() {
		var kind, status, repo string
		var n int
		if err := rows.Scan(&kind, &status, &repo, &n); err != nil {
			return Capacity{}, err
		}
		if !knownStatuses[status] && kind != "slot" {
			status = UnrecognizedStatus
		}
		switch kind {
		case "slot":
			c.Occupied += n
			repos[repo] += n
		case "task":
			c.Tasks[status] += n
			repos[repo] += 0
		case "review":
			c.Reviews[status] += n
			repos[repo] += 0
		default:
			return Capacity{}, fmt.Errorf("unexpected capacity row %q", kind)
		}
	}
	if err := rows.Err(); err != nil {
		return Capacity{}, err
	}
	for repo, n := range repos {
		c.Repos = append(c.Repos, RepoCapacity{Repo: repo, Occupied: n})
	}
	sort.Slice(c.Repos, func(i, j int) bool { return c.Repos[i].Repo < c.Repos[j].Repo })
	return c, nil
}
