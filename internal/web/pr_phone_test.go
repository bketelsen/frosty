package web

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

func findAll(n *html.Node, match func(*html.Node) bool) (out []*html.Node) {
	if n.Type == html.ElementNode && match(n) {
		out = append(out, n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		out = append(out, findAll(c, match)...)
	}
	return out
}

func parsePage(t *testing.T, body string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func byID(doc *html.Node, id string) *html.Node {
	got := findAll(doc, func(n *html.Node) bool { return attr(n, "id") == id })
	if len(got) != 1 {
		return nil
	}
	return got[0]
}

func TestPRListSplitsOpenFromSettled(t *testing.T) {
	for _, tc := range []struct {
		name         string
		merged       bool
		closed       bool
		wantOpenRows int
		wantSettled  int
	}{
		{"open", false, false, 1, 0},
		{"merged", true, false, 0, 1},
		{"closed", false, true, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := prtest.New(t, "frostyard", true)
			f.Merged, f.Closed = tc.merged, tc.closed
			d := humanDashboard(t, f)
			doc := parsePage(t, get(d, "/prs").Body.String())
			rows := func(id string) []*html.Node {
				sec := byID(doc, id)
				if sec == nil {
					t.Fatal("missing section", id)
				}
				return findAll(sec, func(n *html.Node) bool {
					return n.Data == "tr" && len(findAll(n, func(a *html.Node) bool { return a.Data == "a" })) > 0
				})
			}
			open, settled := rows("open-prs"), rows("settled-prs")
			if len(open) != tc.wantOpenRows || len(settled) != tc.wantSettled {
				t.Fatalf("open=%d settled=%d", len(open), len(settled))
			}
			if h := text(findAll(byID(doc, "settled-prs"), func(n *html.Node) bool { return n.Data == "h2" })[0]); h != "Merged/closed" {
				t.Error("heading", h)
			}
			for _, r := range settled {
				if s := text(r); strings.Contains(s, "Behind") || strings.Contains(s, "Up to date") {
					t.Error("settled row shows base freshness:", s)
				}
			}
			for _, r := range open {
				if s := text(r); !strings.Contains(s, "Behind") && !strings.Contains(s, "Up to date") {
					t.Error("open row lost base freshness:", s)
				}
			}
		})
	}
}

func TestPRActionButtonsAreDistinct(t *testing.T) {
	d := humanDashboard(t, prtest.New(t, "frostyard", true))
	doc := parsePage(t, get(d, "/prs/frostyard/sled/42").Body.String())
	approve, merge := byID(doc, "approve"), byID(doc, "merge")
	if approve == nil || merge == nil {
		t.Fatal("missing buttons")
	}
	if attr(approve, "class") == attr(merge, "class") {
		t.Fatal("approve and merge share a style")
	}
	if !strings.Contains(" "+attr(merge, "class")+" ", " merge ") || strings.Contains(attr(approve, "class"), "merge") {
		t.Error("wrong classes", attr(approve, "class"), attr(merge, "class"))
	}
	for id, kind := range map[string]string{"approve": "approve_pr", "merge": "approve_merge"} {
		n := byID(doc, id)
		if attr(n, "data-kind") != kind || attr(n, "data-target") != "1" || attr(n, "data-binding") != prtest.Head {
			t.Errorf("%s data attributes changed: %v", id, n.Attr)
		}
	}
}

// A merge or send-back replaces .actionbar (passkey.js); the sticky wrapper
// must survive that so the result stays in view.
func TestPRActionBarSitsInStickySlot(t *testing.T) {
	d := humanDashboard(t, prtest.New(t, "frostyard", true))
	doc := parsePage(t, get(d, "/prs/frostyard/sled/42").Body.String())
	slot := byID(doc, "actionslot")
	if slot == nil {
		t.Fatal("missing action slot")
	}
	bars := findAll(slot, func(n *html.Node) bool { return strings.Contains(" "+attr(n, "class")+" ", " actionbar ") })
	if len(bars) != 1 || bars[0].Parent != slot {
		t.Fatal("action bar must be a direct child of the slot")
	}
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	rules := regexp.MustCompile(`(?m)^\s*([^{}\n]+)\{([^}]*)\}`).FindAllStringSubmatch(string(css), -1)
	for _, r := range rules {
		sel, body := strings.TrimSpace(r[1]), r[2]
		if strings.Contains(sel, ".actionbar") && strings.Contains(body, "position") {
			t.Errorf("%s must not set position; the slot is the sticky element", sel)
		}
		if sel == ".actionslot" && !strings.Contains(body, "position: sticky") {
			t.Error(".actionslot is not sticky")
		}
	}
}

// Counts must never overlap a long unbroken file name.
func TestFileSidebarKeepsNamesWholeAndCountsApart(t *testing.T) {
	d := humanDashboard(t, prtest.New(t, "frostyard", true))
	doc := parsePage(t, get(d, "/prs/frostyard/sled/42").Body.String())
	files := findAll(doc, func(n *html.Node) bool { return strings.Contains(" "+attr(n, "class")+" ", " files ") })
	if len(files) != 1 || len(findAll(files[0], func(n *html.Node) bool { return attr(n, "class") == "counts" })) == 0 {
		t.Fatal("file rows lack a counts element")
	}
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	c := string(css)
	for _, want := range []string{".files a { flex: 0 0 auto;", "word-break: normal", "width: max-content", ".files .counts { flex: none;"} {
		if !strings.Contains(c, want) {
			t.Errorf("app.css lost %q", want)
		}
	}
	if strings.Contains(c, ".files a { overflow-wrap: normal; word-break: normal; min-width: 0;") {
		t.Error("file names may shrink under the counts")
	}
}
