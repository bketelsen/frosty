package web

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

var testDefaults = config.Limits{MaxTasks: 4, MaxTasksPerRepo: 2, Budget: 4}

func limitsDashboard(t *testing.T) dashboard {
	return humanDashboardWithScheduler(t, nil, &delivery.Scheduler{Defaults: testDefaults})
}

// noSchedulerDashboard is the Stageflow-disabled configuration: serve passes a
// nil scheduler and the config limits through WithLimits.
func noSchedulerDashboard(t *testing.T, defaults config.Limits) dashboard {
	d := humanDashboardWithScheduler(t, nil, nil)
	d.api.WithLimits(defaults)
	return d
}

func effective(t *testing.T, d dashboard) config.Limits {
	t.Helper()
	l, err := d.st.Limits(t.Context(), testDefaults)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func setLimits(t *testing.T, d dashboard, key, value string) {
	t.Helper()
	if err := d.st.SetSetting(t.Context(), key, value); err != nil {
		t.Fatal(err)
	}
}

func TestLoweringLimitsNeedsNoPasskey(t *testing.T) {
	d := limitsDashboard(t)
	b := humanapi.LimitsBinding("3", "1", "2")
	if w := d.post("/settings/limits", map[string]string{"binding": b}); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	// The scheduler reads Limits with its Defaults on every pick.
	if l := effective(t, d); l.MaxTasks != 3 || l.MaxTasksPerRepo != 1 || l.Budget != 2 {
		t.Fatal(l)
	}
	rows, _ := d.st.Approvals(t.Context())
	if len(rows) != 1 || rows[0].Kind != "change_limits" || rows[0].Binding != b || rows[0].Outcome != "done" || rows[0].CredentialID != "" {
		t.Fatal(rows)
	}
}

func TestRaisingLimitsWithoutPasskeyRefused(t *testing.T) {
	d := limitsDashboard(t)
	if w := d.post("/settings/limits", map[string]string{"binding": humanapi.LimitsBinding("5", "2", "4")}); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if l := effective(t, d); l != testDefaults {
		t.Fatal(l)
	}
	// The API refuses even if the web precheck is bypassed.
	err := d.api.ChangeLimits(t.Context(), humanapi.LimitsBinding("5", "2", "4"), humanapi.Approver{Login: "o"})
	if err == nil || err.Error() != "passkey required" {
		t.Fatal(err)
	}
	if l := effective(t, d); l != testDefaults {
		t.Fatal(l)
	}
}

func TestRaisingLimitsWithPasskeyBoundToValues(t *testing.T) {
	d := limitsDashboard(t)
	key := d.register(t)
	bound := humanapi.LimitsBinding("6", "2", "4")
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "change_limits", "binding": bound}))
	if !strings.Contains(p.Summary, "max_tasks 6") {
		t.Fatal(p.Summary)
	}
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)}); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	if l := effective(t, d); l.MaxTasks != 6 {
		t.Fatal(l)
	}
	rows, _ := d.st.Approvals(t.Context())
	last := rows[len(rows)-1]
	if last.Kind != "change_limits" || last.Binding != bound || last.CredentialID == "" || last.Outcome != "done" {
		t.Fatal(last)
	}
	// The assertion cannot be reused for different values.
	p = decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "change_limits", "binding": humanapi.LimitsBinding("7", "2", "4")}))
	key.Flags = 5
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "binding": bound, "assertion": key.Response(t, p.Options, false)}); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if l := effective(t, d); l.MaxTasks != 7 {
		t.Fatal("applied values other than the ones bound", l)
	}
}

func TestInvalidLimitsRefused(t *testing.T) {
	d := limitsDashboard(t)
	d.register(t)
	for _, b := range []string{
		humanapi.LimitsBinding("0", "1", "1"),
		humanapi.LimitsBinding("2", "3", "4"),
		humanapi.LimitsBinding("2", "0", "4"),
		humanapi.LimitsBinding("2", "1", "11"),
		humanapi.LimitsBinding("2", "1", "0"),
		humanapi.LimitsBinding("x", "1", "1"),
		humanapi.LimitsBinding("02", "1", "1"),
		"max_tasks=2",
		"budget=2;max_tasks=2;max_tasks_per_repo=1",
	} {
		if w := d.post("/settings/limits", map[string]string{"binding": b}); w.Code != 409 {
			t.Errorf("%q: %d", b, w.Code)
		}
		if w := d.post("/passkey/begin", map[string]any{"kind": "change_limits", "binding": b}); w.Code != 409 {
			t.Errorf("begin %q: %d", b, w.Code)
		}
	}
	if l := effective(t, d); l != testDefaults {
		t.Fatal(l)
	}
}

func TestClearingOverrideAppliesPasskeyByDirection(t *testing.T) {
	d := limitsDashboard(t)
	key := d.register(t)
	// Override below the default: clearing raises, so it needs a passkey.
	setLimits(t, d, "max_tasks", "2")
	setLimits(t, d, "max_tasks_per_repo", "1")
	clearMax := humanapi.LimitsBinding("default", "1", "4")
	if w := d.post("/settings/limits", map[string]string{"binding": clearMax}); w.Code != 409 {
		t.Fatal(w.Code)
	}
	p := decodePrompt(t, d.post("/passkey/begin", map[string]any{"kind": "change_limits", "binding": clearMax}))
	if w := d.post("/passkey/finish", map[string]any{"challenge_id": p.ID, "assertion": key.Response(t, p.Options, false)}); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if v, set, _ := d.st.Setting(t.Context(), "max_tasks"); set {
		t.Fatal("override kept", v)
	}
	if l := effective(t, d); l.MaxTasks != 4 || l.MaxTasksPerRepo != 1 {
		t.Fatal(l)
	}
	// Override above the default: clearing lowers, so no passkey.
	setLimits(t, d, "budget", "9")
	if w := d.post("/settings/limits", map[string]string{"binding": humanapi.LimitsBinding("4", "1", "default")}); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if l := effective(t, d); l.Budget != 4 {
		t.Fatal(l)
	}
	if _, set, _ := d.st.Setting(t.Context(), "budget"); set {
		t.Fatal("override kept")
	}
}

func TestSettingsPageRenders(t *testing.T) {
	d := limitsDashboard(t)
	setLimits(t, d, "max_tasks", "3")
	doc, err := html.Parse(strings.NewReader(get(d, "/settings").Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	var walk func(*html.Node, func(*html.Node))
	walk = func(n *html.Node, f func(*html.Node)) {
		f(n)
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, f)
		}
	}
	attr := func(n *html.Node, k string) string {
		for _, a := range n.Attr {
			if a.Key == k {
				return a.Val
			}
		}
		return ""
	}
	text := func(n *html.Node) string {
		var b strings.Builder
		walk(n, func(n *html.Node) {
			if n.Type == html.TextNode {
				b.WriteString(n.Data)
			}
		})
		return b.String()
	}
	hrefs := map[string]bool{}
	rows := map[string][4]string{}
	current := ""
	walk(doc, func(n *html.Node) {
		if n.Type != html.ElementNode {
			return
		}
		if n.Data == "a" {
			hrefs[attr(n, "href")] = true
			if attr(n, "aria-current") == "page" {
				current = text(n) + "→" + attr(n, "href")
			}
		}
		if n.Data == "div" && strings.Contains(" "+attr(n, "class")+" ", " limit ") {
			var r [4]string
			walk(n, func(c *html.Node) {
				if c.Type != html.ElementNode {
					return
				}
				switch c.Data {
				case "input":
					if attr(c, "type") == "number" {
						r[3] = attr(c, "value")
					}
				case "span":
					switch attr(c, "class") {
					case "effective":
						r[0] = text(c)
					case "default":
						r[1] = text(c)
					case "override":
						r[2] = text(c)
					}
				}
			})
			rows[attr(n, "data-key")] = r
		}
	})
	if current != "Settings→/settings" {
		t.Fatal(current)
	}
	if !hrefs["/settings/passkeys"] || hrefs["/settings/github"] {
		t.Fatal(hrefs)
	}
	want := map[string][4]string{
		"max_tasks":          {"3", "4", "Override set", "3"},
		"max_tasks_per_repo": {"2", "2", "Using default", "2"},
		"budget":             {"4", "4", "Using default", "4"},
	}
	for k, w := range want {
		if rows[k] != w {
			t.Errorf("%s: %v want %v", k, rows[k], w)
		}
	}
}

func TestSettingsNavigationCurrentOnAllSettingsPages(t *testing.T) {
	d := humanDashboardWithScheduler(t, prtest.New(t, "frostyard", true), &delivery.Scheduler{Defaults: testDefaults})
	// The link is highlighted on every settings page; aria-current is "page"
	// only on /settings itself and "true" (current section) on the others.
	for path, current := range map[string]string{"/settings": "page", "/settings/passkeys": "true", "/settings/github": "true"} {
		body := get(d, path).Body.String()
		if !strings.Contains(body, `<a href="/settings" class="on" aria-current="`+current+`">Settings</a>`) {
			t.Errorf("%s: Settings not current", path)
		}
	}
	body := get(d, "/").Body.String()
	if !strings.Contains(body, `<a href="/settings">Settings</a>`) {
		t.Fatal("work page link")
	}
}

func TestSettingsWithoutSchedulerKeepsConfigDefaults(t *testing.T) {
	defaults := config.Limits{MaxTasks: 1001, MaxTasksPerRepo: 3, Budget: 5}
	d := noSchedulerDashboard(t, defaults)
	body := get(d, "/settings").Body.String()
	for _, want := range []string{`<span class="effective">1001</span>`, `<span class="default">1001</span>`, `<span class="effective">3</span>`, `<span class="effective">5</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	// The form submits all three fields, so max_tasks above 1000 must not
	// block a budget-only edit, in the page or in the API.
	if strings.Contains(body, `max="1000"`) {
		t.Error("max_tasks capped at 1000 in the form")
	}
	if w := d.post("/settings/limits", map[string]string{"binding": humanapi.LimitsBinding("1001", "3", "4")}); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	if v, _, _ := d.st.Setting(t.Context(), "budget"); v != "4" {
		t.Fatal(v)
	}
	// Clearing restores the configured default, not zero.
	if w := d.post("/settings/limits", map[string]string{"binding": humanapi.LimitsBinding("1001", "3", "default")}); w.Code != 409 {
		t.Fatal("clearing a lowered budget raises it:", w.Code)
	}
	setLimits(t, d, "budget", "9")
	if w := d.post("/settings/limits", map[string]string{"binding": humanapi.LimitsBinding("1001", "3", "default")}); w.Code != 204 {
		t.Fatal(w.Code)
	}
	if l, err := d.st.Limits(t.Context(), defaults); err != nil || l != defaults {
		t.Fatal(l, err)
	}
}

func TestSettingsLinksBothPagesWhenGitHubConfigured(t *testing.T) {
	d := humanDashboard(t, prtest.New(t, "frostyard", true))
	doc, err := html.Parse(strings.NewReader(get(d, "/settings").Body.String()))
	if err != nil {
		t.Fatal(err)
	}
	hrefs := map[string]bool{}
	walk(doc, func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			hrefs[attr(n, "href")] = true
		}
	})
	if !hrefs["/settings/passkeys"] || !hrefs["/settings/github"] {
		t.Fatal(hrefs)
	}
}

// A save from a stale tab that only changed one limit must not write back the
// untouched ones: they are sent as "keep" and left as they are.
func TestKeepLimitsLeavesUntouchedSettingsIntact(t *testing.T) {
	d := limitsDashboard(t)
	setLimits(t, d, "max_tasks", "6") // raised in another tab
	b := humanapi.LimitsBinding("keep", "keep", "3")
	if w := d.post("/settings/limits", map[string]string{"binding": b}); w.Code != 204 {
		t.Fatal(w.Code, w.Body.String())
	}
	if l := effective(t, d); l.MaxTasks != 6 || l.Budget != 3 {
		t.Fatal(l)
	}
	// keep never needs a passkey and cannot raise anything.
	if w := d.post("/settings/limits", map[string]string{"binding": humanapi.LimitsBinding("keep", "keep", "keep")}); w.Code != 204 {
		t.Fatal(w.Code)
	}
}

func TestSettingsScriptSendsKeepForUntouchedFields(t *testing.T) {
	js, err := os.ReadFile("static/passkey.js")
	if err != nil || !strings.Contains(string(js), "defaultValue ? 'keep'") {
		t.Fatal("limits form must send 'keep' for untouched fields", err)
	}
}
