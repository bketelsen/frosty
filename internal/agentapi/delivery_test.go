package agentapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/store"
)

func TestSubmitBatchPinsBaseSHA(t *testing.T) {
	a, st := setup(t)
	ctx := t.Context()
	sha := strings.Repeat("a", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.EscapedPath() != "/repos/foo/bar/branches/release%2Fnext" {
			t.Error(r.Method, r.URL.EscapedPath())
		}
		fmt.Fprintf(w, `{"commit":{"sha":%q}}`, sha)
	}))
	defer server.Close()
	a.gh = ghread.Anonymous{APIURL: server.URL}
	d := store.Draft{Repo: "Foo/Bar", Name: "my draft", Title: "feat: first", BaseBranch: "release/next", Spec: "outcome", Check: "true", Coder: "a/b", Reviewer: "c/d"}
	if err := st.SaveTarget(ctx, store.Target{Repo: d.Repo}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveDraft(ctx, d); err != nil {
		t.Fatal(err)
	}
	d.Title = "fix(api): second"
	if err := a.SaveDraft(ctx, d); err != nil {
		t.Fatal(err)
	}
	preview, err := a.SubmitBatch(ctx, []string{d.Name})
	if err != nil || preview.URL != "/batches/1" || len(preview.Plans) != 1 || preview.Plans[0].BaseSHA != sha || preview.Plans[0].Title != d.Title {
		t.Fatal(preview, err)
	}
	b, tasks, err := st.Batch(ctx, preview.ID)
	if err != nil || b.Digest != preview.Digest || len(tasks) != 1 || !strings.Contains(tasks[0].PlanJSON, sha) || tasks[0].Status != "awaiting_approval" || tasks[0].Title != d.Title {
		t.Fatal(tasks, err)
	}
	if err := a.Withdraw(ctx, WorkRef{BatchID: b.ID}); err != nil {
		t.Fatal(err)
	}
}

func TestSaveTargetRequiresInstallation(t *testing.T) {
	a, st := setup(t)
	ctx := t.Context()
	target := store.Target{Repo: "Foo/Bar", BaseBranch: "main", Check: "true", Coder: "a/b", Reviewer: "c/d"}
	if a.SaveTarget(ctx, target) == nil {
		t.Fatal("accepted uninstalled repo")
	}
	if err := st.ReplaceInstallationRepos(ctx, "app", 1, "foo", []store.InstallationRepo{{FullName: "foo/bar"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveTarget(ctx, target); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveDraft(ctx, store.Draft{Name: "a", Title: "feat: test", Spec: "spec", Repo: target.Repo}); err != nil {
		t.Fatal(err)
	}
	drafts, err := a.Drafts(ctx)
	if err != nil || len(drafts) != 1 || drafts[0].Check != "true" {
		t.Fatal(drafts, err)
	}
}

func TestDraftAndSubmissionRequireSavedTarget(t *testing.T) {
	a, st := setup(t)
	ctx := t.Context()
	d := store.Draft{Repo: "foo/bar", Name: "draft", BaseBranch: "main", Check: "true", Spec: "outcome", Coder: "a/b", Reviewer: "c/d", Budget: 2}
	if err := st.ReplaceInstallationRepos(ctx, "app", 1, "foo", []store.InstallationRepo{{FullName: d.Repo}}); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveDraft(ctx, d); err == nil || !strings.Contains(err.Error(), d.Repo) {
		t.Errorf("SaveDraft error = %v", err)
	}
	// A draft saved before target validation must also be checked on submission.
	if err := st.SaveDraft(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SubmitBatch(ctx, []string{d.Name}); err == nil || !strings.Contains(err.Error(), d.Repo) {
		t.Errorf("SubmitBatch error = %v", err)
	}
}

func TestDraftTitleRequiredOnSaveAndSubmission(t *testing.T) {
	a, st := setup(t)
	ctx := t.Context()
	d := store.Draft{Name: "old draft", Repo: "foo/bar", BaseBranch: "main", Check: "true", Spec: "outcome", Coder: "a/b", Reviewer: "c/d"}
	if err := st.SaveTarget(ctx, store.Target{Repo: d.Repo}); err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"", "Not conventional"} {
		d.Title = title
		err := a.SaveDraft(ctx, d)
		if err == nil || !strings.Contains(err.Error(), "title must be a Conventional Commits header") {
			t.Fatalf("SaveDraft: %v", err)
		}
		if err := st.SaveDraft(ctx, d); err != nil {
			t.Fatal(err)
		}
		if _, got := a.SubmitBatch(ctx, []string{d.Name}); got == nil || !strings.Contains(got.Error(), d.Name) || !strings.Contains(got.Error(), err.Error()) {
			t.Fatalf("SubmitBatch: %v", got)
		}
	}
}
