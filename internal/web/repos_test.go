package web

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

// tableRows returns the text of each body row of the table with the given id.
func tableRows(t *testing.T, doc *html.Node, id string) [][]string {
	t.Helper()
	var table *html.Node
	walk(doc, func(n *html.Node) {
		if table == nil && n.Type == html.ElementNode && n.Data == "table" && attr(n, "id") == id {
			table = n
		}
	})
	if table == nil {
		t.Fatalf("no table #%s", id)
	}
	var rows [][]string
	for _, tr := range a11yAll(table, "tr") {
		var cells []string
		for _, td := range a11yAll(tr, "td") {
			cells = append(cells, strings.TrimSpace(text(td)))
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	return rows
}

func saveRepoFixtures(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	for _, tg := range []store.Target{
		{Repo: "zed/second", BaseBranch: "trunk", Check: "make test", Coder: "c2", Reviewer: "r2", Budget: 2},
		{Repo: "acme/first", BaseBranch: "main", Check: "make verify", Coder: "c1", Reviewer: "r1", Budget: 3, MergeMethod: "squash"},
	} {
		if err := st.SaveTarget(ctx, tg); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.AddRepository(ctx, "o/untargeted"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRepositoryAttributes(ctx, "acme/first", store.RepositoryAttributes{Purpose: "Delivery engine", Criticality: "critical", Lifecycle: "growing", Priority: "invest"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveGroup(ctx, store.GroupInput{Key: "go-apps", Title: "Go apps"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRepositoryGroups(ctx, "acme/first", []string{"go-apps"}); err != nil {
		t.Fatal(err)
	}
}

func dsPost(h http.Handler, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Datastar-Request", "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func lastEvent(t *testing.T, st *store.Store) string {
	t.Helper()
	events, err := st.RecentEvents(t.Context(), 1)
	if err != nil || len(events) == 0 {
		t.Fatalf("events = %v, %v", events, err)
	}
	return events[0].Summary
}

func TestPortfolioListsEveryRepository(t *testing.T) {
	st, h := testServer(t)
	saveRepoFixtures(t, st)
	h = identified(h)
	w := get(h, "/repos")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	a11yCheckPage(t, w.Body.String(), "Repositories", "Repositories")
	doc := a11yParse(t, w.Body.String())
	rows := tableRows(t, doc, "portfolio")
	want := [][]string{
		{"acme/first", "Delivery engine", "critical", "growing", "invest", "go-apps", "Configured", "None"},
		{"o/untargeted", "—", "Unset", "Unset", "Unset", "—", "—", "None"},
		{"zed/second", "—", "Unset", "Unset", "Unset", "—", "Configured", "None"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows %v", rows)
	}
	for i := range want {
		if strings.Join(rows[i], "|") != strings.Join(want[i], "|") {
			t.Errorf("row %d = %v, want %v", i, rows[i], want[i])
		}
	}
	if len(find(doc, func(n *html.Node) bool { return n.Data == "a" && attr(n, "href") == "/repos/o/untargeted" })) != 1 {
		t.Error("no link to the repository page")
	}
	if len(find(doc, func(n *html.Node) bool { return attr(n, "class") == "badge b-warn" && text(n) == "Unset" })) != 6 {
		t.Error("unset attributes are not marked")
	}
	for _, th := range a11yAll(doc, "th") {
		if text(th) == "GitHub App" {
			t.Error("App column present without GitHub")
		}
	}
	if len(find(doc, func(n *html.Node) bool { return n.Data == "form" && attr(n, "data-action") == "/repos/add" })) != 1 {
		t.Error("no add form")
	}
	// Without the script, a form must not fall back to a GET that puts its
	// values in the URL.
	for _, f := range find(doc, func(n *html.Node) bool { return n.Data == "form" }) {
		if attr(f, "method") != "post" || attr(f, "action") != attr(f, "data-action") {
			t.Errorf("form %q has method %q action %q", attr(f, "data-action"), attr(f, "method"), attr(f, "action"))
		}
	}
	groups := tableRows(t, doc, "groups")
	if len(groups) != 1 || groups[0][0] != "go-apps" || groups[0][1] != "Go apps" || groups[0][3] != "1" {
		t.Errorf("groups %v", groups)
	}
	if len(find(doc, func(n *html.Node) bool { return n.Data == "form" && attr(n, "data-action") == "/groups/save" })) != 1 {
		t.Error("no group form")
	}
	for _, a := range a11yAll(doc, "nav") {
		for _, l := range a11yAll(a, "a") {
			if attr(l, "href") == "/repos" && attr(l, "class") != "on" {
				t.Error("nav link not marked")
			}
		}
	}
}

func TestPortfolioEmpty(t *testing.T) {
	_, h := testServer(t)
	h = identified(h)
	body := get(h, "/repos").Body.String()
	if !strings.Contains(body, "No repositories yet") {
		t.Error("no empty state")
	}
	r := httptest.NewRequest(http.MethodPost, "/repos", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /repos answered %d", w.Code)
	}
}

func TestRepositoryPage(t *testing.T) {
	st, h := testServer(t)
	saveRepoFixtures(t, st)
	if _, err := st.SaveGroup(t.Context(), store.GroupInput{Key: "gui-apps", Title: "GUI apps"}); err != nil {
		t.Fatal(err)
	}
	h = identified(h)
	w := get(h, "/repos/acme/first")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	a11yCheckPage(t, w.Body.String(), "acme/first · Repositories", "Repositories")
	doc := a11yParse(t, w.Body.String())
	if len(find(doc, func(n *html.Node) bool { return n.Data == "a" && attr(n, "href") == "https://github.com/acme/first" })) != 1 {
		t.Error("no GitHub link")
	}
	attrs := find(doc, func(n *html.Node) bool {
		return n.Data == "form" && attr(n, "data-action") == "/repos/acme/first/attributes"
	})
	if len(attrs) != 1 {
		t.Fatal("no attribute form")
	}
	for _, c := range []struct {
		name, selected string
		options        []string
	}{
		{"criticality", "critical", []string{"unset", "critical", "high", "medium", "low"}},
		{"lifecycle", "growing", []string{"unset", "new", "growing", "stable", "infra", "upstream-fork", "retired"}},
		{"priority", "invest", []string{"unset", "invest", "sustain", "hold"}},
	} {
		sel := find(attrs[0], func(n *html.Node) bool { return n.Data == "select" && attr(n, "name") == c.name })
		if len(sel) != 1 {
			t.Fatalf("no select %s", c.name)
		}
		var values []string
		selected := ""
		for _, o := range a11yAll(sel[0], "option") {
			values = append(values, attr(o, "value"))
			for _, a := range o.Attr {
				if a.Key == "selected" {
					selected = attr(o, "value")
				}
			}
		}
		if !slices.Equal(values, c.options) || selected != c.selected {
			t.Errorf("%s options %v selected %q", c.name, values, selected)
		}
	}
	if ta := find(attrs[0], func(n *html.Node) bool { return n.Data == "textarea" && attr(n, "name") == "purpose" }); len(ta) != 1 || text(ta[0]) != "Delivery engine" {
		t.Error("no purpose textarea with the current purpose")
	}
	groups := find(doc, func(n *html.Node) bool {
		return n.Data == "form" && attr(n, "data-action") == "/repos/acme/first/groups"
	})
	if len(groups) != 1 || attr(groups[0], "data-arrays") != "groups" {
		t.Fatal("no group form")
	}
	checked := map[string]bool{}
	for _, in := range find(groups[0], func(n *html.Node) bool { return n.Data == "input" && attr(n, "type") == "checkbox" }) {
		_, on := attrMap(in)["checked"]
		checked[attr(in, "value")] = on
	}
	if len(checked) != 2 || !checked["go-apps"] || checked["gui-apps"] {
		t.Errorf("group checkboxes %v", checked)
	}
	body := w.Body.String()
	for _, s := range []string{"make verify", "trunk", "squash"} {
		if s == "trunk" {
			if strings.Contains(body, s) {
				t.Error("another repository's settings shown")
			}
			continue
		}
		if !strings.Contains(body, s) {
			t.Errorf("delivery settings missing %q", s)
		}
	}
	if body := get(h, "/repos/o/untargeted").Body.String(); !strings.Contains(body, "No target") || !strings.Contains(body, "save_target") {
		t.Error("untargeted repository page doesn't say how to add a target")
	}
	if w := get(h, "/repos/o/missing"); w.Code != 404 {
		t.Errorf("unregistered repository answered %d", w.Code)
	}
}

func attrMap(n *html.Node) map[string]string {
	m := map[string]string{}
	for _, a := range n.Attr {
		m[a.Key] = a.Val
	}
	return m
}

func TestRepositoryActions(t *testing.T) {
	st, h := testServer(t)
	saveRepoFixtures(t, st)
	h = identified(h)
	ctx := t.Context()

	if w := dsPost(h, "/repos/add", `{"repo":"New/Repo"}`); w.Code != 204 || w.Header().Get("Frosty-Location") != "/repos/new/repo" {
		t.Fatalf("add answered %d %q %s", w.Code, w.Header().Get("Frosty-Location"), w.Body)
	}
	if _, err := st.Repository(ctx, "new/repo"); err != nil || lastEvent(t, st) != "Added repository new/repo" {
		t.Fatalf("add didn't register: %v %q", err, lastEvent(t, st))
	}
	if w := dsPost(h, "/repos/add", `{"repo":"NEW/repo"}`); w.Code != 204 {
		t.Fatalf("re-add answered %d", w.Code)
	}
	if repos, _ := st.Repositories(ctx); len(repos) != 4 {
		t.Fatalf("re-add duplicated: %d repositories", len(repos))
	}
	if w := dsPost(h, "/repos/add", `{"repo":"https://github.com/o/r"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "owner/name") {
		t.Errorf("URL answered %d %q", w.Code, w.Body)
	}

	if w := dsPost(h, "/repos/zed/second/attributes", `{"purpose":"Second","criticality":"low","lifecycle":"stable","priority":"hold"}`); w.Code != 204 {
		t.Fatalf("attributes answered %d %s", w.Code, w.Body)
	}
	if r, _ := st.Repository(ctx, "zed/second"); r.Purpose != "Second" || r.Criticality != "low" || lastEvent(t, st) != "Set attributes of zed/second" {
		t.Fatalf("attributes not saved: %+v", r)
	}
	if w := dsPost(h, "/repos/zed/second/attributes", `{"purpose":"x","criticality":"urgent","lifecycle":"stable","priority":"hold"}`); w.Code != 400 {
		t.Errorf("forged criticality answered %d", w.Code)
	}
	if r, _ := st.Repository(ctx, "zed/second"); r.Criticality != "low" || r.Purpose != "Second" {
		t.Error("a rejected change changed the repository")
	}
	if w := dsPost(h, "/repos/o/missing/attributes", `{"criticality":"low","lifecycle":"stable","priority":"hold"}`); w.Code != 404 {
		t.Errorf("unregistered repository answered %d", w.Code)
	}

	if w := dsPost(h, "/groups/save", `{"key":"gui-apps","title":"GUI apps","purpose":"Apps with windows"}`); w.Code != 204 || lastEvent(t, st) != "Saved group gui-apps" {
		t.Fatalf("group save answered %d", w.Code)
	}
	if w := dsPost(h, "/groups/save", `{"key":"GUI Apps","title":"x"}`); w.Code != 400 {
		t.Errorf("bad key answered %d", w.Code)
	}
	if w := dsPost(h, "/repos/zed/second/groups", `{"groups":["gui-apps","go-apps"]}`); w.Code != 204 || lastEvent(t, st) != "Set groups of zed/second" {
		t.Fatalf("groups answered %d", w.Code)
	}
	if r, _ := st.Repository(ctx, "zed/second"); !slices.Equal(r.Groups, []string{"go-apps", "gui-apps"}) {
		t.Fatalf("groups %v", r.Groups)
	}
	if w := dsPost(h, "/repos/zed/second/groups", `{"groups":["nope"]}`); w.Code != 400 {
		t.Errorf("unknown group answered %d", w.Code)
	}
	for _, body := range []string{`{}`, `{"groups":null}`, `{"group":["go-apps"]}`} {
		if w := dsPost(h, "/repos/zed/second/groups", body); w.Code != 400 {
			t.Errorf("%s answered %d", body, w.Code)
		}
	}
	if r, _ := st.Repository(ctx, "zed/second"); len(r.Groups) != 2 {
		t.Fatalf("a request without a groups list changed memberships: %v", r.Groups)
	}
	if w := dsPost(h, "/repos/zed/second/groups", `{"groups":[]}`); w.Code != 204 {
		t.Errorf("clearing answered %d", w.Code)
	}
	if r, _ := st.Repository(ctx, "zed/second"); len(r.Groups) != 0 {
		t.Errorf("clearing left %v", r.Groups)
	}

	r := httptest.NewRequest("POST", "/repos/add", strings.NewReader(`{"repo":"o/x"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("POST without the Datastar header answered %d", w.Code)
	}
}

func TestPortfolioAppWatchAndSuggestions(t *testing.T) {
	g := githubWebServerAt(t, time.Now)
	saveRepoFixtures(t, g.st)
	ctx := t.Context()
	if err := g.st.ReplaceInstallationRepos(ctx, "personal", 73, "acme", []store.InstallationRepo{{FullName: "acme/first"}, {FullName: "acme/third"}, {FullName: "acme/ghp_" + strings.Repeat("a", 30)}}); err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	six := 6
	if _, err := g.st.SaveWatch(ctx, store.WatchInput{Repo: "acme/first", Enabled: &on, EveryHours: &six}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.SaveWatch(ctx, store.WatchInput{Repo: "zed/second", Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	w := get(g.h, "/repos")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	doc := a11yParse(t, w.Body.String())
	rows := tableRows(t, doc, "portfolio")
	if len(rows) != 3 {
		t.Fatalf("rows %v", rows)
	}
	n := len(rows[0])
	if rows[0][n-2] != "personal" || rows[0][n-1] != "Every 6 h" {
		t.Errorf("first row %v", rows[0])
	}
	if rows[2][n-2] != "No App installed" || rows[2][n-1] != "Paused" {
		t.Errorf("third row %v", rows[2])
	}
	var options []string
	for _, o := range find(doc, func(n *html.Node) bool { return n.Data == "option" && n.Parent != nil && n.Parent.Data == "datalist" }) {
		options = append(options, attr(o, "value"))
	}
	if !slices.Equal(options, []string{"acme/third"}) {
		t.Errorf("suggestions %v, want only the unregistered App repository", options)
	}
}
