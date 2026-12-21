package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var repoTables = []string{"drafts", "tasks", "pull_requests", "findings", "snapshots", "targets", "watches", "pr_reviews", "reruns"}

// legacyDB builds a database at the version before the repositories migration.
func legacyDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec("CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	old := Store{db: db}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	// The database stops just before the repositories migration; later
	// migrations are applied when the test opens the store.
	cut := slices.IndexFunc(entries, func(e fs.DirEntry) bool { return e.Name() == "0017_repositories.sql" })
	if cut < 0 {
		t.Fatal("repositories migration not found")
	}
	for i, file := range entries[:cut] {
		if err := old.applyMigration(t.Context(), i+1, file.Name()); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func counts(t *testing.T, db *sql.DB) map[string]int {
	t.Helper()
	m := map[string]int{}
	for _, tb := range repoTables {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + tb).Scan(&n); err != nil {
			t.Fatal(err)
		}
		m[tb] = n
	}
	return m
}

func TestRepositoriesMigrationSeedsFromExistingRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seed.db")
	db := legacyDB(t, path)
	mustExec(t, db, `INSERT INTO batches VALUES(1,'digest','approved','','','');
 INSERT INTO tasks(id,batch_id,position,name,repo,plan_json,plan_digest,status,budget,created_at,updated_at)
 VALUES(1,1,1,'n','acme/app','{}','d','queued',4,'','');
 INSERT INTO findings(key,repo,title,problem,source_url,status,created_at,updated_at) VALUES('k','acme/lib','t','p','','open','','');
 INSERT INTO watches(repo,updated_at) VALUES('acme/lib','')`)
	before := counts(t, db)
	s := openStore(t, path)
	rows, err := s.db.Query("SELECT full_name,criticality,lifecycle,priority FROM repositories ORDER BY full_name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var a, b, c, d string
		if err := rows.Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{a, b, c, d}, ","))
	}
	want := []string{"acme/app,unset,unset,unset", "acme/lib,unset,unset,unset"}
	if !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	if after := counts(t, s.db); !reflect.DeepEqual(before, after) {
		t.Fatal(before, after)
	}
}

type fk struct{ Table, From, To, OnUpdate, OnDelete string }

func shape(t *testing.T, db *sql.DB, table string) (cols string, idx []string, fks map[fk]bool, triggers []string) {
	t.Helper()
	rows, err := db.Query("SELECT name,type,\"notnull\",dflt_value,pk,hidden FROM pragma_table_xinfo(?)", table)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n, ty string
		var nn, pk, hid int
		var d sql.NullString
		if err := rows.Scan(&n, &ty, &nn, &d, &pk, &hid); err != nil {
			t.Fatal(err)
		}
		cols += fmt.Sprint(n, ty, nn, d, pk, hid, ";")
	}
	rows.Close()
	collect := func(q string, f func(*sql.Rows)) {
		r, err := db.Query(q, table)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for r.Next() {
			f(r)
		}
	}
	collect("SELECT name FROM pragma_index_list(?) ORDER BY name", func(r *sql.Rows) {
		var n string
		r.Scan(&n)
		idx = append(idx, n)
	})
	fks = map[fk]bool{}
	collect(`SELECT "table","from","to",on_update,on_delete FROM pragma_foreign_key_list(?)`, func(r *sql.Rows) {
		var f fk
		r.Scan(&f.Table, &f.From, &f.To, &f.OnUpdate, &f.OnDelete)
		fks[f] = true
	})
	collect("SELECT name FROM sqlite_master WHERE type='trigger' AND tbl_name=? ORDER BY name", func(r *sql.Rows) {
		var n string
		r.Scan(&n)
		triggers = append(triggers, n)
	})
	return
}

func TestRepositoriesMigrationKeepsEachTableShape(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shape.db")
	db := legacyDB(t, path)
	type sh struct {
		cols string
		idx  []string
		fks  map[fk]bool
		trg  []string
	}
	before := map[string]sh{}
	for _, tb := range repoTables {
		var x sh
		x.cols, x.idx, x.fks, x.trg = shape(t, db, tb)
		before[tb] = x
	}
	s := openStore(t, path)
	for _, tb := range repoTables {
		if tb == "findings" {
			// Migration 0022 moved findings.repo into finding_scopes;
			// TestFindingsGainScopes covers that rebuild.
			continue
		}
		cols, idx, fks, trg := shape(t, s.db, tb)
		b := before[tb]
		if cols != b.cols {
			t.Errorf("%s columns changed:\n%s\n%s", tb, b.cols, cols)
		}
		if !reflect.DeepEqual(idx, b.idx) {
			t.Errorf("%s indexes %v -> %v", tb, b.idx, idx)
		}
		want := map[fk]bool{{"repositories", "repo", "full_name", "NO ACTION", "NO ACTION"}: true}
		for k := range b.fks {
			want[k] = true
		}
		if !reflect.DeepEqual(fks, want) {
			t.Errorf("%s foreign keys %v, want %v", tb, fks, want)
		}
		if !reflect.DeepEqual(trg, b.trg) {
			t.Errorf("%s triggers %v -> %v", tb, b.trg, trg)
		}
	}
}

func TestRetireQuestionTriggerSurvivesRebuild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trigger.db")
	db := legacyDB(t, path)
	mustExec(t, db, `INSERT INTO batches VALUES(1,'digest','approved','','','');
 INSERT INTO tasks(id,batch_id,position,name,repo,plan_json,plan_digest,status,budget,created_at,updated_at)
 VALUES(1,1,1,'n','acme/app','{}','d','question',4,'','')`)
	mustExec(t, db, `INSERT INTO questions(task_id,run_id,stage_id,prompt_id,kind,message,sub_questions,status,resume_status) VALUES(1,'r','s','p','free_text','m','[]','open','running')`)
	s := openStore(t, path)
	mustExec(t, s.db, "UPDATE tasks SET status='running' WHERE id=1")
	var st string
	if err := s.db.QueryRow("SELECT status FROM questions WHERE task_id=1").Scan(&st); err != nil || st != "withdrawn" {
		t.Fatal(st, err)
	}
}

func TestWritesRegisterUnknownRepositories(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "w.db"))
	ctx := t.Context()
	one := 1
	cases := map[string]func(repo string) error{
		"finding": func(r string) error {
			_, err := s.SaveFinding(ctx, FindingInput{Key: "k-" + r, Repo: r, Title: "t", Problem: "p"})
			return err
		},
		"watch": func(r string) error { _, err := s.SaveWatch(ctx, WatchInput{Repo: r, EveryHours: &one}); return err },
		"target": func(r string) error {
			return s.SaveTarget(ctx, Target{Repo: r, BaseBranch: "main", Check: "true", Coder: "a/b", Reviewer: "c/d", Budget: 2})
		},
		"draft": func(r string) error {
			return s.SaveDraft(ctx, Draft{Name: "d-" + r, Repo: r, BaseBranch: "main", Spec: "s", Check: "true", Coder: "a/b", Reviewer: "c/d", Budget: 2})
		},
		"batch": func(r string) error {
			_, err := s.CreateBatch(ctx, "digest-"+r, []Task{{Name: "n", Repo: r, PlanJSON: "{}", PlanDigest: "x", Budget: 2}})
			return err
		},
		"snapshot": func(r string) error {
			return s.SaveSnapshot(ctx, Snapshot{ID: "snap-" + r, Repo: r, ObservedAt: time.Now()}, nil)
		},
		"review": func(r string) error {
			_, err := s.QueuePRReview(ctx, PRReview{Repo: r, Number: 1, Focus: "f", Reviewer: "a/b", Title: "t", Body: "b", Branch: "br", HeadSHA: "h", BaseSHA: "b"})
			return err
		},
		"adopt": func(r string) error {
			_, err := s.AdoptExternalPR(ctx, ExternalPR{Repo: r, Title: "t", URL: "u", Branch: "br", BaseBranch: "main", Head: "h", MergeBase: "m", Number: 1}, "owner")
			return err
		},
	}
	n := 0
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			n++
			repo := fmt.Sprintf("new/repo-%d", n)
			if err := call(repo); err != nil {
				t.Fatal(err)
			}
			var c, l, p string
			if err := s.db.QueryRow("SELECT criticality,lifecycle,priority FROM repositories WHERE full_name=?", repo).Scan(&c, &l, &p); err != nil {
				t.Fatal(err)
			}
			if c != "unset" || l != "unset" || p != "unset" {
				t.Fatal(c, l, p)
			}
		})
	}
}

func TestRepositoryNamesAreChecked(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "n.db"))
	ctx := context.Background()
	for _, bad := range []string{"nope", "a/b/c"} {
		if err := ensureRepository(ctx, s.db, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, name := range []string{"acme/app", "Acme/App"} {
		if err := ensureRepository(ctx, s.db, name); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM repositories").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := s.db.Exec(`INSERT INTO findings(key,title,problem,source_url,status,created_at,updated_at) VALUES('k','t','p','','open','','')`); err != nil {
		t.Fatal(err)
	}
	_, err := s.db.Exec(`INSERT INTO finding_scopes(finding_key,kind,repo) VALUES('k','repository','unknown/repo')`)
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO webhook_deliveries(delivery_id,received_at,event,repo) VALUES('d1','','push','unknown/repo')`); err != nil {
		t.Fatal(err)
	}
}
