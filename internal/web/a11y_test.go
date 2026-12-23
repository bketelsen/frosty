package web

import (
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func a11yParse(t *testing.T, body string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func a11yAll(doc *html.Node, tag string) []*html.Node {
	var out []*html.Node
	walk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == tag {
			out = append(out, n)
		}
	})
	return out
}

// a11yCheckPage asserts one h1, a specific title and the current nav item.
func a11yCheckPage(t *testing.T, body, wantTitle, wantNav string) *html.Node {
	t.Helper()
	doc := a11yParse(t, body)
	if h1 := a11yAll(doc, "h1"); len(h1) != 1 {
		t.Errorf("want one h1, got %d", len(h1))
	}
	titles := a11yAll(doc, "title")
	if len(titles) != 1 || text(titles[0]) != wantTitle+" · Frosty" {
		t.Errorf("title %q, want %q", text(titles[0]), wantTitle+" · Frosty")
	}
	var current []string
	for _, nav := range a11yAll(doc, "nav") {
		for _, a := range a11yAll(nav, "a") {
			if attr(a, "aria-current") != "" {
				current = append(current, text(a))
			}
		}
	}
	if wantNav == "" {
		if len(current) != 0 {
			t.Errorf("unexpected current nav %v", current)
		}
	} else if len(current) != 1 || current[0] != wantNav {
		t.Errorf("current nav %v, want %q", current, wantNav)
	}
	for _, a := range a11yAll(doc, "a") {
		if attr(a, "class") == "brand" && attr(a, "href") != "/" {
			t.Errorf("brand href %q", attr(a, "href"))
		}
	}
	brands := 0
	for _, a := range a11yAll(doc, "a") {
		if attr(a, "class") == "brand" {
			brands++
		}
	}
	if brands != 1 {
		t.Errorf("want one brand link, got %d", brands)
	}
	return doc
}

func TestPagesHaveOneH1TitleAndCurrentNav(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	h = identified(h)
	for _, tc := range []struct{ path, title, nav string }{
		{"/", "Work", "Work"},
		{"/memory", "Memory", "Memory"},
		{"/repos", "Repositories", "Repositories"},
		{"/prs", "Pull requests", "Pull requests"},
		{"/tasks/1", "Task #" + strconv.FormatInt(task.ID, 10) + " · feat: greet", ""},
		{"/batches/1", "Batch #1", ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := get(h, tc.path)
			if w.Code != 200 {
				t.Fatal(w.Code)
			}
			a11yCheckPage(t, w.Body.String(), tc.title, tc.nav)
		})
	}
}

func TestPRPageTitleNavAndShortSHAs(t *testing.T) {
	d := humanDashboard(t, prtest.New(t, "frostyard", false))
	doc := a11yCheckPage(t, get(d, "/prs/frostyard/sled/42").Body.String(), "frostyard/sled#42 · feat: sled", "Pull requests")
	found := false
	walk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && attr(n, "title") == prtest.Head {
			found = true
			if got := text(n); got != prtest.Head[:7] {
				t.Errorf("head renders %q", got)
			}
		}
	})
	if !found {
		t.Error("no element carries the full head in title")
	}
	for _, h2 := range a11yAll(doc, "h5") {
		t.Errorf("unexpected h5 %q", text(h2))
	}
	// The PR base is a full 40-character SHA too.
	base := false
	walk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && attr(n, "title") == prtest.Moved {
			base = true
			if got := text(n); got != prtest.Moved[:7] {
				t.Errorf("base renders %q", got)
			}
		}
	})
	if !base {
		t.Error("no element carries the full base in title")
	}
}

func TestTaskPageShortSHAsKeepFullValueInTitle(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	pr := taskPR(task)
	if err := st.SavePR(t.Context(), pr); err != nil {
		t.Fatal(err)
	}
	doc := a11yParse(t, get(identified(h), "/tasks/1").Body.String())
	want := map[string]string{pr.HeadSHA: pr.HeadSHA[:7], fullSHA: fullSHA[:7], fullDigest("plan-fingerprint"): "plan-fingerp"}
	checkShortForms(t, doc, want)
}

func TestBatchPageShortSHAsKeepFullValueInTitle(t *testing.T) {
	st, h := testServer(t)
	batchFixture(t, st)
	doc := a11yCheckPage(t, get(identified(h), "/batches/1").Body.String(), "Batch #1", "")
	checkShortForms(t, doc, map[string]string{fullDigest("batch-fingerprint"): "batch-finger", fullDigest("plan-fingerprint"): "plan-fingerp", fullSHA: fullSHA[:7]})
}

// checkShortForms asserts each .sha element shows the short form of the full
// value held in its title, and that every expected value appears.
func checkShortForms(t *testing.T, doc *html.Node, want map[string]string) {
	t.Helper()
	walk(doc, func(n *html.Node) {
		if n.Type != html.ElementNode || attr(n, "class") != "sha" {
			return
		}
		full := attr(n, "title")
		short, ok := want[full]
		if !ok {
			t.Errorf("unexpected sha %q", full)
			return
		}
		if text(n) != short {
			t.Errorf("sha %q renders %q, want %q", full, text(n), short)
		}
		delete(want, full)
	})
	for full := range want {
		t.Errorf("no short form for %q", full)
	}
}

func TestWorkApproveLinksAreNavigationAndCountersLink(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	task.Status, task.Step = "your_review", "ci"
	if err := st.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePR(t.Context(), taskPR(task)); err != nil {
		t.Fatal(err)
	}
	doc := a11yParse(t, get(identified(h), "/").Body.String())
	got := map[string]string{}
	for _, a := range a11yAll(doc, "a") {
		if href := attr(a, "href"); strings.HasSuffix(href, "#approve") || strings.HasSuffix(href, "#merge") {
			got[href[strings.Index(href, "#"):]] = text(a)
			if strings.Contains(attr(a, "class"), "you") || strings.Contains(text(a), "🔑") {
				t.Errorf("link %q is styled or labelled as a passkey action", text(a))
			}
		}
	}
	if !strings.HasPrefix(got["#approve"], "Review and approve") || !strings.HasPrefix(got["#merge"], "Review and merge") {
		t.Errorf("labels %v", got)
	}
	targets := map[string]string{}
	for _, a := range a11yAll(doc, "a") {
		if strings.Contains(attr(a, "class"), "counter") {
			targets[strings.TrimSpace(text(a))] = attr(a, "href")
		}
	}
	if len(targets) != 6 || targets["0Outside PRs"] != "/prs#outside-prs" || targets["1Need you"] != "#needs-you" || targets["0Running"] != "#running" || targets["0Queued"] != "#queued" || targets["1Open PRs"] != "/prs" || targets["0Merged this week"] != "#finished" {
		t.Errorf("counters %v", targets)
	}
}

func TestContrastOfAccentColours(t *testing.T) {
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{}
	for _, decl := range strings.Split(string(css[:strings.Index(string(css), "}")]), ";") {
		if k, v, ok := strings.Cut(decl, ":"); ok {
			vars[strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(k), "{"))] = strings.TrimSpace(v)
		}
	}
	for _, tc := range []struct{ fg, bg string }{
		{vars["--ice"], "#ffffff"},          // links and buttons on panels
		{vars["--ice"], "#f8fafc"},          // brand on the header bar
		{vars["--ice"], vars["--ice-soft"]}, // b-ice badge text
		{"#ffffff", vars["--ice"]},          // .btn.primary
	} {
		if r := contrast(t, tc.fg, tc.bg); r < 4.5 {
			t.Errorf("%s on %s is %.2f:1, want at least 4.5:1", tc.fg, tc.bg, r)
		}
	}
}

func contrast(t *testing.T, fg, bg string) float64 {
	t.Helper()
	l1, l2 := luminance(t, fg), luminance(t, bg)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func luminance(t *testing.T, hex string) float64 {
	t.Helper()
	if len(hex) != 7 || hex[0] != '#' {
		t.Fatalf("not a #rrggbb colour: %q", hex)
	}
	var lin [3]float64
	for i := range lin {
		v, err := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		if err != nil {
			t.Fatal(err)
		}
		c := float64(v) / 255
		if c <= 0.03928 {
			lin[i] = c / 12.92
		} else {
			lin[i] = math.Pow((c+0.055)/1.055, 2.4)
		}
	}
	return 0.2126*lin[0] + 0.7152*lin[1] + 0.0722*lin[2]
}

func TestPasskeysPageTitleAndNav(t *testing.T) {
	d := humanDashboard(t, nil)
	w := get(d, "/settings/passkeys")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	a11yCheckPage(t, w.Body.String(), "Passkeys", "Settings")
}

// The Settings link targets /settings, so on the passkeys and GitHub pages it
// marks the section (true), not the current page.
func TestSettingsLinkAriaCurrentNamesTheActualPage(t *testing.T) {
	d := humanDashboard(t, prtest.New(t, "frostyard", false))
	for _, tc := range []struct{ path, want string }{
		{"/settings/passkeys", "true"},
		{"/settings/github", "true"},
		{"/settings", "page"},
	} {
		doc := a11yParse(t, get(d, tc.path).Body.String())
		found := false
		for _, nav := range a11yAll(doc, "nav") {
			for _, a := range a11yAll(nav, "a") {
				if text(a) != "Settings" {
					continue
				}
				found = true
				if attr(a, "href") != "/settings" || attr(a, "aria-current") != tc.want {
					t.Errorf("%s: Settings href=%q aria-current=%q, want /settings and %q", tc.path, attr(a, "href"), attr(a, "aria-current"), tc.want)
				}
			}
		}
		if !found {
			t.Errorf("%s: no Settings link", tc.path)
		}
	}
}

// The Memory page lays its panels out in a two-column grid; the heading and
// the (usually hidden) notice must span both columns so they do not take a
// panel's cell and push Findings onto the next row.
func TestMemoryHeadingSpansGrid(t *testing.T) {
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rule := range strings.Split(string(css), "}") {
		sel, body, ok := strings.Cut(rule, "{")
		if !ok || !strings.Contains(sel, ".mem > h1") {
			continue
		}
		if strings.Contains(sel, "#memory-notice") && strings.Contains(body, "grid-column: 1 / -1") {
			found = true
		}
	}
	if !found {
		t.Error("app.css: .mem > h1 and #memory-notice must have grid-column: 1 / -1")
	}
}
