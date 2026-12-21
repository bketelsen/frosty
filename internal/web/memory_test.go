package web

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

func TestMemoryPageShowsPlanSummaryAndDoneWhen(t *testing.T) {
	st, h := testServer(t)
	c := t.Context()
	_, err := st.SaveInitiative(c, store.InitiativeInput{Key: "i", Title: "Plan", Summary: "Make releases predictable.", DoneWhen: "Twice weekly"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.SaveMilestone(c, store.MilestoneInput{Key: "m", Initiative: "i", Title: "First release", Acceptance: "Install succeeds"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.SaveFinding(c, store.FindingInput{Key: "issue", Repo: "a/b", Title: "T", Problem: "P"}); err != nil {
		t.Fatal(err)
	}
	if _, err = st.SaveInitiative(c, store.InitiativeInput{Key: "i", Title: "Plan", Summary: "Make releases predictable.", DoneWhen: "Twice weekly", BlockedBy: []string{"issue"}}); err != nil {
		t.Fatal(err)
	}
	w := get(identified(h), "/memory")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{`data-init="@get('/live/memory')"`, "Plan", "Make releases predictable.", "Done when", "Twice weekly", "0/1", "First release", "Install succeeds", "Blocked by", "issue"} {
		_, tail, ok := strings.Cut(body, want)
		if !ok {
			t.Fatalf("missing or out of order %s", want)
		}
		body = tail
	}
}

func TestMemoryPageEscapesSnapshotText(t *testing.T) {
	st, h := testServer(t)
	c := t.Context()
	_, err := st.SaveWatch(c, store.WatchInput{Repo: "a/b"})
	if err != nil {
		t.Fatal(err)
	}
	err = st.SaveSnapshot(c, store.Snapshot{ID: "s", Repo: "a/b", ObservedAt: time.Now()}, []store.SnapshotItem{{Kind: "issue", Title: "<script>bad()</script>"}})
	if err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/memory").Body.String()
	if !strings.Contains(body, "&lt;script&gt;bad()&lt;/script&gt;") || strings.Contains(body, "<script>bad()") {
		t.Fatal("snapshot text missing or unsafe")
	}
}

func postMemory(h http.Handler, path, body, header, site string) int {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if header != "" {
		r.Header.Set("Datastar-Request", header)
	}
	r.Header.Set("Sec-Fetch-Site", site)
	w := httptest.NewRecorder()
	identified(h).ServeHTTP(w, r)
	return w.Code
}

const pausePath = "/memory/watches/pause"
const undeferPath = "/memory/findings/undefer"

func TestPauseWatchAction(t *testing.T) {
	st, h := testServer(t)
	_, err := st.SaveWatch(t.Context(), store.WatchInput{Repo: "frostyard/sled"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"true", "false"} {
		code := postMemory(h, pausePath, `{"repo":"frostyard/sled","paused":`+v+`}`, "true", "same-origin")
		ws, err := st.Watches(t.Context())
		if code/100 != 2 || err != nil || ws[0].Enabled != (v == "false") {
			t.Fatal(code, ws, err)
		}
	}
	events, err := st.RecentEvents(t.Context(), 2)
	if err != nil || len(events) != 2 || events[0].Summary != "Resumed watch frostyard/sled" || events[1].Summary != "Paused watch frostyard/sled" {
		t.Fatal(events, err)
	}
}

func TestUndeferFindingAction(t *testing.T) {
	st, h := testServer(t)
	c := t.Context()
	_, err := st.SaveFinding(c, store.FindingInput{Key: "frostyard/sled#12", Title: "Bug", Problem: "failure", Repo: "frostyard/sled"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeferFinding(c, "frostyard/sled#12", "busy", "later"); err != nil {
		t.Fatal(err)
	}
	code := postMemory(h, undeferPath, `{"key":"frostyard/sled#12"}`, "true", "same-origin")
	fs, err := st.Findings(c, "", "open")
	if code/100 != 2 || err != nil || len(fs) != 1 {
		t.Fatal(code, err)
	}
	events, err := st.RecentEvents(c, 1)
	if err != nil || len(events) != 1 || events[0].Summary != "Reopened deferred finding frostyard/sled#12" {
		t.Fatal(events, err)
	}
}

func TestPostWithoutDatastarHeaderForbidden(t *testing.T) {
	_, h := testServer(t)
	for _, p := range []string{pausePath, undeferPath} {
		if got := postMemory(h, p, "{}", "", "same-origin"); got != 403 {
			t.Error(p, got)
		}
	}
}

func TestCrossSitePostForbidden(t *testing.T) {
	_, h := testServer(t)
	for _, p := range []string{pausePath, undeferPath} {
		if got := postMemory(h, p, "{}", "true", "cross-site"); got != 403 {
			t.Error(p, got)
		}
	}
}

func TestLiveMemoryStreamsOnChange(t *testing.T) {
	st, h := testServer(t)
	server := httptest.NewServer(identified(h))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/live/memory", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.Status)
	}
	r := bufio.NewReader(resp.Body)
	readPatch(t, r)
	_, err = st.SaveWatch(t.Context(), store.WatchInput{Repo: "a/b"})
	if err != nil {
		t.Fatal(err)
	}
	frame := readPatch(t, r)
	for _, want := range []string{`id="watches"`, `id="findings"`, `id="plans"`, "a/b"} {
		if !strings.Contains(frame, want) {
			t.Error(want)
		}
	}
	cancel()
	for deadline := time.Now().Add(time.Second); st.ChangeSubscribers() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("subscriber leaked")
		}
	}
}

func watchBadges(t *testing.T, body string) []*html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var badges []*html.Node
	walk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "span" && strings.Contains(" "+attr(n, "class")+" ", " badge ") && (strings.Contains(attr(n, "class"), "b-ok") || strings.Contains(attr(n, "class"), "b-warn")) {
			badges = append(badges, n)
		}
	})
	return badges
}

func TestMemoryBadgeShowsWhatWasChecked(t *testing.T) {
	st, h := testServer(t)
	c := t.Context()
	at := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	for _, repo := range []string{"a/quiet", "a/flagged"} {
		if _, err := st.SaveWatch(c, store.WatchInput{Repo: repo}); err != nil {
			t.Fatal(err)
		}
		snap := store.Snapshot{ID: "s-" + repo[2:], Repo: repo, DefaultBranch: "trunk", State: "active", ObservedAt: at, PullRequests: 3, Runs: 7, FailedWorkflows: 2}
		if repo == "a/quiet" {
			snap.PullRequests, snap.FailedWorkflows = 0, 0
		}
		if err := st.SaveSnapshot(c, snap, nil); err != nil {
			t.Fatal(err)
		}
		attention := ""
		if repo == "a/flagged" {
			attention = "Open PRs: 3, Failing workflows: 2"
		}
		if err := st.UpdateWatchResult(c, repo, at, at.Add(time.Hour), attention, ""); err != nil {
			t.Fatal(err)
		}
	}
	body := get(identified(h), "/memory").Body.String()
	if strings.Contains(body, "Quiet") {
		t.Fatal("Quiet still shown")
	}
	badges := watchBadges(t, body)
	if len(badges) != 2 {
		t.Fatalf("got %d badges", len(badges))
	}
	var ok, warn *html.Node
	for _, b := range badges {
		if strings.Contains(attr(b, "class"), "b-ok") {
			ok = b
		} else {
			warn = b
		}
	}
	if ok == nil || text(ok) != "0 open PRs · 0 failing workflows" || attr(ok, "title") != "Newest run of each workflow among the last 7 runs on trunk. Issues are not checked." {
		t.Fatalf("ok badge wrong: %q", text(ok))
	}
	if warn == nil || text(warn) != "Open PRs: 3, Failing workflows: 2" {
		t.Fatal("flag missing")
	}
}

// hrefsByText parses a page and maps each link's text to its href.
func hrefsByText(t *testing.T, page string) map[string]string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	hrefs := map[string]string{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" && n.FirstChild != nil {
			for _, a := range n.Attr {
				if a.Key == "href" {
					hrefs[n.FirstChild.Data] = a.Val
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)
	return hrefs
}

func TestMemoryPageShowsFindingScopes(t *testing.T) {
	st, h := testServer(t)
	c := t.Context()
	for _, g := range []string{"gui-apps", "org"} {
		if _, err := st.SaveGroup(c, store.GroupInput{Key: g, Title: g}); err != nil {
			t.Fatal(err)
		}
	}
	for key, scopes := range map[string][]store.MemoryScope{
		"by-repo":      {{Kind: "repository", Repo: "o/app"}},
		"by-group":     {{Kind: "group", Group: "gui-apps"}},
		"by-org":       {{Kind: "org"}},
		"by-org-group": {{Kind: "group", Group: "org"}},
	} {
		if _, err := st.SaveFinding(c, store.FindingInput{Key: key, Scopes: scopes, Title: "Title " + key, Problem: "P"}); err != nil {
			t.Fatal(err)
		}
	}
	body := get(identified(h), "/memory").Body.String()
	// A group may be named org; the org scope reads "whole org".
	for key, scope := range map[string]string{"by-repo": "o/app", "by-group": "gui-apps", "by-org": "whole org", "by-org-group": "org"} {
		_, row, ok := strings.Cut(body, "Title "+key+"<")
		if !ok {
			t.Fatalf("finding %s missing", key)
		}
		row, _, _ = strings.Cut(row, `class="badge`)
		if !strings.Contains(row, `<span class="scope">`+scope+`</span>`) {
			t.Errorf("finding %s row doesn't show scope %s: %s", key, scope, row)
		}
	}
}

func TestMemoryPageShowsRelations(t *testing.T) {
	st, h := testServer(t)
	c := t.Context()
	if _, err := st.SaveFinding(c, store.FindingInput{Key: "k", Repo: "a/b", Title: "T", Problem: "P"}); err != nil {
		t.Fatal(err)
	}
	if err := st.ResolveFinding(c, "k", "resolved", "fixed", []string{"frostyard/nsl#142"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveInitiative(c, store.InitiativeInput{Key: "i", Title: "Plan", Summary: "S", DoneWhen: "D", BlockedBy: []string{"k"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveMilestone(c, store.MilestoneInput{Key: "first", Initiative: "i", Title: "First", Acceptance: "A", Status: "done"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveMilestone(c, store.MilestoneInput{Key: "second", Initiative: "i", Title: "Second", Acceptance: "A", Prerequisites: []string{"first"}}); err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/memory").Body.String()
	if got := hrefsByText(t, body)["frostyard/nsl#142"]; got != "https://github.com/frostyard/nsl/pull/142" {
		t.Errorf("fixed-by PR links to %q", got)
	}
	for _, want := range []string{"Fixed by", "Next · <b>Second</b>", "after first", "Blocked by", "k"} {
		_, tail, ok := strings.Cut(body, want)
		if !ok {
			t.Fatalf("missing or out of order %q", want)
		}
		body = tail
	}
}

func TestMemoryPageScrubsFindingKeys(t *testing.T) {
	st, h := testServer(t)
	if _, err := st.SaveFinding(t.Context(), store.FindingInput{Key: "password=example", Repo: "a/b", Title: "T", Problem: "P"}); err != nil {
		t.Fatal(err)
	}
	if body := get(identified(h), "/memory").Body.String(); strings.Contains(body, "password=example") {
		t.Fatal("the page shows a credential-shaped finding key")
	}
}

func TestMemoryPageFindingAnchorsAreDistinct(t *testing.T) {
	st, h := testServer(t)
	c := t.Context()
	for _, k := range []string{"password=one", "password=two", "k"} {
		if _, err := st.SaveFinding(c, store.FindingInput{Key: k, Repo: "a/b", Title: "T " + k, Problem: "P"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.SaveInitiative(c, store.InitiativeInput{Key: "i", Title: "Plan", Summary: "S", DoneWhen: "D", BlockedBy: []string{"k"}}); err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/memory").Body.String()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]int{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			for _, a := range n.Attr {
				if a.Key == "id" && strings.HasPrefix(a.Val, "finding-") {
					ids[a.Val]++
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(doc)
	if len(ids) != 3 {
		t.Fatalf("finding ids = %v, want 3 distinct", ids)
	}
	href := hrefsByText(t, body)["k"]
	if ids[strings.TrimPrefix(href, "#")] != 1 {
		t.Fatalf("blocker k links to %q, which is no finding row (ids %v)", href, ids)
	}
}
