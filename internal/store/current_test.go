package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestCurrentMigrationPreservesAuthorizedMerge(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "slice6.db")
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
	for i, file := range entries[:6] {
		if err := old.applyMigration(ctx, i+1, file.Name()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`INSERT INTO batches VALUES(1,'digest','approved','','','');
 INSERT INTO drafts VALUES('legacy','a/b','main','spec','true','a/c','b/r',4,'','');
 INSERT INTO tasks(id,batch_id,position,name,repo,plan_json,plan_digest,status,budget,created_at,updated_at,candidate)
 VALUES(1,1,1,'title','a/b','{}','digest','merging',4,'','','head');
 INSERT INTO pull_requests VALUES(1,'a/b',42,'url','branch','head','main','open',0,'pending','','[]','','');
 INSERT INTO approvals VALUES(2,'approve_merge','["1"]','head','owner','node','credential','done','');
 INSERT INTO merge_waits VALUES(1,2,'head','base','squash','2026-12-19T02:00:00Z','2026-12-19T02:00:01Z');`); err != nil {
		t.Fatal(err)
	}
	s := openStore(t, path)
	drafts, err := s.Drafts(ctx)
	if err != nil || len(drafts) != 1 || drafts[0].Name != "legacy" || drafts[0].Title != "" {
		t.Fatal(drafts, err)
	}
	task, err := s.Task(ctx, 1)
	if err != nil || task.Title != "" || task.Name != "title" {
		t.Fatal(task, err)
	}
	if err := s.BeginUpdate(ctx, 1, Replay{Kind: "already_included", Old: "head", Base: "base"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.SendBack(ctx, 1, "head", "change"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	wait, found, err := s.MergeWait(ctx, 1)
	if err != nil || !found || wait.ApprovalID != 2 || wait.Head != "head" || wait.Method != "squash" {
		t.Fatal(wait, err)
	}
	var violations int
	if err := s.db.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil || violations != 0 {
		t.Fatal(violations, err)
	}
}
