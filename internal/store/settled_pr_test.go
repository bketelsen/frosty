package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func settledPRSeed(t *testing.T, s *Store, head, ci string) {
	t.Helper()
	ctx := t.Context()
	b, err := s.CreateBatch(ctx, "digest", []Task{{Repo: "o/r", Name: "task", Budget: 3}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := s.SavePR(ctx, PR{TaskID: tasks[0].ID, Repo: "o/r", Number: 7, URL: "u", Branch: "b", HeadSHA: head, BaseBranch: "main", State: "open", CIState: ci, CISummary: "stored", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE pull_requests SET failures='[{"Name":"x"}]' WHERE number=7`); err != nil {
		t.Fatal(err)
	}
}

func settledPRRow(t *testing.T, s *Store) (state, head, ci, summary, failures string) {
	t.Helper()
	err := s.db.QueryRow(`SELECT state,head_sha,ci_state,ci_summary,failures FROM pull_requests WHERE number=7`).Scan(&state, &head, &ci, &summary, &failures)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestSettledPRCloseNotice(t *testing.T) {
	for _, tc := range []struct {
		name, ci, head, wantHead, wantCI, wantSummary, wantFailures string
		merged                                                      bool
	}{
		{"different head", "failed", "new", "new", "pending", CINotRecorded, "[]", true},
		{"same head passed", "passed", "old", "old", "passed", "stored", `[{"Name":"x"}]`, true},
		{"same head failed", "failed", "old", "old", "failed", "stored", `[{"Name":"x"}]`, false},
		{"same head pending", "pending", "old", "old", "pending", CINotRecorded, "[]", true},
		{"empty head passed", "passed", "", "old", "passed", "stored", `[{"Name":"x"}]`, true},
		{"empty head pending", "pending", "", "old", "pending", CINotRecorded, "[]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := deliveryStore(t)
			settledPRSeed(t, s, "old", tc.ci)
			if err := s.ApplyPRNotice(t.Context(), "o/r", 7, "closed", tc.head, tc.merged); err != nil {
				t.Fatal(err)
			}
			state, head, ci, summary, failures := settledPRRow(t, s)
			wantState := "closed"
			if tc.merged {
				wantState = "merged"
			}
			if state != wantState || head != tc.wantHead || ci != tc.wantCI || summary != tc.wantSummary || failures != tc.wantFailures {
				t.Fatal(state, head, ci, summary, failures)
			}
		})
	}
}

func TestSettledPRDuplicateCloseChangesNothing(t *testing.T) {
	s := deliveryStore(t)
	settledPRSeed(t, s, "old", "failed")
	if err := s.ApplyPRNotice(t.Context(), "o/r", 7, "closed", "new", true); err != nil {
		t.Fatal(err)
	}
	var before [5]string
	before[0], before[1], before[2], before[3], before[4] = settledPRRow(t, s)
	if err := s.ApplyPRNotice(t.Context(), "o/r", 7, "closed", "other", false); err != nil {
		t.Fatal(err)
	}
	var after [5]string
	after[0], after[1], after[2], after[3], after[4] = settledPRRow(t, s)
	if before != after {
		t.Fatal(before, after)
	}
}

func TestSettledPRMigration(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "settled.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	old := Store{db: db}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	idx := -1
	for i, e := range entries {
		if e.Name() == "0016_settled_pr_ci.sql" {
			idx = i
		}
	}
	if idx < 0 {
		t.Fatal("migration missing")
	}
	text, err := migrations.ReadFile("migrations/0016_settled_pr_ci.sql")
	if err != nil || !strings.Contains(string(text), CINotRecorded) {
		t.Fatal("migration text differs from CINotRecorded", err)
	}
	for i, file := range entries[:idx] {
		if err := old.applyMigration(ctx, i+1, file.Name()); err != nil {
			t.Fatal(err)
		}
	}
	rows := []struct {
		n             int
		state, ci     string
		wantCI, wantS string
		wantF         string
	}{
		{1, "merged", "pending", "pending", CINotRecorded, "[]"},
		{2, "closed", "pending", "pending", CINotRecorded, "[]"},
		{3, "merged", "failed", "pending", CINotRecorded, "[]"},
		{4, "closed", "failed", "failed", "old", `[{"Name":"x"}]`},
		{5, "merged", "passed", "passed", "old", `[{"Name":"x"}]`},
		{6, "closed", "passed", "passed", "old", `[{"Name":"x"}]`},
		{7, "open", "pending", "pending", "old", `[{"Name":"x"}]`},
		{8, "open", "failed", "failed", "old", `[{"Name":"x"}]`},
	}
	if _, err = db.Exec(`INSERT INTO batches VALUES(1,'digest','approved','','','')`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err = db.Exec(`INSERT INTO tasks(id,batch_id,position,name,repo,plan_json,plan_digest,status,budget,created_at,updated_at,candidate)
 VALUES(?,1,?,'title','a/b','{}','digest','merged',4,'','','head')`, r.n, r.n); err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`INSERT INTO pull_requests VALUES(?,'a/b',?,'url','branch','stale','main',?,0,?,'old','[{"Name":"x"}]','','',0)`, r.n, r.n, r.state, r.ci); err != nil {
			t.Fatal(err)
		}
	}
	s := openStore(t, path)
	for _, r := range rows {
		var ci, sum, f, head string
		if err := s.db.QueryRow("SELECT ci_state,ci_summary,failures,head_sha FROM pull_requests WHERE number=?", r.n).Scan(&ci, &sum, &f, &head); err != nil {
			t.Fatal(err)
		}
		if ci != r.wantCI || sum != r.wantS || f != r.wantF || head != "stale" {
			t.Errorf("row %d: %s %s %s %s", r.n, ci, sum, f, head)
		}
	}
}
