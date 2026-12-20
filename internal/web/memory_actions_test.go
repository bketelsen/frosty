package web

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/memory"
	"github.com/bketelsen/frosty/internal/passkey"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

// snapReader is a fake GitHub for the collector, reviews and reruns.
type snapReader struct{ ghread.Reader }

func (snapReader) JSON(_ context.Context, repo, path string, _ url.Values, out any) (bool, error) {
	body := ""
	switch path {
	case "":
		body = `{"full_name":"` + repo + `","default_branch":"main"}`
	case "/issues":
		body = `[{"number":7,"pull_request":{},"title":"Fresh PR"}]`
	case "/actions/runs":
		body = `{"workflow_runs":[{"id":900,"workflow_id":1,"run_number":1,"status":"completed","conclusion":"failure","name":"ci"}]}`
	case "/pulls/7":
		body = `{"number":7,"title":"Fresh PR","head":{"sha":"` + prtest.Head + `","ref":"topic"},"base":{"sha":"` + prtest.MergeBase + `","ref":"main"}}`
	case "/actions/runs/900":
		body = `{"id":900,"head_sha":"` + prtest.Head + `","run_attempt":1,"status":"completed","conclusion":"failure","name":"ci","event":"push"}`
	default:
		return false, fmt.Errorf("unexpected path %s", path)
	}
	return false, json.Unmarshal([]byte(body), out)
}

type memDash struct {
	http.Handler
	st *store.Store
}

// newMemDash wires the memory page with each action's dependency optional.
func newMemDash(t *testing.T, github, passkeys bool) memDash {
	t.Helper()
	f := prtest.New(t, "frostyard", false)
	s, err := New(f.Store, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if github {
		s.WithGitHub(GitHubDeps{Client: f.Client, Store: f.Store, Users: f.Users})
		s.WithReader(snapReader{})
		c := &memory.Collector{Store: f.Store, Reader: snapReader{}, Now: func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }}
		s.WithRefresh(c.Refresh)
	}
	if passkeys {
		keys, err := passkey.New(f.Store, "dashboard.test", "https://dashboard.test", "owner")
		if err != nil {
			t.Fatal(err)
		}
		s.keys = keys
	}
	return memDash{identified(s.Handler()), f.Store}
}

func (d memDash) post(path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Datastar-Request", "true")
	w := httptest.NewRecorder()
	d.ServeHTTP(w, r)
	return w
}

func seedSnapshot(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := t.Context()
	if _, err := st.SaveWatch(ctx, store.WatchInput{Repo: "frostyard/sled"}); err != nil {
		t.Fatal(err)
	}
	items := []store.SnapshotItem{
		{Kind: "pull_request", Ref: "pr:frostyard/sled#42", URL: "https://github.com/frostyard/sled/pull/42", Title: "Tracked"},
		{Kind: "pull_request", Ref: "pr:frostyard/sled#7", URL: "https://github.com/frostyard/sled/pull/7", Title: "Untracked"},
		{Kind: "pull_request", Ref: "pr:other/repo#3", URL: "https://github.com/other/repo/pull/3", Title: "Elsewhere"},
		{Kind: "run", Ref: "run:frostyard/sled#900", URL: "https://github.com/frostyard/sled/actions/runs/900", Title: "Failed run", Conclusion: "failure"},
		{Kind: "run", Ref: "run:frostyard/sled#901", URL: "https://github.com/frostyard/sled/actions/runs/901", Title: "Good run", Conclusion: "success"},
		{Kind: "run", Ref: "run:frostyard/sled#abc", URL: "https://github.com/x", Title: "Bad ref run", Conclusion: "failure"},
		{Kind: "issue", Ref: "issue:frostyard/sled#8", URL: "https://github.com/frostyard/sled/issues/8", Title: "An issue"},
	}
	if err := st.SaveSnapshot(ctx, store.Snapshot{ID: "s", Repo: "frostyard/sled", ObservedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}, items); err != nil {
		t.Fatal(err)
	}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func walk(n *html.Node, visit func(*html.Node)) {
	visit(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c, visit)
	}
}

func text(n *html.Node) string {
	var b strings.Builder
	walk(n, func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
	})
	return b.String()
}

// memoryButtons maps each action kind to its buttons, and each snapshot
// item title to the href of its link and the actions inside its row.
type memoryView struct {
	check   []string // repos with Check now
	hrefs   map[string]string
	actions map[string][]string
}

func parseMemory(t *testing.T, body string) memoryView {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	v := memoryView{hrefs: map[string]string{}, actions: map[string][]string{}}
	walk(doc, func(n *html.Node) {
		if n.Type != html.ElementNode {
			return
		}
		if n.Data == "button" && attr(n, "data-memory-action") == "check" {
			v.check = append(v.check, attr(n, "data-repo"))
		}
		if n.Data == "li" && n.Parent != nil && attr(n.Parent, "class") == "snapshot-items" {
			title := ""
			walk(n, func(c *html.Node) {
				if c.Type != html.ElementNode {
					return
				}
				if c.Data == "a" {
					title, v.hrefs[text(c)] = text(c), attr(c, "href")
				}
				if c.Data == "button" {
					v.actions[title] = append(v.actions[title], attr(c, "data-memory-action"))
				}
			})
		}
	})
	return v
}

func TestMemoryPageSnapshotActions(t *testing.T) {
	d := newMemDash(t, true, true)
	seedSnapshot(t, d.st)
	w := get(d, "/memory")
	v := parseMemory(t, w.Body.String())
	if len(v.check) != 1 || v.check[0] != "frostyard/sled" {
		t.Fatal("Check now missing", v.check)
	}
	if v.hrefs["Tracked"] != "/prs/frostyard/sled/42" || len(v.actions["Tracked"]) != 0 {
		t.Fatal("tracked PR", v.hrefs["Tracked"], v.actions["Tracked"])
	}
	if v.hrefs["Untracked"] != "https://github.com/frostyard/sled/pull/7" || strings.Join(v.actions["Untracked"], ",") != "review" {
		t.Fatal("untracked PR", v.hrefs["Untracked"], v.actions["Untracked"])
	}
	if len(v.actions["Elsewhere"]) != 0 || v.hrefs["Elsewhere"] != "https://github.com/other/repo/pull/3" {
		t.Fatal("PR outside the watch gets no action")
	}
	if strings.Join(v.actions["Failed run"], ",") != "rerun" || len(v.actions["Good run"]) != 0 || len(v.actions["Bad ref run"]) != 0 || len(v.actions["An issue"]) != 0 {
		t.Fatal("run actions", v.actions)
	}
	if !strings.Contains(w.Body.String(), "Pause") {
		t.Fatal("Pause missing")
	}
	// A tracked link never leads to a 404.
	if w := get(d, v.hrefs["Tracked"]); w.Code == http.StatusNotFound {
		t.Fatal("tracked PR link is a 404")
	}
	// The live fragment carries the same buttons, so actions survive a patch.
	server := httptest.NewServer(d)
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
	frame := readPatch(t, bufio.NewReader(resp.Body))
	for _, want := range []string{`data-memory-action="check"`, `data-memory-action="review"`, `data-memory-action="rerun"`, `href="/prs/frostyard/sled/42"`} {
		if !strings.Contains(frame, want) {
			t.Error("live update lost", want)
		}
	}
}

func TestMemoryActionsAbsentWithoutDependencies(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		github, passkeys     bool
		check, review, rerun bool
		rerunRoute           bool // /reruns/request exists whenever passkeys do
	}{
		{"none", false, false, false, false, false, false},
		{"github only", true, false, true, true, false, false},
		{"passkeys only", false, true, false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newMemDash(t, tc.github, tc.passkeys)
			seedSnapshot(t, d.st)
			body := get(d, "/memory").Body.String()
			for action, want := range map[string]bool{"check": tc.check, "review": tc.review, "rerun": tc.rerun} {
				if got := strings.Contains(body, `data-memory-action="`+action+`"`); got != want {
					t.Errorf("%s button present=%t, want %t", action, got, want)
				}
			}
			if !strings.Contains(body, "Pause") {
				t.Error("Pause missing")
			}
			for path, want := range map[string]bool{"/memory/watches/check": tc.check, "/memory/reviews/request": tc.review, "/reruns/request": tc.rerunRoute} {
				code := d.post(path, "{}").Code
				if registered := code != http.StatusNotFound && code != http.StatusMethodNotAllowed; registered != want {
					t.Errorf("%s registered=%t (%d), want %t", path, registered, code, want)
				}
			}
		})
	}
}

func TestCheckNowStoresFreshSnapshot(t *testing.T) {
	d := newMemDash(t, true, true)
	seedSnapshot(t, d.st)
	before, _, _, _ := d.st.LatestSnapshot(t.Context(), "frostyard/sled")
	if w := d.post("/memory/watches/check", `{"repo":"frostyard/sled"}`); w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	snap, items, ok, err := d.st.LatestSnapshot(t.Context(), "frostyard/sled")
	if err != nil || !ok || snap.ID == before.ID || len(items) != 2 || items[0].Ref != "pr:frostyard/sled#7" {
		t.Fatal(snap, items, err)
	}
	if w := d.post("/memory/watches/check", `{"repo":"frostyard/unwatched"}`); w.Code != 404 {
		t.Fatal("unwatched repository", w.Code)
	}
	if w := d.post("/memory/watches/check", `{"repo":"nonsense"}`); w.Code != 400 {
		t.Fatal("invalid repository", w.Code)
	}
}

func TestRequestReviewFromSnapshot(t *testing.T) {
	d := newMemDash(t, true, true)
	seedSnapshot(t, d.st)
	w := d.post("/memory/reviews/request", `{"repo":"frostyard/sled","number":7,"focus":"error handling"}`)
	var out struct {
		ID   int64
		Path string
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID < 1 || out.Path != fmt.Sprintf("/pr-reviews/%d", out.ID) {
		t.Fatal(w.Code, w.Body)
	}
	review, err := d.st.PRReview(t.Context(), out.ID)
	if err != nil || review.Repo != "frostyard/sled" || review.Number != 7 || review.Focus != "error handling" || review.HeadSHA != prtest.Head {
		t.Fatal(review, err)
	}
	if page := get(d, out.Path); page.Code != 200 {
		t.Fatal("review page", page.Code)
	}
	for _, body := range []string{`{"repo":"frostyard/sled","number":0}`, `{"repo":"bad","number":7}`, `{"repo":"frostyard/sled","number":7,"focus":"token ghp_abcdefghijklmnopqrstuvwxyz0123456789"}`} {
		if w := d.post("/memory/reviews/request", body); w.Code < 400 {
			t.Fatal("accepted", body)
		}
	}
}

func TestRequestRerunFromSnapshotMatchesPRsForm(t *testing.T) {
	d := newMemDash(t, true, true)
	seedSnapshot(t, d.st)
	// The memory page posts the same JSON the /prs form posts.
	if w := d.post("/reruns/request", `{"repo":"frostyard/sled","run_id":"900","reason":"flaky"}`); w.Code != 204 {
		t.Fatal(w.Code, w.Body)
	}
	r, err := d.st.Rerun(t.Context(), 1)
	if err != nil || r.Repo != "frostyard/sled" || r.RunID != 900 || r.Reason != "flaky" || r.Status != "requested" || r.RequestedBy != "brian@example" {
		t.Fatal(r, err)
	}
}

func TestMemoryActionEndpointsRefuseWhatProtectRefuses(t *testing.T) {
	d := newMemDash(t, true, true)
	seedSnapshot(t, d.st)
	for _, path := range []string{"/memory/watches/check", "/memory/reviews/request", "/reruns/request"} {
		body := `{"repo":"frostyard/sled","number":7,"run_id":"900","reason":"x"}`
		for name, mutate := range map[string]func(*http.Request){
			"no datastar header": func(r *http.Request) { r.Header.Del("Datastar-Request") },
			"cross site":         func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			"get":                func(r *http.Request) { r.Method = "GET" },
		} {
			r := httptest.NewRequest("POST", path, strings.NewReader(body))
			r.Header.Set("Datastar-Request", "true")
			mutate(r)
			w := httptest.NewRecorder()
			d.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Errorf("%s %s returned %d", path, name, w.Code)
			}
		}
	}
	if rs, _ := d.st.PRReviews(t.Context()); len(rs) != 0 {
		t.Fatal("refused request queued a review")
	}
}

func TestParseRef(t *testing.T) {
	for ref, ok := range map[string]bool{
		"pr:owner/repo#18": true, "pr:owner/repo#0": false, "pr:owner/repo#-1": false, "pr:owner/repo#018": false,
		"pr:owner#18": false, "pr:../x#1": false, "pr:owner/repo": false, "run:owner/repo#18": false,
	} {
		if _, _, got := parseRef(ref, "pr:"); got != ok {
			t.Errorf("%s: %t", ref, got)
		}
	}
}
