package publish_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/publish"
	"github.com/bketelsen/frosty/internal/store"
)

type updateAPI struct {
	comparison, spoof         string
	old, next, branch, base   string
	reviewedBase              string
	reads, dismissals         int
	failDismiss, lateApproval bool
	interrupt                 context.CancelFunc
	comments                  []string
	closed, loseReply, lag    bool
	// unlabeled holds the PR head (the remote branch tip) at each removal of
	// ready-for-human; tip reads it.
	unlabeled []string
	tip       func() string
}

func (a *updateAPI) handle(w http.ResponseWriter, r *http.Request) bool {
	switch r.Method + " " + r.URL.Path {
	case "GET /repos/o/r/pulls/7":
		a.reads++
		if a.reads == 2 && a.interrupt != nil {
			a.interrupt()
		}
		head := a.next
		if a.reads == 1 || a.lag && a.reads == 2 {
			head = a.old
		}
		fmt.Fprintf(w, `{"number":7,"state":"open","draft":false,
			"head":{"sha":%q,"ref":%q,"repo":{"full_name":"o/r"}},
			"base":{"sha":%q,"ref":"main","repo":{"full_name":"o/r"}}}`, head, a.branch, a.base)
	case "GET /repos/o/r/compare/" + a.reviewedBase + "...main":
		fmt.Fprint(w, `{"status":"diverged"}`)
	case "GET /repos/o/r/compare/" + a.reviewedBase + "..." + a.base:
		if a.comparison == "missing" {
			http.NotFound(w, r)
			break
		}
		fmt.Fprintf(w, `{"status":%q}`, a.comparison)
	case "GET /repos/o/r/issues/7/comments":
		if r.URL.Query().Get("page") == "2" {
			comments := []map[string]any{}
			for _, body := range a.comments {
				comments = append(comments, map[string]any{"body": body, "user": map[string]string{"type": "Bot", "login": "frosty-app[bot]"}})
			}
			json.NewEncoder(w).Encode(comments)
			break
		}
		w.Header().Set("Link", `<?per_page=100&page=2>; rel="next"`)
		fmt.Fprintf(w, `[{"body":%q,"user":{"type":"User","login":"other"}},{"body":%q,"user":{"type":"Bot","login":"frosty[bot]"},"performed_via_github_app":{"id":99}}]`, a.spoof, a.spoof)
	case "POST /repos/o/r/issues/7/comments":
		var comment struct{ Body string }
		if json.NewDecoder(r.Body).Decode(&comment) != nil || comment.Body == "" {
			w.WriteHeader(400)
			break
		}
		a.comments = append(a.comments, comment.Body)
		if a.loseReply {
			a.loseReply = false
			w.WriteHeader(502)
			break
		}
		w.WriteHeader(201)
	case "GET /repos/o/r/pulls/7/reviews":
		if a.dismissals > 0 {
			if a.lateApproval && a.dismissals == 1 {
				fmt.Fprintf(w, `[{"id":16,"user":{"login":"Owner"},"state":"APPROVED","commit_id":%q}]`, a.old)
			} else {
				fmt.Fprint(w, "[]")
			}
			break
		}
		fmt.Fprintf(w, `[{"id":12,"user":{"login":"Owner"},"state":"APPROVED","commit_id":%q},
			{"id":13,"user":{"login":"other"},"state":"APPROVED","commit_id":%q},
			{"id":14,"user":{"login":"owner"},"state":"APPROVED","commit_id":%q},
			{"id":15,"user":{"login":"owner"},"state":"COMMENTED","commit_id":%q}]`, a.old, a.old, a.next, a.old)
	case "PUT /repos/o/r/pulls/7/reviews/12/dismissals", "PUT /repos/o/r/pulls/7/reviews/16/dismissals":
		var b struct{ Message string }
		if json.NewDecoder(r.Body).Decode(&b) != nil || b.Message != "Frosty updated the PR; review the new head" {
			w.WriteHeader(400)
			break
		}
		if a.failDismiss {
			w.WriteHeader(403)
			break
		}
		a.dismissals++
	case "DELETE /repos/o/r/issues/7/labels/ready-for-human":
		head := ""
		if a.tip != nil {
			head = a.tip()
		}
		a.unlabeled = append(a.unlabeled, head)
		http.Error(w, `{"message":"Label does not exist"}`, http.StatusNotFound)
	case "PATCH /repos/o/r/pulls/7":
		var b struct{ State string }
		if json.NewDecoder(r.Body).Decode(&b) != nil || b.State != "closed" || len(a.comments) != 1 {
			w.WriteHeader(400)
			break
		}
		a.closed = true
		fmt.Fprint(w, `{"number":7,"state":"closed"}`)
	default:
		return false
	}
	return true
}

func setupUpdate(t *testing.T, status string) *fixture {
	t.Helper()
	f, _ := newFixture(t, "hello", "")
	ctx := t.Context()
	commit := func(dir, name string) string {
		return git(t, dir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit-tree", f.base+"^{tree}", "-p", f.base, "-m", name)
	}
	old := commit(f.remote, "old")
	git(t, f.remote, "update-ref", "refs/heads/"+f.branch, old)
	must(t, f.Mirrors.Fetch(ctx, f.task.Repo))
	dir := filepath.Join(f.Mirrors.Dir, "o/r.git")
	next := commit(dir, "new")
	git(t, dir, "update-ref", "refs/frosty/candidates/"+next, next)
	f.task.Status, f.task.Round, f.task.Verdict, f.task.Candidate = status, 2, "approve", next
	must(t, f.Store.UpdateTask(ctx, f.task))
	must(t, f.Store.SavePR(ctx, store.PR{TaskID: f.task.ID, Number: 7, Repo: f.task.Repo, Branch: f.branch, BaseBranch: "main", HeadSHA: old, State: "open", Draft: true, CIState: "passed", CISummary: "previous head"}))
	f.UserLogin = "owner"
	f.update = &updateAPI{old: old, next: next, branch: f.branch, base: f.base, reviewedBase: f.base}
	return f
}

func TestUpdateWithLeaseRefusesForeignPush(t *testing.T) {
	f := setupUpdate(t, "updating")
	// The PR API still reports the expected head. Git already has a different tip.
	git(t, f.remote, "update-ref", "refs/heads/"+f.branch, f.base)
	if err := f.Update(t.Context(), f.task.ID, f.update.old, f.update.next); err == nil {
		t.Fatal("accepted a foreign push")
	}
	if got := f.status(t, "error").Error; got != "PR branch changed outside Frosty" {
		t.Fatal(got)
	}
	if f.tip(t) != f.base || len(f.update.comments) != 0 || f.update.dismissals != 0 || len(f.checks) != 0 {
		t.Fatal("modified a foreign head")
	}
}

func TestUpdateDismissesOldApproval(t *testing.T) {
	f := setupUpdate(t, "updating")
	f.update.lag = true
	must(t, f.Update(t.Context(), f.task.ID, f.update.old, f.update.next))
	f.status(t, "ci")
	pr, ok, err := f.Store.PRByTask(t.Context(), f.task.ID)
	must(t, err)
	if !ok || pr.HeadSHA != f.update.next || pr.Draft || pr.CIState != "pending" || pr.CISummary != "" || f.tip(t) != pr.HeadSHA {
		t.Fatal("old CI state or incorrect new PR", pr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.update.reads < 3 || f.update.dismissals != 1 || len(f.checks) != 2 || f.checks[0].SHA != pr.HeadSHA || f.checks[1].SHA != pr.HeadSHA {
		t.Fatal("did not confirm the new head, dismiss the old approval and publish both checks")
	}
}

func TestUpdateCommentIdempotent(t *testing.T) {
	f := setupUpdate(t, "updating")
	f.update.loseReply = true
	if err := f.Update(t.Context(), f.task.ID, f.update.old, f.update.next); err == nil {
		t.Fatal("expected lost comment reply")
	}
	must(t, f.Update(t.Context(), f.task.ID, f.update.old, f.update.next))
	f.status(t, "ci")
	f.mu.Lock()
	defer f.mu.Unlock()
	marker := "<!-- frosty-update " + f.update.old + " " + f.update.next + " -->"
	if len(f.update.comments) != 1 || !strings.Contains(f.update.comments[0], marker) || len(f.checks) != 2 {
		t.Fatal("missing or duplicate update", f.update.comments)
	}
}

func TestUpdateSkipsMergingTasks(t *testing.T) {
	f := setupUpdate(t, "merging")
	must(t, f.Update(t.Context(), f.task.ID, f.update.old, f.update.next))
	f.status(t, "merging")
	if f.tip(t) != f.update.old || f.update.reads != 0 || len(f.checks) != 0 {
		t.Fatal("updated a merging task")
	}
}

func TestCloseIncluded(t *testing.T) {
	f := setupUpdate(t, "updating")
	must(t, f.CloseIncluded(t.Context(), f.task.ID, f.update.old, f.base))
	f.status(t, "closed")
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.update.closed || len(f.update.comments) != 1 || f.update.comments[0] != "Already included in main at "+f.base || len(f.checks) != 0 {
		t.Fatal("did not close already included PR with the expected explanation")
	}
}

func TestUpdateRefusesChangedTarget(t *testing.T) {
	for _, tc := range []string{"retargeted PR", "rewritten base", "unpinned candidate"} {
		t.Run(tc, func(t *testing.T) {
			f := setupUpdate(t, "updating")
			switch tc {
			case "retargeted PR":
				f.update.branch = "someone-else"
			case "rewritten base":
				f.update.base = strings.Repeat("b", 40)
			case "unpinned candidate":
				git(t, filepath.Join(f.Mirrors.Dir, "o/r.git"), "update-ref", "-d", "refs/frosty/candidates/"+f.update.next)
			}
			if err := f.Update(t.Context(), f.task.ID, f.update.old, f.update.next); err == nil || f.tip(t) != f.update.old {
				t.Fatal("published despite a changed target")
			}
		})
	}
}

func TestUpdateDismissalFailurePreventsPush(t *testing.T) {
	f := setupUpdate(t, "updating")
	f.update.failDismiss = true
	err := f.Update(t.Context(), f.task.ID, f.update.old, f.update.next)
	if err == nil || f.tip(t) != f.update.old {
		t.Fatal("pushed despite failed dismissal", err)
	}
	if got := f.status(t, "error").Error; got != "could not dismiss your approval of the old head; nothing was pushed" {
		t.Fatal(got)
	}
}

func TestUpdateDismissesDespiteCancellation(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			f := setupUpdate(t, "updating")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.update.interrupt, f.update.lateApproval, f.update.loseReply = cancel, true, fail
			err := f.Update(ctx, f.task.ID, f.update.old, f.update.next)
			f.mu.Lock()
			defer f.mu.Unlock()
			if (err != nil) != fail || f.update.dismissals != 2 || len(f.update.comments) != 1 {
				t.Fatal(err, f.update.dismissals, f.update.comments)
			}
			if !fail {
				f.status(t, "ci")
			}
		})
	}
}

func TestUpdateWorkflowRefusal(t *testing.T) {
	f := setupUpdate(t, "updating")
	hook := "#!/bin/sh\necho 'refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission' >&2\nexit 1\n"
	must(t, os.WriteFile(filepath.Join(f.remote, "hooks/pre-receive"), []byte(hook), 0700))
	err := f.Update(t.Context(), f.task.ID, f.update.old, f.update.next)
	if !errors.Is(err, publish.ErrPushRefused) || f.tip(t) != f.update.old {
		t.Fatal(err)
	}
	task := f.status(t, "publish_refused")
	if !strings.Contains(task.Error, workflow) || f.Store.RetryTask(t.Context(), task.ID) == nil {
		t.Fatal(task)
	}
}

func TestCloseIncludedMovedBase(t *testing.T) {
	for _, comparison := range []string{"ahead", "identical", "diverged", "behind", "missing"} {
		t.Run(comparison, func(t *testing.T) {
			f := setupUpdate(t, "updating")
			f.update.base, f.update.comparison = strings.Repeat("b", 40), comparison
			must(t, f.CloseIncluded(t.Context(), f.task.ID, f.update.old, f.base))
			if comparison == "ahead" || comparison == "identical" {
				f.status(t, "closed")
				return
			}
			f.status(t, "stale_base")
			if f.update.closed || len(f.update.comments) != 0 {
				t.Fatal("closed after rewrite")
			}
		})
	}
}

func TestSpoofedUpdateMarkers(t *testing.T) {
	for _, closePR := range []bool{true, false} {
		t.Run(fmt.Sprint(closePR), func(t *testing.T) {
			f := setupUpdate(t, "updating")
			if closePR {
				f.update.spoof = "Already included in main at " + f.base
				must(t, f.CloseIncluded(t.Context(), f.task.ID, f.update.old, f.base))
			} else {
				f.update.spoof = "<!-- frosty-update " + f.update.old + " " + f.update.next + " -->"
				must(t, f.Update(t.Context(), f.task.ID, f.update.old, f.update.next))
			}
			if len(f.update.comments) != 1 {
				t.Fatal("accepted a spoofed marker")
			}
		})
	}
}

// Frosty takes ready-for-human off before pushing a replayed head, so core's
// triage workflow has no label to revoke with a comment on the push.
func TestUpdateRemovesReadyLabelBeforePush(t *testing.T) {
	f := setupUpdate(t, "updating")
	ctx := t.Context()
	must(t, f.Store.SetReadyLabel(ctx, f.task.ID, true))
	f.update.tip = func() string { return git(t, f.remote, "rev-parse", "refs/heads/"+f.branch) }
	must(t, f.Update(ctx, f.task.ID, f.update.old, f.update.next))
	f.mu.Lock()
	unlabeled := append([]string(nil), f.update.unlabeled...)
	f.mu.Unlock()
	if len(unlabeled) != 1 || unlabeled[0] != f.update.old {
		t.Fatalf("label removals at heads %v, want one before the push from %s", unlabeled, f.update.old)
	}
	work, err := f.Store.ReadyLabelWork(ctx)
	if err != nil || len(work) != 0 {
		t.Fatal(work, err)
	}
}

// After a fallback from a newer build, the removal before a push may beat a
// label request that build still had in flight. The push goes ahead, but the
// newer build's unconfirmed claim (2) must stay for it to settle later.
func TestUpdateKeepsUnconfirmedReadyLabelClaim(t *testing.T) {
	f := setupUpdate(t, "updating")
	ctx := t.Context()
	db, err := sql.Open("sqlite", f.db)
	must(t, err)
	defer db.Close()
	_, err = db.ExecContext(ctx, "UPDATE pull_requests SET ready_label=2 WHERE task_id=?", f.task.ID)
	must(t, err)
	claim := func() (n int) {
		must(t, db.QueryRowContext(ctx, "SELECT ready_label FROM pull_requests WHERE task_id=?", f.task.ID).Scan(&n))
		return n
	}
	f.update.tip = func() string { return git(t, f.remote, "rev-parse", "refs/heads/"+f.branch) }
	must(t, f.Update(ctx, f.task.ID, f.update.old, f.update.next))
	f.mu.Lock()
	unlabeled := append([]string(nil), f.update.unlabeled...)
	f.mu.Unlock()
	if len(unlabeled) != 1 || unlabeled[0] != f.update.old || f.tip(t) != f.update.next {
		t.Fatalf("label removals at heads %v, tip %s; want one at %s before the push", unlabeled, f.tip(t), f.update.old)
	}
	if got := claim(); got != 2 {
		t.Fatalf("ready_label is %d after the update, want the unconfirmed claim 2", got)
	}
}
