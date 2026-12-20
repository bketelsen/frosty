package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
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
	a11yCheckPage(t, page, "Advisory review owner/repo#8 · "+redact.Scrub("<script>title</script>"), "")
	for _, v := range []string{"&lt;body&gt;", "&lt;summary&gt;", "&lt;findings&gt;", "needs_context"} {
		if !strings.Contains(page, v) {
			t.Fatal("missing", v)
		}
	}
}

func TestStopAdvisoryReview(t *testing.T) {
	for _, status := range []string{"queued", "running"} {
		t.Run(status, func(t *testing.T) {
			ctx := t.Context()
			f := prtest.New(t, "frostyard", false)
			root := t.TempDir()
			url, host := fakehost.New(t, root, func(ctx context.Context, _ fakehost.Step) stageflow.Envelope {
				<-ctx.Done()
				return stageflow.Envelope{}
			})
			sf := stageflow.New(url, "", nil, nil)
			defer sf.Close()
			bot := func(context.Context, string) (string, string, error) {
				return "snow[bot]", "123+snow[bot]@users.noreply.github.com", nil
			}
			s := &delivery.Scheduler{Store: f.Store, Runner: &delivery.Runner{SF: sf, Store: f.Store, BotIdentity: bot}}
			d := humanDashboardWithScheduler(t, f, s)
			id, err := f.QueuePRReview(ctx, store.PRReview{Repo: "a/b", Number: 42})
			if err != nil {
				t.Fatal(err)
			}
			if status == "running" {
				r, ok, err := f.NextPRReview(ctx, 1, 1, nil)
				if err != nil || !ok {
					t.Fatal(err)
				}
				result, err := sf.StartRun(ctx, stageflow.StartRequest{ProjectRoot: root, Checkout: ".", Task: stageflow.Task{ID: "test"}, Pipeline: map[string]any{"id": "test", "stages": []any{map[string]string{"id": "review"}}}})
				if err != nil {
					t.Fatal(err)
				}
				r.RunID, r.MergeBase = result.RunID, "base"
				if err = f.SavePRReviewRun(ctx, r); err != nil {
					t.Fatal(err)
				}
				work, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() { defer close(done); s.Loop(work) }()
				defer func() { cancel(); <-done }()
				for until := time.Now().Add(3 * time.Second); host.WaitCount() == 0; time.Sleep(time.Millisecond) {
					if time.Now().After(until) {
						t.Fatal("not polling")
					}
				}
			}
			for _, path := range []string{"/prs", "/pr-reviews/1"} {
				page := get(d, path).Body.String()
				if !strings.Contains(page, "/pr-reviews/1/stop") || !strings.Contains(page, ">Stop</button>") {
					t.Error("missing Stop on", path)
				}
			}
			if w := d.post("/pr-reviews/1/stop", nil); w.Code != 204 {
				t.Fatal(w.Code)
			}
			for until := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
				r, err := f.PRReview(ctx, id)
				if err == nil && r.Status == "cancelled" {
					break
				}
				if time.Now().After(until) {
					t.Fatal(r.Status, err)
				}
			}
			if status == "running" && host.CancelReason("run-1") == "" {
				t.Fatal("left Host running")
			}
			if w := d.post("/pr-reviews/1/stop", nil); w.Code < 400 {
				t.Fatal("stopped finished review")
			}
		})
	}
}

func TestFailedAdvisoryReviewPageShowsReason(t *testing.T) {
	d := humanDashboard(t, nil)
	ctx := t.Context()
	if _, err := d.st.QueuePRReview(ctx, store.PRReview{Repo: "owner/repo", Number: 8, Title: "t"}); err != nil {
		t.Fatal(err)
	}
	r, _, err := d.st.NextPRReview(ctx, 1, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Error = "the verification did not match <b>"
	if err = d.st.FinishPRReview(ctx, r, "error"); err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(strings.NewReader(get(d, "/pr-reviews/1").Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	var found string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "p" {
			for _, a := range n.Attr {
				if a.Key == "class" && a.Val == "review-error" {
					found = nodeText(n)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if found != "the verification did not match <b>" {
		t.Fatalf("reason = %q", found)
	}
}
