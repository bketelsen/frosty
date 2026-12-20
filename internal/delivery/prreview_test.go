package delivery

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
)

func advisory(t *testing.T, lose bool) {
	t.Helper()
	ctx := t.Context()
	f := newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		return stageflow.Envelope{Status: "success", Summary: "check parser", Payload: map[string]any{"verdict": "needs_context", "findings": []string{"parser.go:4"}}}
	})
	if err := f.Store.WithdrawTask(ctx, f.task.ID); err != nil {
		t.Fatal(err)
	}
	git(t, f.remote, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "fork", "--allow-empty")
	head := git(t, f.remote, "rev-parse", "HEAD")
	git(t, f.remote, "update-ref", "refs/pull/23/head", head)
	git(t, f.remote, "reset", "--hard", f.base)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/repos/owner/repo/pulls/23" {
			t.Error("unexpected GitHub request", r.Method)
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"number":23,"title":"<title>","body":"<description>","head":{"sha":%q,"ref":"feature","repo":{"full_name":"fork/repo"}},"base":{"sha":%q,"ref":"main"}}`, head, f.base)
	}))
	defer gh.Close()
	if err := f.Store.SaveTarget(ctx, store.Target{Repo: "owner/repo", Reviewer: "provider/reviewer"}); err != nil {
		t.Fatal(err)
	}
	id, err := RequestPRReview(ctx, f.Store, ghread.Anonymous{APIURL: gh.URL}, "Owner/Repo", 23, "parser")
	if err != nil {
		t.Fatal(err)
	}
	if lose {
		f.host.LoseNextStartReply()
	}
	f.schedule(t)
	var review store.PRReview
	waitFor(t, func() bool {
		review, err = f.Store.PRReview(ctx, id)
		return err == nil && (review.Status == "done" || review.Status == "error")
	})
	if review.Status != "done" || review.HeadSHA != head || review.MergeBase != f.base || review.Verdict != "needs_context" || review.Summary != "check parser" || !strings.Contains(review.Findings, "parser.go:4") {
		t.Fatal(review)
	}
	starts := f.host.Starts()
	if len(starts) != 1 {
		t.Fatal("duplicate run", len(starts))
	}
	req := starts[0]
	if id := req.Task.GitIdentity; id == nil || id.Name != "snow[bot]" {
		t.Fatal(id)
	}
	if req.Pipeline["id"] != "frosty-pr-review" || req.Pipeline["model"] != "provider/reviewer" || req.Task.Input["merge_base"] != f.base || req.Task.Input["head"] != head || req.GitSHA != head || req.Task.Input["focus"] != "parser" {
		t.Fatal("incorrect review task")
	}
	if got := git(t, filepath.Join(f.ProjectRoot, req.Checkout), "rev-parse", "HEAD"); got != head {
		t.Fatal(got)
	}
	dir, _ := f.Mirrors.Path("owner/repo")
	if got := git(t, dir, "rev-parse", "refs/pull/23/head"); got != head {
		t.Fatal(got)
	}
}

func TestPRReviewForkHead(t *testing.T) { advisory(t, true) }

func TestPRReviewMakesNoGitHubWrites(t *testing.T) { advisory(t, false) }

func TestPRReviewCountsAgainstLimits(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, 4, blocked)
	enqueue := func(repo string) {
		if _, err := f.Store.QueuePRReview(ctx, store.PRReview{Repo: repo, Number: 2, HeadSHA: f.base, BaseSHA: f.base}); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("owner/repo")
	enqueue("owner/other")
	if _, ok, err := f.Store.NextPRReview(ctx, 1, 1, []int64{f.task.ID}); err != nil || ok {
		t.Fatal("ignored refresh", err)
	}
	if _, ok, err := f.Store.NextPRReview(ctx, 1, 1, nil); err != nil || !ok {
		t.Fatal("first review", err)
	}
	if _, ok, err := f.Store.NextQueued(ctx, 2, 1); err != nil || ok {
		t.Fatal("task exceeded repo limit", err)
	}
	if _, ok, err := f.Store.NextPRReview(ctx, 1, 1, nil); err != nil || ok {
		t.Fatal("review exceeded global limit", err)
	}
	if _, ok, err := f.Store.NextPRReview(ctx, 2, 1, nil); err != nil || !ok {
		t.Fatal("different repo blocked", err)
	}
	if _, ok, err := f.Store.NextQueued(ctx, 2, 3); err != nil || ok {
		t.Fatal("task exceeded global limit", err)
	}
	enqueue("owner/repo")
	if _, ok, err := f.Store.NextPRReview(ctx, 3, 1, nil); err != nil || ok {
		t.Fatal("review exceeded repo limit", err)
	}
}

func TestPRReviewErrorCancelsHost(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, 4, blocked)
	git(t, f.remote, "update-ref", "refs/pull/1/head", f.base)
	f.host.GateNext(map[string]any{"id": "p", "kind": "confirm"})
	id, err := f.Store.QueuePRReview(ctx, store.PRReview{Repo: "owner/repo", Number: 1, BaseSHA: f.base, HeadSHA: f.base})
	requireOK(t, err)
	_, ok, err := f.Store.NextPRReview(ctx, 1, 1, nil)
	if err != nil || !ok {
		t.Fatal(err)
	}
	requireOK(t, f.RunPRReview(ctx, id))
	r, err := f.Store.PRReview(ctx, id)
	if err != nil || r.Status != "error" || r.Error == "" || f.host.CancelReason("run-1") == "" {
		t.Fatal(r.Status, r.Error, err, f.host.CancelReason("run-1"))
	}
}

func TestPRReviewLimitedFetchAndBundle(t *testing.T) {
	f := newFixture(t, 4, successful)
	ctx := t.Context()
	commit := func(msg string) string {
		git(t, f.remote, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", msg, "--allow-empty")
		return git(t, f.remote, "rev-parse", "HEAD")
	}
	head := commit("fork")
	git(t, f.remote, "update-ref", "refs/pull/1/head", head)
	git(t, f.remote, "reset", "--hard", f.base)
	base := commit("base")
	unrelated := commit("unrelated")
	_, err := f.Mirrors.FetchPull(ctx, "owner/repo", 1, base, head)
	requireOK(t, err)
	dir, _ := f.Mirrors.Path("owner/repo")
	if branches := git(t, dir, "for-each-ref", "refs/heads"); branches != "" {
		t.Error("mirrored branches", branches)
	}
	// Even when the shared mirror contains other objects, the stage only gets the two requested histories.
	requireOK(t, f.Mirrors.Fetch(ctx, "owner/repo"))
	id, err := f.Store.QueuePRReview(ctx, store.PRReview{Repo: "owner/repo", Number: 1, BaseSHA: base, HeadSHA: head})
	requireOK(t, err)
	_, ok, err := f.Store.NextPRReview(ctx, 1, 1, nil)
	if err != nil || !ok {
		t.Fatal(err)
	}
	requireOK(t, f.RunPRReview(ctx, id))
	checkout := filepath.Join(f.ProjectRoot, f.host.Starts()[0].Checkout)
	objects := git(t, checkout, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	if !strings.Contains(objects, head) || !strings.Contains(objects, base) || strings.Contains(objects, unrelated) {
		t.Error("wrong checkout objects", objects)
	}
}

func TestPRReviewErrorRecoversUnrecordedRun(t *testing.T) {
	ctx := t.Context()
	f := newFixture(t, 4, blocked)
	id, err := f.Store.QueuePRReview(ctx, store.PRReview{Repo: "owner/repo", Number: 1, BaseSHA: f.base, HeadSHA: f.base, Reviewer: "invalid model"})
	requireOK(t, err)
	v, ok, err := f.Store.NextPRReview(ctx, 1, 1, nil)
	if err != nil || !ok {
		t.Fatal(err)
	}
	v.MergeBase = f.base
	requireOK(t, f.Store.SavePRReviewRun(ctx, v))
	// After a lost start reply, the saved input may fail validation on restart.
	_, err = f.SF.StartRun(ctx, stageflow.StartRequest{ProjectRoot: f.ProjectRoot, Checkout: ".", Task: stageflow.Task{ID: "frosty-1-pr_review-1"}, Pipeline: map[string]any{"id": "frosty-pr-review", "stages": []any{map[string]string{"id": "review"}}}})
	requireOK(t, err)
	requireOK(t, f.RunPRReview(ctx, id))
	got, err := f.Store.PRReview(ctx, id)
	if err != nil || got.Status != "error" || f.host.CancelReason("run-1") == "" {
		t.Fatal(got.Status, err)
	}
}
