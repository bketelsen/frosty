package web

import (
	"encoding/base64"
	"encoding/json"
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
)

const fixtureBaseURL = "https://frosty.example"

func githubWebServer(t *testing.T) (*store.Store, http.Handler, *atomic.Int32) {
	t.Helper()
	exchanges := &atomic.Int32{}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/oauth/access_token":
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
	client := github.NewClient([]*github.App{
		github.NewApp("personal", "example-personal", "fixture-client-personal", 11, nil, "fixture-secret-personal"),
		github.NewApp("organization", "example-org", "fixture-client-org", 12, nil, "fixture-secret-org"),
	}, github.Options{APIURL: fake.URL, WebURL: fake.URL})
	server.WithGitHub(GitHubDeps{Client: client, Users: github.NewUserTokens(client, st, "octocat"), Store: st, BaseURL: fixtureBaseURL})
	return st, identified(server.Handler()), exchanges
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
