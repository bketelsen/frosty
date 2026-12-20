package store

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSavePRRoundTrip(t *testing.T) {
	s, ctx := deliveryStore(t), t.Context()
	b, err := s.CreateBatch(ctx, "abc", []Task{{Repo: "o/r", Name: "task"}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	p := PR{TaskID: tasks[0].ID, Repo: "O/R", Number: 7, Branch: "frosty/abc", HeadSHA: "head", BaseBranch: "main", URL: "https://example.org/pull/7", State: "open", Draft: true, CIState: "pending", CISummary: "waiting", CreatedAt: time.Now().UTC().Add(-time.Hour)}
	if err = s.SavePR(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.PRByNumber(ctx, "O/R", 7)
	p.Repo = "o/r"
	p.UpdatedAt = got.UpdatedAt
	if err != nil || !ok || p != got || !p.UpdatedAt.After(p.CreatedAt) {
		t.Fatal(got, err)
	}
	open, err := s.OpenPRs(ctx)
	if err != nil || !reflect.DeepEqual(open, []PR{p}) {
		t.Fatal(open, err)
	}
	p.State = "closed"
	p.CIState = "failed"
	if err = s.SavePR(ctx, p); err != nil {
		t.Fatal(err)
	}
	got, ok, err = s.PRByTask(ctx, p.TaskID)
	p.UpdatedAt = got.UpdatedAt
	if err != nil || !ok || got != p {
		t.Fatal(got, err)
	}
	if open, err = s.OpenPRs(ctx); err != nil || len(open) != 0 {
		t.Fatal(open, err)
	}
	if _, ok, err = s.PRByTask(ctx, 999); err != nil || ok {
		t.Fatal(ok, err)
	}
}

func TestPublishMigrationKeepsSliceFourEvidence(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	original := Store{db: db}
	for i, file := range []string{"0001_core.sql", "0002_github.sql", "0003_memory.sql", "0004_delivery.sql"} {
		if err = original.applyMigration(ctx, i+1, file); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`INSERT INTO batches(id,digest,status,created_at) VALUES(5,'hash','approved','');
 INSERT INTO tasks(id,batch_id,position,name,repo,plan_json,plan_digest,status,budget,created_at,updated_at) VALUES(87,5,1,'title','o/r','{}','digest','reviewed',4,'','');
 INSERT INTO steps(id,task_id,name,round,try,stageflow_task_id,run_id,checkout,status,attempts,started_at,finished_at,outcome)
 VALUES(92,87,'review',1,1,'task','run','checkout','succeeded',1,'','','receipt')`); err != nil {
		t.Fatal(err)
	}
	st := openStore(t, path)
	task, err := st.Task(ctx, 87)
	if err != nil || task.Status != "reviewed" || task.BatchID != 5 {
		t.Fatal(task, err)
	}
	steps, err := st.Steps(ctx, 87)
	if err != nil || len(steps) != 1 || steps[0].ID != 92 || steps[0].Outcome != "receipt" {
		t.Fatal(steps, err)
	}
	if _, err = st.SaveStep(ctx, Step{TaskID: 87, Name: "publish"}); err != nil {
		t.Fatal(err)
	}
	if _, err = st.SaveStep(ctx, Step{TaskID: 999, Name: "ci"}); err == nil {
		t.Fatal("lost foreign key constraint")
	}
}
