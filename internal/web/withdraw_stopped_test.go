package web

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

func textOf(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var sb strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		sb.WriteString(textOf(c))
	}
	return sb.String()
}

// section returns the element with the given id.
func section(t *testing.T, body, id string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var found *html.Node
	walk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && attr(n, "id") == id {
			found = n
		}
	})
	if found == nil {
		t.Fatal("no section", id)
	}
	return found
}

// withdrawButtons returns the task ids that have a Withdraw button in the section.
func withdrawButtons(sec *html.Node) map[string]bool {
	out := map[string]bool{}
	walk(sec, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "button" && strings.TrimSpace(textOf(n)) == "Withdraw" {
			out[attr(n, "data-on:click")] = true
		}
	})
	return out
}

func TestNeedsYouOffersWithdrawForStoppedTasks(t *testing.T) {
	st, h := testServer(t)
	ctx := t.Context()
	ids := map[string]int64{}
	add := func(status, prState string) {
		b, err := st.CreateBatch(ctx, "fp-"+status+prState, []store.Task{{Repo: "a/b", Name: "n-" + status + prState, Budget: 3}})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
			t.Fatal(err)
		}
		task, ok, err := st.NextQueued(ctx, 10, 10)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		task.Status = status
		if err := st.UpdateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if prState != "" {
			if err := st.SavePR(ctx, store.PR{TaskID: task.ID, Repo: "a/b", Number: int(task.ID), Branch: "b", HeadSHA: "h", BaseBranch: "main", URL: "https://example.org/pull/1", State: prState, CIState: "pending"}); err != nil {
				t.Fatal(err)
			}
		}
		ids[status+prState] = task.ID
	}
	for _, s := range []string{"budget_exhausted", "publish_refused", "needs_scope"} {
		add(s, "")
		add(s, "open")
	}
	add("your_review", "")
	add("ci_failed", "")
	body := get(identified(h), "/").Body.String()
	buttons := withdrawButtons(section(t, body, "needs-you"))
	for key, id := range ids {
		want := !strings.HasSuffix(key, "open") && key != "your_review" && key != "ci_failed"
		click := fmt.Sprintf("@post('/work/%d/withdraw')", id)
		if buttons[click] != want {
			t.Errorf("%s: Withdraw button = %v, want %v", key, buttons[click], want)
		}
	}
}

func TestWithdrawStoppedTaskMovesToFinished(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	task.Status = "publish_refused"
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", fmt.Sprintf("/work/%d/withdraw", task.ID), nil)
	r.Header.Set("Datastar-Request", "true")
	identified(h).ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	body := get(identified(h), "/").Body.String()
	if strings.Contains(textOf(section(t, body, "needs-you")), "Hello") {
		t.Error("still in Needs you")
	}
	fin := section(t, body, "finished")
	if !strings.Contains(textOf(fin), "Hello") || !strings.Contains(textOf(fin), "withdrawn") {
		t.Error("not in Recently finished as withdrawn:", textOf(fin))
	}
}
