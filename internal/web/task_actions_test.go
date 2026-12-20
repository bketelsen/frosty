package web

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

func hasClass(n *html.Node, class string) bool {
	return n.Type == html.ElementNode && slices.Contains(strings.Fields(attr(n, "class")), class)
}

func find(n *html.Node, match func(*html.Node) bool) []*html.Node {
	var out []*html.Node
	if match(n) {
		out = append(out, n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, find(c, match)...)
	}
	return out
}

// actionsIn lists the buttons and links with class btn under n, ignoring
// navigation links that are not task actions.
func actionsIn(n *html.Node) []string {
	var out []string
	for _, b := range find(n, func(n *html.Node) bool {
		return hasClass(n, "btn") && (n.Data == "a" || n.Data == "button")
	}) {
		label := strings.TrimSpace(text(b))
		if label == "Details" {
			continue
		}
		out = append(out, label+" -> "+attr(b, "href")+attr(b, "data-on:click"))
	}
	slices.Sort(out)
	return out
}

func parse(t *testing.T, body string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// workRow returns the Work page row that links to the task.
func workRow(t *testing.T, doc *html.Node, id string) *html.Node {
	t.Helper()
	for _, row := range find(doc, func(n *html.Node) bool { return hasClass(n, "row") }) {
		links := find(row, func(n *html.Node) bool { return n.Data == "a" && attr(n, "href") == "/tasks/"+id })
		if len(links) > 0 {
			return row
		}
	}
	t.Fatalf("no Work row for task %s", id)
	return nil
}

func TestTaskPageOffersTheWorkRowActions(t *testing.T) {
	for _, tc := range []struct {
		status string
		setup  func(*testing.T, *store.Store, *store.Task)
		want   []string
	}{
		{"error", func(t *testing.T, st *store.Store, task *store.Task) {
			task.Error = "agent crashed"
			if _, err := st.SaveStep(t.Context(), store.Step{TaskID: task.ID, Name: "implement", Round: 1, Status: "running", RunID: "run-1"}); err != nil {
				t.Fatal(err)
			}
		}, []string{"Retry", "Withdraw", "Stop"}},
		{"running", nil, []string{"Stop"}},
		{"your_review", func(t *testing.T, st *store.Store, task *store.Task) {
			if err := st.SavePR(t.Context(), taskPR(*task)); err != nil {
				t.Fatal(err)
			}
		}, []string{"Review diff", "Review and approve →", "Review and merge →"}},
		{"merged", nil, nil},
	} {
		t.Run(tc.status, func(t *testing.T) {
			st, h := testServer(t)
			task := running(t, st)
			task.Status = tc.status
			if tc.status == "your_review" {
				task.Step = "ci"
			}
			if tc.setup != nil {
				tc.setup(t, st, &task)
			}
			if err := st.UpdateTask(t.Context(), task); err != nil {
				t.Fatal(err)
			}
			h = identified(h)
			row := workRow(t, parse(t, get(h, "/").Body.String()), "1")
			want := actionsIn(row)
			doc := parse(t, get(h, "/tasks/1").Body.String())
			got := actionsIn(find(doc, func(n *html.Node) bool { return attr(n, "id") == "task-actions" })[0])
			if !slices.Equal(got, want) {
				t.Errorf("task page actions\n got %q\nwant %q", got, want)
			}
			if len(got) != len(tc.want) {
				t.Errorf("actions %q, want labels %q", got, tc.want)
			}
			for i, label := range tc.want {
				if !slices.ContainsFunc(got, func(a string) bool { return strings.HasPrefix(a, label+" ->") }) {
					t.Errorf("missing action %d %q in %q", i, label, got)
				}
			}
			if !strings.Contains(get(h, "/tasks/1").Body.String(), `@get('/live/tasks/1')`) {
				t.Error("task page does not open its live stream")
			}
		})
	}
}

func TestLiveTaskStreamsUpdates(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	r, cancel := openStreamAt(t, h, "/live/tasks/1")
	defer cancel()
	first := readPatch(t, r)
	if !strings.Contains(first, `id="task-content"`) || !strings.Contains(first, `id="live"`) || !strings.Contains(first, "/work/1/stop") {
		t.Fatalf("initial patch: %s", first)
	}
	task.Status, task.Error = "error", "agent crashed"
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if frame := readPatch(t, r); !strings.Contains(frame, "agent crashed") || !strings.Contains(frame, "/work/1/retry") {
		t.Fatalf("update: %s", frame)
	}
	if err := st.SavePR(t.Context(), taskPR(task)); err != nil {
		t.Fatal(err)
	}
	if frame := readPatch(t, r); !strings.Contains(frame, "PR #42") {
		t.Fatalf("PR update: %s", frame)
	}
}

func TestLiveTaskRequiresIdentityAndTask(t *testing.T) {
	_, h := testServer(t)
	if get(h, "/live/tasks/1").Code != 403 {
		t.Error("anonymous live task access")
	}
	for _, path := range []string{"/live/tasks/0", "/live/tasks/no", "/live/tasks/999"} {
		if got := get(identified(h), path).Code; got != 404 {
			t.Errorf("GET %s returned %d", path, got)
		}
	}
}

// Datastar morphs the patched task body and would reset a disclosure the
// reader opened or closed; data-preserve-attr="open" keeps the reader's choice.
func TestTaskPageKeepsDisclosureState(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	if _, err := st.SaveStep(t.Context(), store.Step{TaskID: task.ID, Name: "implement", Status: "done", Round: 1, Try: 1, Outcome: "ok"}); err != nil {
		t.Fatal(err)
	}
	doc := parse(t, get(identified(h), "/tasks/1").Body.String())
	details := find(doc, func(n *html.Node) bool { return n.Data == "details" })
	if len(details) < 2 {
		t.Fatalf("want Specification and Outcome disclosures, got %d", len(details))
	}
	for _, d := range details {
		if attr(d, "data-preserve-attr") != "open" {
			t.Errorf("disclosure %q does not preserve its open state", strings.TrimSpace(text(d)))
		}
	}
}

// When a task gets its first PR the new section is inserted before Plan.
// Datastar's morph pairs unkeyed siblings by tag and position, which would
// reuse the old Plan element for the PR and reset the reader's disclosures.
// It pairs elements with ids by id, so every section and disclosure needs a
// stable id, and the ids present before the PR must survive it.
func TestTaskPageKeepsDisclosuresWhenPRAppears(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	if _, err := st.SaveStep(t.Context(), store.Step{TaskID: task.ID, Name: "implement", Status: "done", Round: 1, Try: 1, Outcome: "ok"}); err != nil {
		t.Fatal(err)
	}
	r, cancel := openStreamAt(t, h, "/live/tasks/1")
	defer cancel()
	before := parse(t, readPatch(t, r))
	if err := st.SavePR(t.Context(), taskPR(task)); err != nil {
		t.Fatal(err)
	}
	after := parse(t, readPatch(t, r))
	if len(find(after, func(n *html.Node) bool { return attr(n, "id") == "task-pr" })) != 1 {
		t.Fatal("PR section did not appear")
	}
	ids := func(doc *html.Node) map[string]bool {
		m := map[string]bool{}
		for _, n := range find(doc, func(n *html.Node) bool { return n.Data == "section" || n.Data == "details" }) {
			id := attr(n, "id")
			if id == "" {
				t.Errorf("%s %q has no id, so the morph pairs it by position", n.Data, strings.TrimSpace(text(n)))
			}
			m[id] = true
		}
		return m
	}
	b, a := ids(before), ids(after)
	for _, want := range []string{"task-spec", "task-plan", "task-steps", "step-1-outcome"} {
		if !b[want] || !a[want] {
			t.Errorf("id %q must exist before and after the PR appears", want)
		}
	}
	for id := range b {
		if !a[id] {
			t.Errorf("id %q disappeared when the PR appeared", id)
		}
	}
}
