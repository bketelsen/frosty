package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

type fakeUserTokenStore struct {
	tokens  map[string]store.GitHubUserToken
	saveErr error
}

func (s *fakeUserTokenStore) RevokeGitHubUserToken(ctx context.Context, app, deliveryID string) (bool, error) {
	delete(s.tokens, app)
	return true, nil
}

func (s *fakeUserTokenStore) SaveGitHubUserToken(ctx context.Context, token store.GitHubUserToken) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.tokens[token.App] = token
	return nil
}

func (s *fakeUserTokenStore) GitHubUserToken(ctx context.Context, app string) (store.GitHubUserToken, bool, error) {
	token, ok := s.tokens[app]
	return token, ok, ctx.Err()
}

func TestUserAuthorizeURL(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	webURL := "https://github.example"
	redirect := "https://frosty.example/github/callback?query=one&other=two"
	c := NewClient([]*App{app}, Options{WebURL: webURL})
	u, err := url.Parse(c.UserAuthorizeURL(app, "state +", redirect))
	if err != nil {
		t.Fatal("invalid authorize URL")
	}
	if u.Scheme != "https" || u.Host != "github.example" || u.Path != "/login/oauth/authorize" ||
		u.Query().Get("client_id") != app.ClientID || u.Query().Get("state") != "state +" ||
		u.Query().Get("redirect_uri") != redirect || u.Query().Has("client_secret") {
		t.Fatal("unexpected authorization endpoint or parameters")
	}
}

func TestExchangeUserCode(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	redirect := "https://frosty.example/github/callback"
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/login/oauth/access_token" ||
			r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
			r.Header.Get("Accept") != "application/json" || r.Header.Get("User-Agent") != "frosty/test" {
			t.Error("unexpected OAuth request")
		}
		if err := r.ParseForm(); err != nil {
			t.Error("could not parse OAuth form")
		}
		for key, value := range map[string]string{
			"client_id": app.ClientID, "client_secret": "fixture-secret", "code": "fixture-code", "redirect_uri": redirect,
		} {
			if r.PostForm.Get(key) != value {
				t.Errorf("unexpected OAuth form value for %s", key)
			}
		}
		writeUserToken(t, w, "fixture-access", "fixture-refresh")
	})
	c := NewClient([]*App{app}, Options{WebURL: srv.URL, UserAgent: "frosty/test", Now: fakeGitHubNow})
	token, err := c.ExchangeUserCode(t.Context(), app, "fixture-code", redirect)
	if err != nil || token.Access != "fixture-access" || token.Refresh != "fixture-refresh" ||
		!token.AccessExpiresAt.Equal(fakeGitHubNow().Add(28800*time.Second)) ||
		!token.RefreshExpiresAt.Equal(fakeGitHubNow().Add(15897600*time.Second)) {
		t.Fatalf("unexpected OAuth token or expiry: %v", err)
	}
	if got := fmt.Sprintf("%v %+v %#v", token, token, token); got != "[redacted] [redacted] [redacted]" {
		t.Fatal("token formatting did not redact credentials")
	}

	for _, failure := range []struct {
		status int
		value  string
	}{
		{http.StatusOK, "fixture-code"},
		{http.StatusOK, ""},
		{http.StatusBadRequest, "fixture-code"},
	} {
		srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
			writeFakeJSON(t, w, failure.status, map[string]any{
				"error": failure.value, "error_description": "fixture-secret",
				"access_token": "fixture-access", "expires_in": 28800,
				"refresh_token": "fixture-refresh", "refresh_token_expires_in": 15897600,
			})
		})
		c := NewClient([]*App{app}, Options{WebURL: srv.URL})
		got, err := c.ExchangeUserCode(t.Context(), app, "fixture-code", redirect)
		if err == nil || got != (UserToken{}) || strings.Contains(err.Error(), "fixture-") {
			t.Fatal("OAuth error was accepted or exposed credentials")
		}
	}
}

func TestLinkRejectsOtherLogin(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	for _, login := range []string{"someone-else", "Octocat"} {
		t.Run(login, func(t *testing.T) {
			srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/login/oauth/access_token":
					writeUserToken(t, w, "fixture-access", "fixture-refresh")
				case "/user":
					if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer fixture-access" {
						t.Error("unexpected user lookup")
					}
					writeFakeJSON(t, w, http.StatusOK, map[string]string{"login": login})
				default:
					t.Error("unexpected GitHub path")
					w.WriteHeader(http.StatusNotFound)
				}
			})
			c := NewClient([]*App{app}, Options{APIURL: srv.URL, WebURL: srv.URL, Now: fakeGitHubNow})
			st := &fakeUserTokenStore{tokens: make(map[string]store.GitHubUserToken)}
			users := NewUserTokens(c, st, "octocat")
			got, err := users.Link(t.Context(), app, "fixture-code", "https://frosty.example/github/callback")
			if login == "someone-else" {
				if err == nil || got != "" || len(st.tokens) != 0 {
					t.Fatal("linked a different GitHub account")
				}
			} else {
				if err != nil || got != login || st.tokens[app.Name].Refresh != "fixture-refresh" {
					t.Fatalf("did not persist the expected account: %v", err)
				}
				access, err := users.Access(t.Context(), app)
				if err != nil || access != "fixture-access" {
					t.Fatalf("did not reuse linked access: %v", err)
				}
			}
		})
	}
}

func TestAccessRefreshesAndSavesRotatedTokenFirst(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	for _, saveFails := range []bool{false, true} {
		name := "saved"
		if saveFails {
			name = "save failure"
		}
		t.Run(name, func(t *testing.T) {
			now := fakeGitHubNow()
			var calls atomic.Int32
			srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/user" {
					writeFakeJSON(t, w, http.StatusOK, map[string]string{"login": "octocat"})
					return
				}
				if err := r.ParseForm(); err != nil {
					t.Error("could not parse OAuth form")
				}
				switch calls.Add(1) {
				case 1:
					writeUserToken(t, w, "fixture-old-access", "fixture-old-refresh")
				case 2:
					if r.URL.Path != "/login/oauth/access_token" || r.Method != http.MethodPost ||
						r.PostForm.Get("grant_type") != "refresh_token" ||
						r.PostForm.Get("refresh_token") != "fixture-old-refresh" ||
						r.PostForm.Get("client_id") != app.ClientID || r.PostForm.Get("client_secret") != "fixture-secret" {
						t.Error("unexpected refresh request")
					}
					writeUserToken(t, w, "fixture-new-access", "fixture-new-refresh")
				default:
					t.Error("unexpected additional token request")
					w.WriteHeader(http.StatusConflict)
				}
			})
			c := NewClient([]*App{app}, Options{APIURL: srv.URL, WebURL: srv.URL, Now: func() time.Time { return now }})
			st := &fakeUserTokenStore{tokens: make(map[string]store.GitHubUserToken)}
			users := NewUserTokens(c, st, "octocat")
			if _, err := users.Link(t.Context(), app, "fixture-code", "https://frosty.example/github/callback"); err != nil {
				t.Fatal(err)
			}
			now = now.Add(8 * time.Hour)
			if saveFails {
				st.saveErr = errors.New("store error containing fixture-new-refresh")
			}
			access, err := users.Access(t.Context(), app)
			if saveFails {
				if err == nil || access != "" || strings.Contains(err.Error(), "fixture-") {
					t.Fatal("cache access escaped a failed save or leaked a credential")
				}
				st.saveErr = nil
				access, err = users.Access(t.Context(), app)
			}
			if err != nil || access != "fixture-new-access" || st.tokens[app.Name].Refresh != "fixture-new-refresh" {
				t.Fatalf("rotated access and persisted refresh disagree: %v", err)
			}
		})
	}
}

func TestAccessNotLinked(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	st := &fakeUserTokenStore{tokens: make(map[string]store.GitHubUserToken)}
	c := NewClient([]*App{app}, Options{})
	users := NewUserTokens(c, st, "octocat")
	if _, err := users.Access(t.Context(), app); !errors.Is(err, ErrUserNotLinked) {
		t.Fatalf("expected ErrUserNotLinked, got %v", err)
	}

	st.tokens[app.Name] = store.GitHubUserToken{App: app.Name, Login: "someone-else", Refresh: "fixture-refresh"}
	if _, err := users.Access(t.Context(), app); !errors.Is(err, ErrUserNotLinked) {
		t.Fatalf("expected ErrUserNotLinked for a different account, got %v", err)
	}
}

func TestAccessRejectsShortLivedTokenAndSavesItsRotation(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	var requests atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			writeFakeJSON(t, w, http.StatusOK, map[string]any{
				"access_token": "fixture-short-access", "expires_in": 300,
				"refresh_token": "fixture-rotated-refresh", "refresh_token_expires_in": 15897600,
			})
			return
		}
		if err := r.ParseForm(); err != nil || r.PostForm.Get("refresh_token") != "fixture-rotated-refresh" {
			t.Error("next refresh did not use the previous rotation")
		}
		writeUserToken(t, w, "fixture-new-access", "fixture-new-refresh")
	})
	c := NewClient([]*App{app}, Options{WebURL: srv.URL, Now: fakeGitHubNow})
	st := &fakeUserTokenStore{tokens: map[string]store.GitHubUserToken{
		app.Name: {App: app.Name, Login: "octocat", Refresh: "fixture-old-refresh"},
	}}
	users := NewUserTokens(c, st, "octocat")
	access, err := users.Access(t.Context(), app)
	if access != "" || err == nil || st.tokens[app.Name].Refresh != "fixture-rotated-refresh" {
		t.Fatalf("short-lived access was returned or rotation was lost: %v", err)
	}
	access, err = users.Access(t.Context(), app)
	if access != "fixture-new-access" || err != nil || requests.Load() != 2 {
		t.Fatalf("did not refresh short-lived access: %v", err)
	}
}

func TestAccessSerializesRefreshAndPreservesRotationAfterCancellation(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	started, unblock := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
		}
		<-unblock
		writeUserToken(t, w, "fixture-new-access", "fixture-new-refresh")
	})
	c := NewClient([]*App{app}, Options{WebURL: srv.URL, Now: fakeGitHubNow})
	st := &fakeUserTokenStore{tokens: map[string]store.GitHubUserToken{
		app.Name: {App: app.Name, Login: "octocat", Refresh: "fixture-old-refresh", RefreshExpiresAt: fakeGitHubNow().Add(time.Hour)},
	}}
	users := NewUserTokens(c, st, "octocat")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan error, 1)
	go func() {
		access, err := users.Access(ctx, app)
		if access != "" {
			t.Error("canceled refresh returned access")
		}
		first <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(unblock)
		t.Fatal("first refresh did not start")
	}
	cancel()
	second := make(chan error, 1)
	go func() {
		access, err := users.Access(t.Context(), app)
		if access != "fixture-new-access" {
			t.Error("concurrent refresh did not receive the cached token")
		}
		second <- err
	}()
	close(unblock)
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("first refresh error = %v, want canceled", err)
	}
	if err := <-second; err != nil {
		t.Errorf("second refresh error = %v", err)
	}
	if requests.Load() != 1 || st.tokens[app.Name].Refresh != "fixture-new-refresh" {
		t.Fatal("refresh was repeated or rotation was lost")
	}
}

func writeUserToken(t *testing.T, w http.ResponseWriter, access, refresh string) {
	t.Helper()
	writeFakeJSON(t, w, http.StatusOK, map[string]any{
		"access_token": access, "expires_in": 28800, "refresh_token": refresh, "refresh_token_expires_in": 15897600,
	})
}

func TestAccessTreatsUnusableRefreshTokenAsNotLinked(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	for _, name := range []string{"expired", "rejected", "rejected-http-400", "valid"} {
		t.Run(name, func(t *testing.T) {
			now := fakeGitHubNow()
			var requests atomic.Int32
			srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if name == "rejected" || name == "rejected-http-400" {
					status := http.StatusOK
					if name == "rejected-http-400" {
						status = http.StatusBadRequest
					}
					writeFakeJSON(t, w, status, map[string]string{"error": "bad_refresh_token"})
					return
				}
				writeUserToken(t, w, "fixture-new-access", "fixture-new-refresh")
			})
			c := NewClient([]*App{app}, Options{APIURL: srv.URL, WebURL: srv.URL, Now: func() time.Time { return now }})
			expires := now.Add(time.Hour)
			if name == "expired" {
				expires = now.Add(-time.Second)
			}
			st := &fakeUserTokenStore{tokens: map[string]store.GitHubUserToken{
				app.Name: {App: app.Name, Login: "octocat", Refresh: "fixture-refresh", RefreshExpiresAt: expires},
			}}
			access, err := NewUserTokens(c, st, "octocat").Access(t.Context(), app)
			if name == "valid" {
				if err != nil || access != "fixture-new-access" {
					t.Fatalf("valid token did not refresh: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrUserNotLinked) || access != "" {
				t.Fatalf("expected ErrUserNotLinked, got %v", err)
			}
			if want := int32(1); name == "expired" && requests.Load() != 0 || name != "expired" && requests.Load() != want {
				t.Fatalf("unexpected request count %d", requests.Load())
			}
			if name != "expired" && !st.tokens[app.Name].RefreshExpiresAt.Equal(now) {
				t.Fatalf("rejection was not recorded: expiry %v", st.tokens[app.Name].RefreshExpiresAt)
			}
		})
	}
}

func TestAccessKeepsGenericErrorForUnrelatedOAuthFailures(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-secret")
	for name, reply := range map[string]struct {
		status int
		body   any
	}{
		"http 400 other error": {http.StatusBadRequest, map[string]string{"error": "incorrect_client_credentials"}},
		"http 500":             {http.StatusInternalServerError, map[string]string{"message": "fixture"}},
		"http 200 other error": {http.StatusOK, map[string]string{"error": "unauthorized_client"}},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) { writeFakeJSON(t, w, reply.status, reply.body) })
			c := NewClient([]*App{app}, Options{APIURL: srv.URL, WebURL: srv.URL, Now: fakeGitHubNow})
			expires := fakeGitHubNow().Add(time.Hour)
			st := &fakeUserTokenStore{tokens: map[string]store.GitHubUserToken{
				app.Name: {App: app.Name, Login: "octocat", Refresh: "fixture-refresh", RefreshExpiresAt: expires},
			}}
			_, err := NewUserTokens(c, st, "octocat").Access(t.Context(), app)
			if err == nil || errors.Is(err, ErrUserNotLinked) {
				t.Fatalf("expected a generic error, got %v", err)
			}
			if !st.tokens[app.Name].RefreshExpiresAt.Equal(expires) {
				t.Fatal("unrelated failure changed the stored expiry")
			}
		})
	}
}
