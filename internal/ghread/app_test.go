package ghread

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
)

func TestAppReads(t *testing.T) {
	const token = "fixture-installation-token"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app := github.NewApp("app", "a", "client", 7, key, "")
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Error("missing app JWT")
		}
		switch r.URL.Path {
		case "/repos/a/private/installation":
			fmt.Fprint(w, `{"id":42}`)
		case "/repos/a/public/installation":
			http.NotFound(w, r)
		case "/app/installations/42/access_tokens":
			var scope struct {
				Repositories []string
				Permissions  github.Permissions
			}
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&scope) != nil || !slices.Equal(scope.Repositories, []string{"private"}) || !maps.Equal(scope.Permissions, github.ReadPermissions) {
				t.Error("wrong read token scope")
			}
			json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour)})
		default:
			http.Error(w, `{"message":"`+token+`"}`, http.StatusServiceUnavailable)
		}
	}))
	defer auth.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := ""
		if strings.HasPrefix(r.URL.Path, "/repos/a/private/") {
			want = "Bearer " + token
		}
		if r.Header.Get("Authorization") != want {
			t.Error("wrong authorization on", r.URL.Path)
		}
		switch r.URL.RequestURI() {
		case "/repos/a/private/issues?page=1", "/repos/a/public/issues?page=1":
			w.Header().Set("Link", `<next>; rel="next"`)
			fmt.Fprint(w, `{"n":1}`)
		case "/repos/a/private/log", "/repos/a/public/log":
			http.Redirect(w, r, "/download", http.StatusFound)
		case "/download":
			fmt.Fprint(w, "log")
		case "/repos/a/private/error":
			http.Error(w, token, http.StatusForbidden)
		default:
			t.Error("unexpected API request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	client := github.NewClient([]*github.App{app}, github.Options{APIURL: auth.URL})
	var reader Reader = App{Client: client, Anonymous: Anonymous{APIURL: api.URL}}
	for _, repo := range []string{"A/Private", "a/public", "a/private"} {
		var out struct{ N int }
		more, err := reader.JSON(t.Context(), repo, "/issues", url.Values{"page": {"1"}}, &out)
		if err != nil || !more || out.N != 1 {
			t.Errorf("JSON read failed for %s", repo)
		}
		if body, err := reader.Text(t.Context(), repo, "/log"); err != nil || body != "log" {
			t.Errorf("log read failed for %s", repo)
		}
	}
	for _, repo := range []string{"a/private", "a/broken"} {
		if _, err := reader.JSON(t.Context(), repo, "/error", nil, nil); err == nil || strings.Contains(fmt.Sprintf("%+v %#v", err, err), token) {
			t.Error("expected sanitized error", repo)
		}
	}
}
