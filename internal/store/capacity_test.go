package store

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// seedTasks creates approved tasks and forces each into the given status.
func seedTasks(t *testing.T, s *Store, specs []struct {
	repo, status string
	external     bool
}) []int64 {
	t.Helper()
	ctx := t.Context()
	var tasks []Task
	for range specs {
		tasks = append(tasks, Task{Repo: "x/x"})
	}
	b, err := s.CreateBatch(ctx, "d", tasks)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	all, err := s.TasksByStatus(ctx)
	if err != nil || len(all) != len(specs) {
		t.Fatal(err, len(all))
	}
	var ids []int64
	for i, sp := range specs {
		if err = ensureRepository(ctx, s.db, sp.repo); err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.ExecContext(ctx, "UPDATE tasks SET repo=?,status=?,external=?,error='sk-secret',plan_json='{\"spec\":\"PRIVATE-MARKER\"}' WHERE id=?", sp.repo, sp.status, sp.external, all[i].ID); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, all[i].ID)
	}
	return ids
}

func seedReview(t *testing.T, s *Store, repo string, number int, status string) {
	t.Helper()
	id, err := s.QueuePRReview(t.Context(), PRReview{Repo: repo, Number: number, HeadSHA: "abc", Reviewer: "PRIVATE-MARKER", Title: "PRIVATE-MARKER"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.ExecContext(t.Context(), "UPDATE pr_reviews SET status=?,run_id='run-secret' WHERE id=?", status, id); err != nil {
		t.Fatal(err)
	}
}

type spec = struct {
	repo, status string
	external     bool
}

func TestObserveCapacityCountsLikeAdmission(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	ids := seedTasks(t, s, []spec{
		{"a/a", "running", false}, {"a/a", "publishing", false}, {"a/a", "updating", false}, {"a/a", "question", false},
		{"b/b", "running", true},                          // external still occupies
		{"b/b", "queued", false}, {"b/b", "queued", true}, // queued owned counts, external not
		{"c/c", "ci", false}, {"c/c", "merging", false}, {"c/c", "your_review", false}, // no slot
		{"c/c", "merged", false}, {"c/c", "withdrawn", false}, {"c/c", "closed", false}, {"c/c", "denied", false},
		{"d/d", "ci", false}, // reserved refresh while waiting
		{"a/a", "updating", false},
	})
	seedReview(t, s, "e/e", 1, "running")
	seedReview(t, s, "e/e", 2, "cancelling")
	seedReview(t, s, "f/f", 3, "queued")
	seedReview(t, s, "f/f", 4, "done")
	seedReview(t, s, "f/f", 5, "cancelled")

	// ids[14] is a waiting refresh; ids[15] is updating and also reserved: counted once.
	c, err := s.ObserveCapacity(ctx, []int64{ids[14], ids[15], ids[2]})
	if err != nil {
		t.Fatal(err)
	}
	// a/a: running, publishing, updating, question, updating = 5; b/b external running = 1; d/d reserved = 1; e/e reviews = 2
	if c.Occupied != 9 {
		t.Fatal(c.Occupied)
	}
	wantRepos := []RepoCapacity{{"a/a", 5}, {"b/b", 1}, {"c/c", 0}, {"d/d", 1}, {"e/e", 2}, {"f/f", 0}}
	if !reflect.DeepEqual(c.Repos, wantRepos) {
		t.Fatal(c.Repos)
	}
	wantTasks := map[string]int{"running": 1, "publishing": 1, "updating": 2, "question": 1, "queued": 1, "ci": 2, "merging": 1, "your_review": 1}
	if !reflect.DeepEqual(c.Tasks, wantTasks) {
		t.Fatal(c.Tasks)
	}
	if !reflect.DeepEqual(c.Reviews, map[string]int{"running": 1, "cancelling": 1, "queued": 1}) {
		t.Fatal(c.Reviews)
	}

	// Admission agrees: with limit == occupied nothing starts; one more slot admits one.
	if _, ok, err := s.NextDeliveryWithRefresh(ctx, 9, 9, false, []int64{ids[14], ids[15], ids[2]}); err != nil || ok {
		t.Fatal("admitted beyond observed occupancy", ok, err)
	}
	if task, ok, err := s.NextDeliveryWithRefresh(ctx, 10, 9, false, []int64{ids[14], ids[15], ids[2]}); err != nil || !ok || task.Repo != "b/b" {
		t.Fatal("did not admit at observed free slot", ok, err)
	}
}

func TestObserveCapacityWritesNothingAndHidesPrivateFields(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	seedTasks(t, s, []spec{{"a/a", "running", false}, {"a/a", "queued", false}})
	seedReview(t, s, "a/a", 1, "running")
	dump := func() string {
		var out string
		rows, err := s.db.QueryContext(ctx, "SELECT id||status||updated_at FROM tasks UNION ALL SELECT id||status||started_at FROM pr_reviews")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out += v + ";"
		}
		return out
	}
	before := dump()
	c, err := s.ObserveCapacity(ctx, nil)
	if err != nil || before != dump() {
		t.Fatal(err)
	}
	if got := fmtAll(c); contains(got, "PRIVATE-MARKER", "sk-secret", "run-secret") {
		t.Fatal(got)
	}
}

func TestObserveCapacityKeepsUnexpectedStatusVisible(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	ids := seedTasks(t, s, []spec{{"a/a", "queued", false}})
	// Bypass the CHECK constraint the way a future or corrupt row would.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(ctx, "PRAGMA ignore_check_constraints=ON"); err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(ctx, "UPDATE tasks SET status='Weird Status!' WHERE id=?", ids[0])
	conn.ExecContext(ctx, "PRAGMA ignore_check_constraints=OFF")
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.ObserveCapacity(ctx, nil)
	if err != nil || c.Tasks[UnrecognizedStatus] != 1 {
		t.Fatal(c, err)
	}
	// A credential-shaped status must not become a key either.
	secret := "ghp_" + strings.Repeat("a", 30)
	conn, _ = s.db.Conn(ctx)
	conn.ExecContext(ctx, "PRAGMA ignore_check_constraints=ON")
	_, err = conn.ExecContext(ctx, "UPDATE tasks SET status=? WHERE id=?", secret, ids[0])
	conn.ExecContext(ctx, "PRAGMA ignore_check_constraints=OFF")
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	c, err = s.ObserveCapacity(ctx, nil)
	if err != nil || c.Tasks[UnrecognizedStatus] != 1 || strings.Contains(fmtAll(c), "ghp_") {
		t.Fatal(c, err)
	}
}

func fmtAll(c Capacity) string { return fmt.Sprintf("%+v", c) }

func contains(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
