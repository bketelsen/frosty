package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"golang.org/x/net/html"
)

func liveAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func TestLayoutHasLiveBadgeAndHook(t *testing.T) {
	h := versionHandler(t, "abc1234")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	doc, err := html.Parse(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	var badge, hook, stream bool
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch {
			case n.Data == "span" && liveAttr(n, "id") == "live" && liveAttr(n, "role") == "status":
				badge = true
			case n.Data == "script" && liveAttr(n, "src") == "/static/live.js":
				hook = true
			case n.Data == "script" && liveAttr(n, "src") == "/static/datastar.js":
				stream = true
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if !badge || !hook || !stream {
		t.Fatalf("badge=%v hook=%v datastar=%v", badge, hook, stream)
	}
	for _, p := range []string{"/static/live.js"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
}
