package web

import (
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

func TestWorkRowsShowTitleAndIDAndClampSummaries(t *testing.T) {
	st, h := testServer(t)
	ctx := t.Context()
	long := strings.Repeat("The reviewer wrote a long paragraph.\n\n", 20)
	for _, title := range []string{"fix(ci): check pr titles", "fix(ci): check pr titles again"} {
		b, err := st.CreateBatch(ctx, "fp-"+title, []store.Task{{Name: "pr-title-check", Title: title, Repo: "a/b", Budget: 3, PlanDigest: "d", PlanJSON: `{}`}})
		if err != nil {
			t.Fatal(err)
		}
		if err = st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		task, ok, err := st.NextQueued(ctx, 5, 5)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		task.Status, task.Summary = "needs_scope", long
		if err = st.UpdateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := html.Parse(strings.NewReader(get(identified(h), "/").Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ title, id, href, summaryBox, toggle, labelFor string }
	var rows []row
	var visit func(n *html.Node)
	visit = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "div" && hasClass(n, "main") {
			var r row
			walk(n, func(c *html.Node) {
				if c.Type != html.ElementNode {
					return
				}
				switch {
				case c.Data == "a" && hasClass(c, "title"):
					r.title, r.href = strings.TrimSpace(textOf(c)), attr(c, "href")
				case hasClass(c, "task-id"):
					r.id = strings.TrimSpace(textOf(c))
				case c.Data == "input" && hasClass(c, "clamp-toggle"):
					r.toggle = attr(c, "id")
				case c.Data == "div" && hasClass(c, "clamp") && strings.Contains(textOf(c), "long paragraph"):
					r.summaryBox = "clamp"
				case c.Data == "label" && hasClass(c, "clamp-more"):
					r.labelFor = attr(c, "for")
				}
			})
			if r.title != "" {
				rows = append(rows, r)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			visit(c)
		}
	}
	visit(doc)
	want := []row{
		{"fix(ci): check pr titles", "#1", "/tasks/1", "clamp", "more-1", "more-1"},
		{"fix(ci): check pr titles again", "#2", "/tasks/2", "clamp", "more-2", "more-2"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %+v, want %d", rows, len(want))
	}
	for i := range want {
		if rows[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, rows[i], want[i])
		}
	}
}

func TestWorkRowFallsBackToSlugWithoutTitle(t *testing.T) {
	st, h := testServer(t)
	running(t, st)
	b, err := st.CreateBatch(t.Context(), "fp2", []store.Task{{Name: "no-title-slug", Repo: "a/b", Budget: 3, PlanDigest: "d", PlanJSON: `{}`}})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.DecideBatch(t.Context(), b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(strings.NewReader(get(identified(h), "/").Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	walk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "div" && hasClass(n, "main") &&
			strings.Contains(textOf(n), "no-title-slug") {
			found = strings.Contains(textOf(n), "#2")
		}
	})
	if !found {
		t.Error("expected slug and ID in the same row for a task without a title")
	}
	page, err := html.Parse(strings.NewReader(get(identified(h), "/tasks/1").Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	var heading, headingID string
	walk(page, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "h1" {
			heading = textOf(n)
			walk(n, func(c *html.Node) {
				if c.Type == html.ElementNode && hasClass(c, "task-id") {
					headingID = strings.TrimSpace(textOf(c))
				}
			})
		}
	})
	if !strings.Contains(heading, "feat: greet") || headingID != "#1" {
		t.Errorf("task heading = %q, id = %q; want title and #1 inside the h1", heading, headingID)
	}
}
