package web

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"golang.org/x/net/html"
)

const fixtureBaseURL = "https://frosty.example"

func githubWebServer(t *testing.T) (*store.Store, http.Handler, *atomic.Int32) {
	t.Helper()
	w := githubWebServerAt(t, nil)
	return w.st, w.h, w.exchanges
}

type githubWeb struct {
	st        *store.Store
	h         http.Handler
	exchanges *atomic.Int32
	refreshes *atomic.Int32
	users     *github.UserTokens
	app       *github.App
}

// githubWebServerAt also returns the user tokens and the number of refresh requests;
// now, when set, is the clock for both the GitHub client and the settings page.
func githubWebServerAt(t *testing.T, now func() time.Time) githubWeb {
	t.Helper()
	refreshes := &atomic.Int32{}
	exchanges := &atomic.Int32{}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/oauth/access_token":
			if r.ParseForm() == nil && r.PostForm.Get("grant_type") == "refresh_token" {
				refreshes.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_refresh_token"})
				return
			}
			exchanges.Add(1)
			if err := r.ParseForm(); err != nil || r.Method != http.MethodPost ||
				r.PostForm.Get("client_id") != "fixture-client-personal" ||
				r.PostForm.Get("client_secret") != "fixture-secret-personal" ||
				r.PostForm.Get("redirect_uri") != fixtureBaseURL+"/github/callback" {
				t.Error("unexpected OAuth code exchange request")
			}
			if r.PostForm.Get("code") == "fixture-invalid-code" {
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": "bad_verification_code", "error_description": "fixture-secret-personal",
				})
				return
			}
			if r.PostForm.Get("code") != "fixture-code" {
				t.Error("unexpected OAuth code")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "fixture-user-access", "expires_in": 28800,
				"refresh_token": "fixture-user-refresh", "refresh_token_expires_in": 15897600,
			})
		case "/user":
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-user-access" {
				t.Error("unexpected authenticated user request")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "octocat"})
		default:
			t.Error("unexpected GitHub path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fake.Close)
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "github.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	server, err := New(st, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	personal := github.NewApp("personal", "example-personal", "fixture-client-personal", 11, nil, "fixture-secret-personal")
	client := github.NewClient([]*github.App{
		personal,
		github.NewApp("organization", "example-org", "fixture-client-org", 12, nil, "fixture-secret-org"),
	}, github.Options{APIURL: fake.URL, WebURL: fake.URL, Now: now})
	users := github.NewUserTokens(client, st, "octocat")
	server.WithGitHub(GitHubDeps{Client: client, Users: users, Store: st, BaseURL: fixtureBaseURL, Now: now})
	return githubWeb{st, identified(server.Handler()), exchanges, refreshes, users, personal}
}

func TestSettingsPageListsApps(t *testing.T) {
	st, h, _ := githubWebServer(t)
	if err := st.ReplaceInstallationRepos(t.Context(), "personal", 73, "Example-Personal", []store.InstallationRepo{
		{FullName: "Example-Personal/Repository"},
	}); err != nil {
		t.Fatal(err)
	}
	expiry := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
	if err := st.SaveGitHubUserToken(t.Context(), store.GitHubUserToken{
		App: "personal", Login: "octocat", Refresh: "fixture-user-refresh", RefreshExpiresAt: expiry,
	}); err != nil {
		t.Fatal(err)
	}
	w := get(h, "/settings/github")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("settings returned %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{"personal", "example-personal", "organization", "example-org", "example-personal/repository", "octocat",
		expiry.Format(time.RFC3339), "Not linked", `href="/github/link/personal"`, `href="/github/link/organization"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in settings", want)
		}
	}
	doc := a11yCheckPage(t, body, "GitHub settings", "Settings")
	for _, a := range a11yAll(doc, "nav") {
		for _, l := range a11yAll(a, "a") {
			if text(l) == "Settings" && (attr(l, "href") != "/settings" || attr(l, "aria-current") != "true") {
				t.Errorf("settings link %q aria-current=%q", attr(l, "href"), attr(l, "aria-current"))
			}
		}
	}
	if strings.Contains(body, "fixture-user-refresh") {
		t.Error("settings exposed the refresh token")
	}
	// The navigation opens /settings, which links the GitHub page only when configured.
	if !strings.Contains(get(h, "/").Body.String(), `href="/settings"`) {
		t.Error("configured Work page did not link to settings")
	}
	_, unconfigured := testServer(t)
	if strings.Contains(get(identified(unconfigured), "/").Body.String(), `href="/settings/github"`) {
		t.Error("unconfigured Work page linked to GitHub settings")
	}
}

func authorizeURL(t *testing.T, h http.Handler, app string) *url.URL {
	t.Helper()
	w := get(h, "/github/link/"+app)
	if w.Code != http.StatusFound {
		t.Fatalf("link returned %d", w.Code)
	}
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal("invalid authorization redirect")
	}
	return location
}

func TestLinkRedirectCarriesState(t *testing.T) {
	_, h, _ := githubWebServer(t)
	location := authorizeURL(t, h, "personal")
	query := location.Query()
	state, err := base64.RawURLEncoding.DecodeString(query.Get("state"))
	if location.Path != "/login/oauth/authorize" || query.Get("client_id") != "fixture-client-personal" ||
		query.Get("redirect_uri") != fixtureBaseURL+"/github/callback" || err != nil || len(state) != 32 {
		t.Fatal("redirect missing OAuth parameters or 32-byte state")
	}
	if query.Get("state") == authorizeURL(t, h, "personal").Query().Get("state") {
		t.Error("link requests reused OAuth state")
	}
}

func callbackURL(state, code string) string {
	return "/github/callback?" + url.Values{"state": {state}, "code": {code}}.Encode()
}

func TestCallbackRejectsUnknownOrReusedState(t *testing.T) {
	st, h, exchanges := githubWebServer(t)
	issued := authorizeURL(t, h, "personal").Query().Get("state")
	for _, path := range []string{
		callbackURL("unknown", "fixture-code"), callbackURL(issued, ""), callbackURL(issued, "fixture-code"),
	} {
		if w := get(h, path); w.Code != http.StatusBadRequest {
			t.Errorf("invalid callback returned %d", w.Code)
		}
	}
	if _, linked, err := st.GitHubUserToken(t.Context(), "personal"); linked || err != nil || exchanges.Load() != 0 {
		t.Fatal("invalid callback attempted to link a user")
	}
}

func TestCallbackLinksAndRedirects(t *testing.T) {
	st, h, exchanges := githubWebServer(t)
	state := authorizeURL(t, h, "personal").Query().Get("state")
	path := callbackURL(state, "fixture-code")
	head := httptest.NewRecorder()
	h.ServeHTTP(head, httptest.NewRequest(http.MethodHead, path, nil))
	if head.Code != http.StatusMethodNotAllowed || exchanges.Load() != 0 {
		t.Fatal("HEAD attempted to link a user")
	}
	w := get(h, path)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/settings/github" {
		t.Fatalf("callback returned %d with unexpected redirect", w.Code)
	}
	token, linked, err := st.GitHubUserToken(t.Context(), "personal")
	if err != nil || !linked || token.Login != "octocat" || token.Refresh != "fixture-user-refresh" {
		t.Fatal("callback did not persist the linked user")
	}
	if _, linked, err := st.GitHubUserToken(t.Context(), "organization"); err != nil || linked {
		t.Fatal("callback linked the wrong app")
	}
	if w := get(h, path); w.Code != http.StatusBadRequest || exchanges.Load() != 1 {
		t.Fatal("successful callback allowed replay")
	}

	state = authorizeURL(t, h, "personal").Query().Get("state")
	w = get(h, callbackURL(state, "fixture-invalid-code"))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "OAuth token request was rejected") ||
		strings.Contains(w.Body.String(), "fixture-") {
		t.Fatal("failed callback did not return a sanitized reason")
	}
}

// settingsExpiredState parses the rendered settings page and reports whether the
// personal app's link is shown as expired and offers a relink.
func settingsExpiredState(t *testing.T, h http.Handler) (expired, relink, linkedAs bool) {
	t.Helper()
	doc, err := html.Parse(get(h, "/settings/github").Body)
	if err != nil {
		t.Fatal(err)
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			for _, a := range n.Attr {
				if a.Key == "class" && strings.Contains(" "+a.Val+" ", " expired ") && strings.Contains(textOf(n), "link expired") {
					expired = true
				}
				if a.Key == "href" && a.Val == "/github/link/personal" && strings.Contains(textOf(n), "Relink") {
					relink = true
				}
			}
		}
		if n.Type == html.TextNode && strings.Contains(n.Data, "Linked as") {
			linkedAs = true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return
}

func TestSettingsPageShowsExpiredLinkAsRelink(t *testing.T) {
	now := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
	w := githubWebServerAt(t, func() time.Time { return now })
	st, h := w.st, w.h
	if err := st.SaveGitHubUserToken(t.Context(), store.GitHubUserToken{
		App: "personal", Login: "octocat", Refresh: "fixture-user-refresh", RefreshExpiresAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if expired, relink, linkedAs := settingsExpiredState(t, h); !expired || !relink || linkedAs {
		t.Fatalf("expired=%v relink=%v linkedAs=%v", expired, relink, linkedAs)
	}
}

// A refresh token GitHub rejects before its stored expiry must show as expired
// on the next Settings load, without Settings asking GitHub.
func TestSettingsPageShowsRejectedRefreshAsExpired(t *testing.T) {
	now := time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)
	w := githubWebServerAt(t, func() time.Time { return now })
	st, h, users, refreshes := w.st, w.h, w.users, w.refreshes
	if err := st.SaveGitHubUserToken(t.Context(), store.GitHubUserToken{
		App: "personal", Login: "octocat", Refresh: "fixture-user-refresh", RefreshExpiresAt: now.Add(24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if expired, _, linkedAs := settingsExpiredState(t, h); expired || !linkedAs {
		t.Fatalf("unexpired link: expired=%v linkedAs=%v", expired, linkedAs)
	}
	if _, err := users.Access(t.Context(), w.app); !errors.Is(err, github.ErrUserNotLinked) {
		t.Fatalf("Access error = %v, want ErrUserNotLinked", err)
	}
	if refreshes.Load() != 1 {
		t.Fatalf("refresh requests = %d, want 1", refreshes.Load())
	}
	if expired, relink, linkedAs := settingsExpiredState(t, h); !expired || !relink || linkedAs {
		t.Fatalf("rejected link: expired=%v relink=%v linkedAs=%v", expired, relink, linkedAs)
	}
	if refreshes.Load() != 1 {
		t.Fatal("Settings contacted GitHub")
	}
}
