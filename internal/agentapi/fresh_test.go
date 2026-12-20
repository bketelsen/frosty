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

// Tests for batch shape (ADR-0023).

func batchAPI(t *testing.T) (*API, func(name, spec string)) {
	t.Helper()
	a, st := setup(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"commit":{"sha":%q}}`, strings.Repeat("a", 40))
	}))
	t.Cleanup(server.Close)
	a.gh = ghread.Anonymous{APIURL: server.URL}
	if err := st.SaveTarget(t.Context(), store.Target{Repo: "foo/bar"}); err != nil {
		t.Fatal(err)
	}
	return a, func(name, spec string) {
		d := store.Draft{Repo: "foo/bar", Name: name, Title: "feat: " + name, BaseBranch: "main", Spec: spec, Check: "true", Coder: "a/b", Reviewer: "c/d"}
		if err := a.SaveDraft(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSubmitBatchLimitsTasksPerRepository(t *testing.T) {
	a, save := batchAPI(t)
	var names []string
	for i := range MaxBatchPerRepo + 1 {
		names = append(names, fmt.Sprintf("d%d", i))
		save(names[i], "outcome")
	}
	if _, err := a.SubmitBatch(t.Context(), names); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("at most %d tasks per repository", MaxBatchPerRepo)) {
		t.Fatal("accepted a batch over the limit:", err)
	}
	if _, err := a.SubmitBatch(t.Context(), names[:MaxBatchPerRepo]); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitBatchWarnsAboutSharedFiles(t *testing.T) {
	a, save := batchAPI(t)
	save("layout", "Change internal/web/templates/memory.html and docs/design/frosty.md.")
	save("links", "Link refs in internal/web/templates/memory.html.")
	save("other", "Change internal/store/delivery.go.")
	preview, err := a.SubmitBatch(t.Context(), []string{"layout", "links", "other"})
	if err != nil || len(preview.Warnings) != 1 || !strings.Contains(preview.Warnings[0], `"layout" and "links"`) || !strings.Contains(preview.Warnings[0], "internal/web/templates/memory.html") || strings.Contains(preview.Warnings[0], "frosty.md") {
		t.Fatal(preview.Warnings, err)
	}
}
