package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

func reposRows(t *testing.T, body string) (*html.Node, [][]string) {
	t.Helper()
	doc := a11yParse(t, body)
	var rows [][]string
	for _, tr := range a11yAll(doc, "tr") {
		var cells []string
		for _, td := range a11yAll(tr, "td") {
			cells = append(cells, strings.TrimSpace(text(td)))
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	return doc, rows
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
}

func TestReposListsTargetsWithoutGitHub(t *testing.T) {
	st, h := testServer(t)
	saveRepoFixtures(t, st)
	h = identified(h)
	w := get(h, "/repos")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	doc, rows := reposRows(t, w.Body.String())
	a11yCheckPage(t, w.Body.String(), "Repositories", "Repositories")
	if len(rows) != 2 || rows[0][0] != "acme/first" || rows[1][0] != "zed/second" {
		t.Fatalf("rows %v", rows)
	}
	for i, want := range [][]string{
		{"acme/first", "main", "make verify", "c1", "r1", "3", "squash", "None"},
		{"zed/second", "trunk", "make test", "c2", "r2", "2", "Repository default", "None"},
	} {
		got := rows[i][:len(rows[i])-1]
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("row %d = %v, want %v", i, got, want)
		}
		if !strings.Contains(rows[i][len(rows[i])-1], "UTC") && !strings.Contains(rows[i][len(rows[i])-1], ":") {
			t.Errorf("saved time %q", rows[i][len(rows[i])-1])
		}
	}
	for _, th := range a11yAll(doc, "th") {
		if text(th) == "GitHub App" {
			t.Error("App column present without GitHub")
		}
	}
	var link, code, timeEl, title bool
	walk(doc, func(n *html.Node) {
		if n.Type != html.ElementNode {
			return
		}
		switch n.Data {
		case "a":
			link = link || attr(n, "href") == "https://github.com/acme/first"
		case "code":
			code = code || text(n) == "make verify"
		case "time":
			timeEl = timeEl || attr(n, "datetime") != ""
		case "span":
			title = title || strings.Contains(attr(n, "title"), "squash, merge and rebase")
		}
	})
	if !link || !code || !timeEl || !title {
		t.Errorf("link=%v code=%v time=%v title=%v", link, code, timeEl, title)
	}
	for _, tag := range []string{"form", "button"} {
		if len(a11yAll(doc, tag)) != 0 {
			t.Errorf("page has <%s>", tag)
		}
	}
	for _, a := range a11yAll(doc, "nav") {
		for _, l := range a11yAll(a, "a") {
			if attr(l, "href") == "/repos" && attr(l, "class") != "on" {
				t.Error("nav link not marked")
			}
		}
	}
}

func TestReposEmptyAndReadOnly(t *testing.T) {
	_, h := testServer(t)
	h = identified(h)
	if body := get(h, "/repos").Body.String(); !strings.Contains(body, "save_target") {
		t.Error("no empty state")
	}
	r := httptest.NewRequest(http.MethodPost, "/repos", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST answered %d", w.Code)
	}
}

func TestReposAppAndWatchColumns(t *testing.T) {
	g := githubWebServerAt(t, time.Now)
	saveRepoFixtures(t, g.st)
	ctx := t.Context()
	if err := g.st.ReplaceInstallationRepos(ctx, "personal", 73, "acme", []store.InstallationRepo{{FullName: "acme/first"}}); err != nil {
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
	doc, rows := reposRows(t, w.Body.String())
	if len(rows) != 2 {
		t.Fatalf("rows %v", rows)
	}
	n := len(rows[0])
	if rows[0][n-3] != "personal" || rows[0][n-2] != "Every 6 h" {
		t.Errorf("first row %v", rows[0])
	}
	if rows[1][n-3] != "No App installed" || rows[1][n-2] != "Paused" {
		t.Errorf("second row %v", rows[1])
	}
	warn := false
	walk(doc, func(x *html.Node) {
		warn = warn || (x.Type == html.ElementNode && attr(x, "class") == "badge b-warn" && text(x) == "No App installed")
	})
	if !warn {
		t.Error("no warning badge")
	}
}
