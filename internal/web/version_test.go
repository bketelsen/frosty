package web

import (
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/bketelsen/frosty/internal/store"
)

func versionHandler(t *testing.T, version string) http.Handler {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, err := New(st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	s.WithVersion(version)
	return identified(s.Handler())
}

func findFooter(n *html.Node) *html.Node {
	if n.Type == html.ElementNode && n.Data == "footer" {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := findFooter(c); f != nil {
			return f
		}
	}
	return nil
}

func nodeText(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(nodeText(c))
	}
	return b.String()
}

func links(n *html.Node, out *[]*html.Node) {
	if n.Type == html.ElementNode && n.Data == "a" {
		*out = append(*out, n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		links(c, out)
	}
}

func footerOf(t *testing.T, h http.Handler, path string) (text string, anchors []*html.Node) {
	t.Helper()
	w := get(h, path)
	if w.Code != 200 {
		t.Fatalf("%s: status %d", path, w.Code)
	}
	doc, err := html.Parse(io.Reader(strings.NewReader(w.Body.String())))
	if err != nil {
		t.Fatal(err)
	}
	f := findFooter(doc)
	if f == nil {
		t.Fatalf("%s: no footer", path)
	}
	links(f, &anchors)
	return strings.TrimSpace(nodeText(f)), anchors
}

func TestFooterLinksCommitVersion(t *testing.T) {
	h := versionHandler(t, "0123456789ab")
	for _, path := range []string{"/", "/memory"} {
		text, anchors := footerOf(t, h, path)
		if text != "Frosty 0123456789ab" {
			t.Errorf("%s: footer %q", path, text)
		}
		if len(anchors) != 1 {
			t.Fatalf("%s: %d links", path, len(anchors))
		}
		var href string
		for _, a := range anchors[0].Attr {
			if a.Key == "href" {
				href = a.Val
			}
		}
		if want := "https://github.com/bketelsen/frosty/commit/0123456789ab"; href != want {
			t.Errorf("%s: href %q", path, href)
		}
		if got := nodeText(anchors[0]); got != "0123456789ab" {
			t.Errorf("%s: link text %q", path, got)
		}
	}
}

func TestFooterPlainForOtherVersions(t *testing.T) {
	for _, v := range []string{"dev", "0123456", "abcdef", "0123456789AB", strings.Repeat("a", 41), "<b>x</b>"} {
		wantLink := v == "0123456"
		text, anchors := footerOf(t, versionHandler(t, v), "/")
		if text != "Frosty "+v {
			t.Errorf("%q: footer %q", v, text)
		}
		if (len(anchors) == 1) != wantLink || len(anchors) > 1 {
			t.Errorf("%q: %d links", v, len(anchors))
		}
	}
}
