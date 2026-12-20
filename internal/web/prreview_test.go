package web

import (
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func TestAdvisoryReviewPages(t *testing.T) {
	d := humanDashboard(t, nil)
	ctx := t.Context()
	_, err := d.st.QueuePRReview(ctx, store.PRReview{Repo: "owner/repo", Number: 8, Title: "<script>title</script>", Body: "<body>"})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := d.st.NextPRReview(ctx, 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Summary, r.Findings, r.Verdict = "<summary>", "<findings>", "needs_context"
	if err = d.st.FinishPRReview(ctx, r, "done"); err != nil {
		t.Fatal(err)
	}
	list := get(d, "/prs").Body.String()
	if !strings.Contains(list, "Advisory reviews") || !strings.Contains(list, "/pr-reviews/1") || strings.Contains(list, "<script>title") {
		t.Fatal("unsafe or missing review list")
	}
	page := get(d, "/pr-reviews/1").Body.String()
	for _, v := range []string{"&lt;body&gt;", "&lt;summary&gt;", "&lt;findings&gt;", "needs_context"} {
		if !strings.Contains(page, v) {
			t.Fatal("missing", v)
		}
	}
}
