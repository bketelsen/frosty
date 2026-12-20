package ghread

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestValidRepo(t *testing.T) {
	if got, err := ValidRepo("Frostyard/Sled"); err != nil || got != "frostyard/sled" {
		t.Fatal("canonical repo")
	}
	for _, r := range []string{"a/..", "a/.", "a/b/c", "-x/y", ""} {
		if _, err := ValidRepo(r); err == nil {
			t.Error("accepted", r)
		}
	}
}

func TestAnonymousJSONAndMore(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.URL.RequestURI() != "/repos/a/b/issues?page=1" || r.UserAgent() != "test" {
			t.Error("unexpected request")
		}
		w.Header().Set("Link", `<next>; rel="next"`)
		w.Write([]byte(`{"n":1}`))
	}))
	defer s.Close()
	var out struct{ N int }
	more, err := (Anonymous{APIURL: s.URL, UserAgent: "test"}).JSON(t.Context(), "a/b", "/issues", url.Values{"page": {"1"}}, &out)
	if err != nil || !more || out.N != 1 {
		t.Fatal("missing JSON or next link")
	}
}

func TestAnonymousTextFollowsRedirect(t *testing.T) {
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("authorization forwarded")
		}
		w.Write([]byte("log"))
	}))
	defer dst.Close()
	src := httptest.NewServer(http.RedirectHandler(dst.URL, http.StatusFound))
	defer src.Close()
	got, err := (Anonymous{APIURL: src.URL}).Text(t.Context(), "a/b", "/log")
	if err != nil || got != "log" {
		t.Fatal("redirect")
	}
}

func TestAnonymousHTTPError(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	defer s.Close()
	_, err := (Anonymous{APIURL: s.URL}).JSON(t.Context(), "a/b", "/issues", nil, nil)
	var e *HTTPError
	if !errors.As(err, &e) || e.Status != 404 || e.Path != "/issues" {
		t.Fatal("expected HTTP 404")
	}
}

func TestAnonymousJSONSizeLimit(t *testing.T) {
	const limit = 16 << 20
	padding := bytes.Repeat([]byte(" "), limit-2)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("{}"))
		w.(http.Flusher).Flush()
		w.Write(padding)
		if r.URL.Path == "/repos/a/b/over" {
			w.Write([]byte(" "))
		}
	}))
	defer s.Close()
	a := Anonymous{APIURL: s.URL}
	var out struct{}
	if _, err := a.JSON(t.Context(), "a/b", "/exact", nil, &out); err != nil {
		t.Fatalf("16 MiB: %v", err)
	}
	if _, err := a.JSON(t.Context(), "a/b", "/over", nil, &out); err == nil {
		t.Fatal("accepted more than 16 MiB after a complete JSON value")
	}
}
