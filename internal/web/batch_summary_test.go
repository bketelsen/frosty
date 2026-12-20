package web

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

func elements(n *html.Node, tag string) []*html.Node {
	var out []*html.Node
	walk(n, func(e *html.Node) {
		if e.Type == html.ElementNode && e.Data == tag {
			out = append(out, e)
		}
	})
	return out
}

func manyTasks(n int) []store.Task {
	var tasks []store.Task
	for i := 1; i <= n; i++ {
		tasks = append(tasks, store.Task{Name: fmt.Sprintf("t%d", i), Title: fmt.Sprintf("feat: item %d", i), Repo: fmt.Sprintf("a/r%d", i), Budget: 2 + i,
			PlanDigest: fmt.Sprintf("pd%d", i),
			PlanJSON:   fmt.Sprintf(`{"name":"t%d","title":"feat: item %d","repo":"a/r%d","base_branch":"main","base_sha":"abc","check":"make check%d","spec":"spec %d","coder":"c","reviewer":"r","budget":%d}`, i, i, i, i, i, 2+i)})
	}
	return tasks
}

func TestPendingBatchRowSummarisesTasks(t *testing.T) {
	st, h := testServer(t)
	b, err := st.CreateBatch(t.Context(), "bd", manyTasks(7))
	if err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/").Body.String()
	sec := section(t, body, "needs-you")
	txt := strings.Join(strings.Fields(textOf(sec)), " ")
	for _, want := range []string{"Batch #1", "7 tasks", "feat: item 1 a/r1", "feat: item 5 a/r5", "and 2 more", "submitted " + b.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in %q", want, txt)
		}
	}
	if strings.Contains(txt, "item 6") || strings.Contains(txt, "item 7") {
		t.Error("lists more than five titles")
	}
	if len(elements(sec, "time")) != 1 {
		t.Error("missing time element")
	}
}

func TestPendingBatchRowSingularAndNoMore(t *testing.T) {
	st, h := testServer(t)
	if _, err := st.CreateBatch(t.Context(), "bd", manyTasks(1)); err != nil {
		t.Fatal(err)
	}
	txt := textOf(section(t, get(identified(h), "/").Body.String(), "needs-you"))
	if !strings.Contains(txt, "1 task ") || strings.Contains(txt, "more") {
		t.Error(txt)
	}
}

func TestBatchPageLeadsWithSummaryAndCollapsedSpecs(t *testing.T) {
	d := humanDashboard(t, nil)
	d.register(t)
	if _, err := d.st.CreateBatch(t.Context(), "bd", manyTasks(3)); err != nil {
		t.Fatal(err)
	}
	doc := parse(t, get(d, "/batches/1").Body.String())
	tables := elements(doc, "table")
	if len(tables) != 1 {
		t.Fatal("want one summary table", len(tables))
	}
	var head []string
	for _, th := range elements(tables[0], "th") {
		head = append(head, textOf(th))
	}
	if strings.Join(head, ",") != "#,Title,Repository,Budget,Check" {
		t.Error(head)
	}
	rows := elements(elements(tables[0], "tbody")[0], "tr")
	if len(rows) != 3 {
		t.Fatal(len(rows))
	}
	cells := []string{}
	for _, td := range elements(rows[1], "td") {
		cells = append(cells, strings.TrimSpace(textOf(td)))
	}
	if strings.Join(cells, "|") != "2|feat: item 2|a/r2|4|make check2" {
		t.Error(cells)
	}
	if len(elements(tables[0], "a")) != 0 {
		t.Error("pending batch must not link tasks")
	}
	specs := 0
	for _, d := range elements(doc, "details") {
		specs++
		if hasAttr(d, "open") {
			t.Error("spec is open")
		}
	}
	if specs != 3 {
		t.Error("specs", specs)
	}
	buttons := map[string]string{}
	for _, b := range elements(doc, "button") {
		if k := attr(b, "data-kind"); k != "" {
			buttons[k] = attr(b, "data-target") + "|" + attr(b, "data-binding")
		}
	}
	if buttons["deny"] != "1|" || buttons["approve_batch"] != "1|bd" || len(buttons) != 2 {
		t.Error(buttons)
	}
	if !strings.Contains(textOf(doc), "Expand all") {
		t.Error("no expand all")
	}
	// Approve and Deny come straight after the summary table, before any
	// spec, so they stay reachable however long the batch is.
	if next := nextElement(tables[0]); next == nil || !hasClass(next, "decision") {
		t.Error("the decision bar does not follow the summary table")
	}
	// Live pages load live.js; the batch page only needs Datastar.
	for _, sc := range elements(doc, "script") {
		if attr(sc, "src") == "/static/live.js" {
			t.Error("batch page loads live.js but has no live stream")
		}
	}
	// The bulk controls use Datastar directives, so the page must load it.
	loaded := false
	for _, sc := range elements(doc, "script") {
		if attr(sc, "src") == "/static/datastar.js" {
			loaded = true
		}
	}
	if !loaded {
		t.Error("batch page does not load datastar.js; Expand all and Collapse all are inert")
	}
	wired := 0
	for _, b := range elements(doc, "button") {
		if strings.Contains(attr(b, "data-on:click"), "details.spec") {
			wired++
		}
	}
	if wired != 2 {
		t.Error("bulk controls wired", wired)
	}
}

func nextElement(n *html.Node) *html.Node {
	for s := n.NextSibling; s != nil; s = s.NextSibling {
		if s.Type == html.ElementNode {
			return s
		}
	}
	return nil
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func TestApprovedBatchLinksTasksAndPRs(t *testing.T) {
	st, h := testServer(t)
	ctx := t.Context()
	b, err := st.CreateBatch(ctx, "bd", manyTasks(2))
	if err != nil {
		t.Fatal(err)
	}
	if err = st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	_, tasks, _ := st.Batch(ctx, b.ID)
	if err = st.SavePR(ctx, store.PR{TaskID: tasks[0].ID, Repo: "a/r1", Number: 42, URL: "https://github.com/a/r1/pull/42", Branch: "x", HeadSHA: "abc", BaseBranch: "main", State: "open", CIState: "pending"}); err != nil {
		t.Fatal(err)
	}
	doc := parse(t, get(identified(h), "/batches/1").Body.String())
	rows := elements(elements(doc, "tbody")[0], "tr")
	if len(rows) != 2 {
		t.Fatal(len(rows))
	}
	hrefs := func(r *html.Node) []string {
		var out []string
		for _, a := range elements(r, "a") {
			out = append(out, attr(a, "href"))
		}
		return out
	}
	if got := strings.Join(hrefs(rows[0]), " "); got != fmt.Sprintf("/tasks/%d /prs/a/r1/42", tasks[0].ID) {
		t.Error(got)
	}
	if got := strings.Join(hrefs(rows[1]), " "); got != fmt.Sprintf("/tasks/%d", tasks[1].ID) {
		t.Error(got)
	}
}
