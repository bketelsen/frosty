package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

// actionsButtons returns every button under doc by its trimmed label, and
// fails if any button still sends a Datastar @post.
func actionsButtons(t *testing.T, doc *html.Node) map[string][]*html.Node {
	t.Helper()
	out := map[string][]*html.Node{}
	walk(doc, func(n *html.Node) {
		if n.Type != html.ElementNode || n.Data != "button" {
			return
		}
		if strings.Contains(attr(n, "data-on:click"), "@post") {
			t.Errorf("button %q still uses @post", strings.TrimSpace(text(n)))
		}
		label := strings.TrimSpace(text(n))
		out[label] = append(out[label], n)
	})
	return out
}

func actionsWant(t *testing.T, btns map[string][]*html.Node, label, path string, confirm bool) {
	t.Helper()
	for _, b := range btns[label] {
		if attr(b, "data-action") != path {
			continue
		}
		if has := actionsAttrPresent(b, "data-confirm"); has != confirm {
			t.Errorf("%s %s: data-confirm present = %v, want %v", label, path, has, confirm)
		}
		return
	}
	t.Errorf("no %s button with data-action %q", label, path)
}

func actionsAttrPresent(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func TestActionsLayoutHasResultAndScript(t *testing.T) {
	_, h := testServer(t)
	body := get(identified(h), "/").Body.String()
	doc := parse(t, body)
	if n := find(doc, func(n *html.Node) bool {
		return attr(n, "id") == "action-result" && attr(n, "role") == "status" && n.Data == "p"
	}); len(n) != 1 {
		t.Error("layout needs one <p id=action-result role=status>")
	}
	if !strings.Contains(body, `src="/static/actions.js"`) {
		t.Error("layout does not load actions.js")
	}
}

func TestActionsTaskButtons(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	task.Status = "error"
	task.Error = "agent crashed"
	if _, err := st.SaveStep(t.Context(), store.Step{TaskID: task.ID, Name: "implement", Round: 1, Status: "running", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	for _, page := range []string{"/", "/tasks/1"} {
		btns := actionsButtons(t, parse(t, get(identified(h), page).Body.String()))
		actionsWant(t, btns, "Retry", "/work/1/retry", false)
		actionsWant(t, btns, "Withdraw", "/work/1/withdraw", true)
		actionsWant(t, btns, "Stop", "/work/1/stop", true)
	}
}

func TestActionsRunNextButton(t *testing.T) {
	st, h := testServer(t)
	b := batchFixture(t, st)
	if err := st.DecideBatch(t.Context(), b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	btns := actionsButtons(t, parse(t, get(identified(h), "/").Body.String()))
	actionsWant(t, btns, "Run next", "/work/1/prioritize", false)
}

func TestActionsQuestionWithdrawAndRerunDismiss(t *testing.T) {
	d, _ := questionDashboard(t, "free_text")
	btns := actionsButtons(t, parse(t, get(d, "/").Body.String()))
	actionsWant(t, btns, "Withdraw", "/work/1/withdraw", true)

	f := prtest.New(t, "frostyard", false)
	d = humanDashboard(t, f)
	id, err := f.RequestRerun(t.Context(), store.Rerun{Repo: f.PR.Repo, RunID: 42, HeadSHA: f.PR.HeadSHA, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.TransitionRerun(t.Context(), id, "requested", "unknown"); err != nil {
		t.Fatal(err)
	}
	btns = actionsButtons(t, parse(t, get(d, "/").Body.String()))
	actionsWant(t, btns, "Dismiss", "/reruns/1/dismiss", true)
}

func TestActionsBatchDenyConfirms(t *testing.T) {
	d := humanDashboard(t, nil)
	d.register(t)
	if _, err := d.st.CreateBatch(t.Context(), "bd", manyTasks(2)); err != nil {
		t.Fatal(err)
	}
	doc := parse(t, get(d, "/batches/1").Body.String())
	actionsButtons(t, doc)
	deny := find(doc, func(n *html.Node) bool { return n.Data == "button" && attr(n, "data-kind") == "deny" })
	if len(deny) != 1 || !actionsAttrPresent(deny[0], "data-confirm") {
		t.Error("Batch Deny needs data-confirm")
	}
}

func TestActionsMemoryButtonsAndKeys(t *testing.T) {
	d := newMemDash(t, true, true)
	seedSnapshot(t, d.st)
	keys := []string{"a\rb", "a\nb", "k\U000E0067"}
	for _, k := range keys {
		if _, err := d.st.SaveFinding(t.Context(), store.FindingInput{Key: k, Title: "T", Problem: "p", Repo: "frostyard/sled"}); err != nil {
			t.Fatal(err)
		}
		if err := d.st.DeferFinding(t.Context(), k, "busy", "later"); err != nil {
			t.Fatal(err)
		}
	}
	w := get(d, "/memory")
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	btns := actionsButtons(t, parse(t, w.Body.String()))
	var got []string
	for _, b := range btns["Un-defer"] {
		if attr(b, "data-action") != "/memory/findings/undefer" || actionsAttrPresent(b, "data-confirm") {
			t.Errorf("Un-defer attributes wrong: %v", b.Attr)
		}
		var p struct{ Key string }
		if err := json.Unmarshal([]byte(attr(b, "data-payload")), &p); err != nil {
			t.Fatal(err)
		}
		got = append(got, p.Key)
	}
	for _, k := range keys {
		found := false
		for _, g := range got {
			found = found || g == k
		}
		if !found {
			t.Errorf("no Un-defer button posts key %q; got %q", k, got)
		}
	}
	pause := btns["Pause"]
	if len(pause) != 1 || attr(pause[0], "data-action") != "/memory/watches/pause" || actionsAttrPresent(pause[0], "data-confirm") {
		t.Fatalf("Pause button wrong: %v", pause)
	}
	if attr(pause[0], "data-payload") != `{"paused":true,"repo":"frostyard/sled"}` {
		t.Errorf("pause payload %q", attr(pause[0], "data-payload"))
	}
}
