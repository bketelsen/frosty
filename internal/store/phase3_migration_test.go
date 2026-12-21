package store

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// rowStrings returns the first column of every row, as text.
func rowStrings(t *testing.T, s *Store, q string, args ...any) []string {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func hasColumn(t *testing.T, s *Store, table, column string) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM pragma_table_info(?) WHERE name=?", table, column).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func noForeignKeyProblems(t *testing.T, s *Store) {
	t.Helper()
	var problems int
	if err := s.db.QueryRowContext(t.Context(), "SELECT count(*) FROM pragma_foreign_key_check").Scan(&problems); err != nil {
		t.Fatal(err)
	}
	if problems != 0 {
		t.Fatalf("foreign_key_check found %d problems", problems)
	}
}

// mustFail runs q and fails the test unless it errors with a message
// containing want.
func mustFail(t *testing.T, s *Store, want, q string, args ...any) {
	t.Helper()
	_, err := s.db.ExecContext(t.Context(), q, args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("%s: error = %v, want it to contain %q", q, err, want)
	}
}

func TestFindingsGainScopes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db := migratedThrough(t, path, "0021_notes_to_memories.sql")
	const at = "2026-12-20T10:00:00.000000000Z"
	for _, r := range []string{"o/app", "o/lib"} {
		mustExec(t, db, "INSERT INTO repositories(full_name,created_at,updated_at) VALUES(?,?,?)", r, at, at)
	}
	mustExec(t, db, `INSERT INTO findings(key,repo,title,problem,source_url,status,defer_reason,revisit_when,resolution,created_at,updated_at)
 VALUES('f1','o/app','T1','P1','https://example.test/1','deferred','later','when x','',?,?)`, at, at)
	mustExec(t, db, `INSERT INTO findings(key,repo,title,problem,source_url,status,defer_reason,revisit_when,resolution,created_at,updated_at)
 VALUES('f2','o/lib','T2','P2','https://example.test/2','resolved','','','fixed',?,?)`, at, at)
	mustExec(t, db, `INSERT INTO initiatives(key,title,summary,done_when,status,position,created_at,updated_at)
 VALUES('i1','I','S','D','proposed',1,?,?)`, at, at)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s := openStore(t, path)
	if got := rowStrings(t, s, "SELECT finding_key||'|'||kind||'|'||coalesce(repo,'') FROM finding_scopes ORDER BY 1"); !slices.Equal(got, []string{"f1|repository|o/app", "f2|repository|o/lib"}) {
		t.Fatalf("finding_scopes = %v", got)
	}
	if hasColumn(t, s, "findings", "repo") {
		t.Fatal("findings still has a repo column")
	}
	got := rowStrings(t, s, "SELECT concat_ws('|',key,title,problem,source_url,status,defer_reason,revisit_when,resolution,created_at,updated_at) FROM findings ORDER BY key")
	want := []string{
		"f1|T1|P1|https://example.test/1|deferred|later|when x||" + at + "|" + at,
		"f2|T2|P2|https://example.test/2|resolved|||fixed|" + at + "|" + at,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("findings = %v, want %v", got, want)
	}
	if n := countRows(t, s, "initiative_scopes"); n != 0 {
		t.Fatalf("initiative_scopes = %d rows, want 0", n)
	}
	noForeignKeyProblems(t, s)

	mustFail(t, s, "an org scope cannot be combined", "INSERT INTO finding_scopes(finding_key,kind) VALUES('f1','org')")
	mustFail(t, s, "finding scopes are replaced, not updated", "UPDATE finding_scopes SET repo='o/lib' WHERE finding_key='f1'")
	mustExec(t, s.db, "INSERT INTO initiative_scopes(initiative_key,kind,repo) VALUES('i1','repository','o/app')")
	mustFail(t, s, "an org scope cannot be combined", "INSERT INTO initiative_scopes(initiative_key,kind) VALUES('i1','org')")
	mustFail(t, s, "initiative scopes are replaced, not updated", "UPDATE initiative_scopes SET repo='o/lib' WHERE initiative_key='i1'")
	mustExec(t, s.db, "DELETE FROM initiative_scopes WHERE initiative_key='i1'")
	mustExec(t, s.db, "INSERT INTO initiative_scopes(initiative_key,kind) VALUES('i1','org')")
	mustFail(t, s, "cannot also have group or repository scopes", "INSERT INTO initiative_scopes(initiative_key,kind,repo) VALUES('i1','repository','o/app')")
}

func TestLinksBecomeRelations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	db := migratedThrough(t, path, "0021_notes_to_memories.sql")
	const at = "2026-12-20T10:00:00.000000000Z"
	mustExec(t, db, "INSERT INTO repositories(full_name,created_at,updated_at) VALUES('o/app',?,?)", at, at)
	mustExec(t, db, `INSERT INTO initiatives(key,title,summary,done_when,status,position,created_at,updated_at)
 VALUES('i','I','S','D','dropped',1,?,?)`, at, at)
	for _, m := range []struct{ key, prerequisites, evidence string }{
		{"m1", "", ""},
		{"m2", "m1", "shipped"},
		{"m3", "None known. Titles conform.", "e"},
		// Text naming each other would be a cycle, which the store refuses.
		{"m4", "m5", ""},
		{"m5", "m4", ""},
		// Keys are exact: "build " names the key with the space, not "build".
		{"build", "", ""},
		{"build ", "", ""},
		{"m6", "build ", ""},
		// A credential-shaped key is never copied into a relation.
		{"password=example", "", ""},
		{"m7", "password=example", ""},
		// Text was stored verbatim: a trailing line break still names m1.
		{"m8", "m1\n", ""},
	} {
		mustExec(t, db, `INSERT INTO milestones(key,initiative,title,acceptance,evidence,status,prerequisites,position,created_at,updated_at)
 VALUES(?,'i','T','A',?,'planned',?,1,?,?)`, m.key, m.evidence, m.prerequisites, at, at)
	}
	for _, f := range []string{"f", "g", "token=abcdefabcdef"} {
		mustExec(t, db, `INSERT INTO findings(key,repo,title,problem,source_url,status,created_at,updated_at)
 VALUES(?,'o/app','T','P','','open',?,?)`, f, at, at)
	}
	for _, l := range [][3]string{
		{"finding:f", "pr:Frostyard/NSL#142", "fixed by"},
		// The old link tool accepted a signed number (strconv.Atoi).
		{"finding:f", "pr:o/app#+4", "fixed by"},
		// Earlier builds' tests spelled the relation with a hyphen.
		{"finding:g", "pr:o/app#9", "fixed-by"},
		{"initiative:i", "finding:g", "blocked by: reason"},
		{"milestone:m1", "url:https://example.test/batches/3", "to be delivered by batch 3"},
		{"initiative:i", "finding:missing", "blocked by"},
		{"initiative:i", "finding:token=abcdefabcdef", "blocked by"},
	} {
		mustExec(t, db, "INSERT INTO links(from_ref,to_ref,relation,url,created_at) VALUES(?,?,?,'',?)", l[0], l[1], l[2], at)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s := openStore(t, path)
	if got := rowStrings(t, s, "SELECT milestone||'>'||prerequisite||'|' FROM milestone_dependencies ORDER BY 1"); !slices.Equal(got, []string{"m2>m1|", "m6>build |", "m8>m1|"}) {
		t.Fatalf("milestone_dependencies = %v", got)
	}
	if got := rowStrings(t, s, "SELECT key||'='||evidence FROM milestones WHERE key NOT IN ('build','build ','password=example') ORDER BY key"); !slices.Equal(got, []string{
		"m1=", "m2=shipped", "m3=e\n\nPrerequisites (text): None known. Titles conform.",
		"m4=Prerequisites (text): m5", "m5=Prerequisites (text): m4",
		"m6=", "m7=Prerequisites (text): [redacted]", "m8=",
	}) {
		t.Fatalf("milestone evidence = %q", got)
	}
	if hasColumn(t, s, "milestones", "prerequisites") {
		t.Fatal("milestones still has a prerequisites column")
	}
	if got := rowStrings(t, s, "SELECT finding_key||'|'||repo||'|'||number FROM finding_fixes ORDER BY 1"); !slices.Equal(got, []string{"f|frostyard/nsl|142", "f|o/app|4", "g|o/app|9"}) {
		t.Fatalf("finding_fixes = %v", got)
	}
	if got := rowStrings(t, s, "SELECT full_name FROM repositories WHERE full_name='frostyard/nsl'"); len(got) != 1 {
		t.Fatal("frostyard/nsl is not registered")
	}
	if got := rowStrings(t, s, "SELECT initiative||'|'||finding_key FROM initiative_blockers"); !slices.Equal(got, []string{"i|g"}) {
		t.Fatalf("initiative_blockers = %v", got)
	}
	if n := countRows(t, s, "links_legacy"); n != 7 {
		t.Fatalf("links_legacy = %d rows, want 7", n)
	}
	if got := rowStrings(t, s, "SELECT name FROM sqlite_master WHERE name='links'"); len(got) != 0 {
		t.Fatal("the links table is still there")
	}
	mustFail(t, s, "links_legacy is read-only", "INSERT INTO links_legacy(from_ref,to_ref,relation,url,created_at) VALUES('a','b','c','',?)", at)
	mustFail(t, s, "links_legacy is read-only", "UPDATE links_legacy SET relation='x'")
	mustFail(t, s, "links_legacy is read-only", "DELETE FROM links_legacy")
	noForeignKeyProblems(t, s)
}

func TestPlanTablesConstraints(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "test.db"))
	ctx := t.Context()
	const at = "2026-12-21T10:00:00.000000000Z"
	if got := rowStrings(t, s, "SELECT value FROM plan_dependency_kinds ORDER BY value"); !slices.Equal(got, []string{"merged", "released"}) {
		t.Fatalf("plan_dependency_kinds = %v", got)
	}
	mustExec(t, s.db, "INSERT INTO repositories(full_name,created_at,updated_at) VALUES('o/app',?,?)", at, at)
	mustExec(t, s.db, `INSERT INTO initiatives(key,title,summary,done_when,status,position,created_at,updated_at) VALUES('i','I','S','D','active',1,?,?)`, at, at)
	mustExec(t, s.db, `INSERT INTO milestones(key,initiative,title,acceptance,evidence,status,position,created_at,updated_at) VALUES('m','i','T','A','','in_progress',1,?,?)`, at, at)

	const stage = "INSERT INTO plan_stages(id,milestone,position,title,status,hold_reason,created_at,updated_at) VALUES(?,'m',?,'S',?,?,?,?)"
	mustExec(t, s.db, stage, 1, 1, "drafting", "", at, at)
	mustFail(t, s, "CHECK constraint failed", stage, 2, 2, "waiting", "", at, at)
	mustFail(t, s, "CHECK constraint failed", stage, 2, 2, "held", " ", at, at)
	mustFail(t, s, "UNIQUE constraint failed", stage, 2, 1, "planned", "", at, at)
	mustExec(t, s.db, stage, 2, 2, "held", "spec names internal/x.go, which changed", at, at)

	const frosty = `INSERT INTO plan_steps(id,stage,position,name,repo,kind,title,spec,check_command,coder,reviewer,budget,base_branch,created_at,updated_at)
 VALUES(?,1,?,?,'o/app','frosty','T',?,?,?,?,?,?,?,?)`
	mustExec(t, s.db, frosty, 1, 1, "a", "spec", "make verify", "coder", "reviewer", 3, "main", at, at)
	for _, bad := range [][6]any{
		{"", "make verify", "coder", "reviewer", 3, "main"},
		{"spec", "", "coder", "reviewer", 3, "main"},
		{"spec", "make verify", "", "reviewer", 3, "main"},
		{"spec", "make verify", "coder", "", 3, "main"},
		{"spec", "make verify", "coder", "reviewer", nil, "main"},
		{"spec", "make verify", "coder", "reviewer", 3, ""},
	} {
		mustFail(t, s, "CHECK constraint failed", frosty, 9, 9, "bad", bad[0], bad[1], bad[2], bad[3], bad[4], bad[5], at, at)
	}
	mustFail(t, s, "UNIQUE constraint failed", frosty, 9, 9, "a", "spec", "make verify", "coder", "reviewer", 3, "main", at, at)
	mustFail(t, s, "CHECK constraint failed", `INSERT INTO plan_steps(stage,position,name,repo,kind,assignee,title,spec,check_command,coder,reviewer,budget,base_branch,created_at,updated_at)
 VALUES(1,8,'x','o/app','frosty','claude','T','spec','make verify','coder','reviewer',3,'main',?,?)`, at, at)

	const byHand = "INSERT INTO plan_steps(id,stage,position,name,repo,kind,assignee,title,status,evidence,created_at,updated_at) VALUES(?,1,?,?,'o/app','by_hand',?,'T',?,?,?,?)"
	mustFail(t, s, "CHECK constraint failed", byHand, 2, 2, "b", nil, "planned", "", at, at)
	mustFail(t, s, "CHECK constraint failed", byHand, 2, 2, "b", "bob", "planned", "", at, at)
	mustFail(t, s, "CHECK constraint failed", byHand, 2, 2, "b", "brian", "met", " ", at, at)
	mustExec(t, s.db, byHand, 2, 2, "b", "brian", "met", "https://github.com/o/app/pull/5", at, at)
	mustFail(t, s, "CHECK constraint failed", "UPDATE plan_steps SET status='shipped' WHERE id=2")

	const dep = "INSERT INTO plan_step_dependencies(step,prerequisite,kind) VALUES(?,?,?)"
	mustFail(t, s, "CHECK constraint failed", dep, 1, 1, "merged")
	mustFail(t, s, "FOREIGN KEY constraint failed", dep, 1, 2, "deployed")
	mustExec(t, s.db, dep, 1, 2, "released")

	b, err := s.CreateBatch(ctx, "fp-plan", []Task{{Repo: "o/app", Name: "a", Budget: 3}})
	if err != nil {
		t.Fatal(err)
	}
	_, tasks, err := s.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.db, "INSERT INTO plan_step_tasks(step,task,position) VALUES(1,?,1)", tasks[0].ID)
	mustFail(t, s, "UNIQUE constraint failed", "INSERT INTO plan_step_tasks(step,task,position) VALUES(2,?,1)", tasks[0].ID)
	mustExec(t, s.db, "UPDATE plan_stages SET status='submitted', batch_id=? WHERE id=1", b.ID)
	noForeignKeyProblems(t, s)
}
