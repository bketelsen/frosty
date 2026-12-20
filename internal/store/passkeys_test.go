package store

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestPasskeyStorage(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "db"))
	ctx := t.Context()
	k := Passkey{ID: "a", Label: "key", CredentialJSON: "{}"}
	if err := s.AddPasskey(ctx, k); err != nil {
		t.Fatal(err)
	}
	if err := s.AddPasskey(ctx, k); err == nil {
		t.Fatal("overwrote credential")
	}
	keys, err := s.Passkeys(ctx)
	if err != nil || len(keys) != 1 || keys[0].CreatedAt.IsZero() || keys[0].LastUsedAt != nil {
		t.Fatal("read passkeys", err)
	}
	if err = s.RemovePasskey(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err = s.UsePasskey(ctx, "a", "{}"); err == nil {
		t.Fatal("updated deleted credential")
	}
}

func TestHumanMigrationKeepsTrackedPRs(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "slice5.db")
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	old := Store{db: db}
	for i, file := range []string{"0001_core.sql", "0002_github.sql", "0003_memory.sql", "0004_delivery.sql", "0005_publish.sql"} {
		if err = old.applyMigration(ctx, i+1, file); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`INSERT INTO batches VALUES(1,'digest','approved','','','');
 INSERT INTO tasks(id,batch_id,position,name,repo,plan_json,plan_digest,status,budget,created_at,updated_at) VALUES(1,1,1,'title','a/b','{}','digest','your_review',4,'','');
 INSERT INTO pull_requests VALUES(1,'a/b',42,'url','branch','head','main','open',1,'passed','','[]','','');
 INSERT INTO targets VALUES('a/b','main','test','a/a','b/b',4,'');`); err != nil {
		t.Fatal(err)
	}
	st := openStore(t, path)
	p, ok, err := st.PRByTask(ctx, 1)
	if err != nil || !ok || p.Number != 42 || p.HeadSHA != "head" {
		t.Fatal(p, ok, err)
	}
	target, ok, err := st.Target(ctx, "a/b")
	if err != nil || !ok || target.MergeMethod != "" {
		t.Fatal(target, ok, err)
	}
	row, err := st.StartApproval(ctx, Approval{Kind: "approve_merge", Binding: p.HeadSHA})
	if err != nil {
		t.Fatal(err)
	}
	p.Draft = false
	if err = st.RecordPRDecision(ctx, p, &MergeWait{ApprovalID: row, Head: p.HeadSHA, BaseSHA: "base", Method: "squash", StartedAt: time.Now(), WorkflowSince: time.Now()}); err != nil {
		t.Fatal(err)
	}
}
