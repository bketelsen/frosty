package github

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/config"
)

func testJWTClaims(t *testing.T, value string, key *rsa.PublicKey) map[string]any {
	t.Helper()
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		t.Error("invalid JWT structure")
		return nil
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Error("invalid JWT signature encoding")
		return nil
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature); err != nil {
		t.Error("JWT signature did not verify")
		return nil
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	var algorithm struct {
		Alg string `json:"alg"`
	}
	if err != nil || json.Unmarshal(header, &algorithm) != nil || algorithm.Alg != "RS256" {
		t.Error("JWT algorithm was not RS256")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		t.Error("could not decode JWT claims")
	}
	return claims
}

func TestAppJWT(t *testing.T) {
	for _, tc := range []struct {
		clientID string
		issuer   string
	}{
		{"fixture-client-id", "fixture-client-id"},
		{"", "42"},
	} {
		app, key := newTestApp(t, "example", tc.clientID, 42)
		c := NewClient([]*App{app}, Options{Now: fakeGitHubNow})
		value, err := c.AppJWT(app)
		if err != nil {
			t.Fatal(err)
		}
		claims := testJWTClaims(t, value, &key.PublicKey)
		if claims["iss"] != tc.issuer ||
			claims["iat"] != float64(fakeGitHubNow().Add(-time.Minute).Unix()) ||
			claims["exp"] != float64(fakeGitHubNow().Add(9*time.Minute).Unix()) {
			t.Error("JWT issuer or timestamps did not match")
		}
	}
}

func TestCredentialFormattingRedactsNumericVerbs(t *testing.T) {
	app := NewApp("example", "example", "fixture-client", 1, nil, "fixture-client-secret")
	client := NewClient([]*App{app}, Options{})
	token := Token{Value: "fixture-installation-token"}
	userToken := UserToken{Access: "fixture-user-token", Refresh: "fixture-refresh-token"}
	for _, value := range []any{
		*app, app, *client, client, token, &token, userToken, &userToken,
		UserTokens{client: client}, NewUserTokens(client, nil, "octocat"),
	} {
		for _, verb := range []string{"%d", "%x", "%#v"} {
			if fmt.Sprintf(verb, value) != "[redacted]" {
				t.Errorf("%T did not redact credential formatting for %s", value, verb)
			}
		}
	}
}

func TestLoadAppsReadsPKCS1AndPKCS8(t *testing.T) {
	_, key := newTestApp(t, "example", "fixture-client-id", 42)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal("could not encode test key")
	}
	dir := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	const clientSecret = "fixture-client-secret"
	if err := os.WriteFile(filepath.Join(dir, "example-client-secret"), []byte(clientSecret), 0600); err != nil {
		t.Fatal(err)
	}
	for _, format := range []pem.Block{
		{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)},
		{Type: "PRIVATE KEY", Bytes: pkcs8},
	} {
		if err := os.WriteFile(filepath.Join(dir, "example-private-key"), pem.EncodeToMemory(&format), 0600); err != nil {
			t.Fatal(err)
		}
		apps, err := LoadApps([]config.App{{
			Name: "example", Account: "example-org", ClientID: "fixture-client-id", AppID: 42,
			PrivateKeyFile: "example-private-key", ClientSecretFile: "example-client-secret",
		}})
		if err != nil {
			t.Fatal(err)
		}
		if len(apps) != 1 || apps[0].Account != "example-org" || apps[0].clientSecret != clientSecret {
			t.Fatal("app identity or client secret did not load")
		}
		c := NewClient(apps, Options{Now: fakeGitHubNow})
		value, err := c.AppJWT(apps[0])
		if err != nil {
			t.Fatal(err)
		}
		testJWTClaims(t, value, &key.PublicKey)
		if strings.Contains(fmt.Sprintf("%v %+v %#v", apps[0], *apps[0], *apps[0]), clientSecret) {
			t.Error("app formatting leaked the client secret")
		}
	}
}

func TestRepoTokenNarrowsRequest(t *testing.T) {
	app, key := newTestApp(t, "example", "fixture-client-id", 99)
	var requests atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		const bearer = "Bearer "
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, bearer) || testJWTClaims(t, strings.TrimPrefix(auth, bearer), &key.PublicKey)["iss"] != app.ClientID {
			t.Error("request did not carry the app JWT")
		}
		if r.Header.Get("User-Agent") != "frosty/test" || r.Header.Get("Accept") != "application/vnd.github+json" ||
			r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Error("request did not carry the GitHub API headers")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/example-org/frosty/installation":
			writeFakeJSON(t, w, 200, map[string]int64{"id": 42})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
			var got map[string]any
			want := map[string]any{
				"repositories": []any{"frosty"},
				"permissions":  map[string]any{"contents": "read"},
			}
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, want) {
				t.Error("request did not narrow the repository and permissions")
			}
			writeFakeJSON(t, w, 201, map[string]any{"token": "fixture-token", "expires_at": fakeGitHubNow().Add(time.Hour)})
		default:
			t.Error("unexpected GitHub endpoint")
			http.NotFound(w, r)
		}
	})
	c := NewClient([]*App{app}, Options{APIURL: srv.URL, UserAgent: "frosty/test", Now: fakeGitHubNow})
	for _, repo := range []string{"Example-Org/Frosty", "example-org/frosty"} {
		tok, err := c.RepoToken(t.Context(), repo, Permissions{"contents": "read"})
		if err != nil {
			t.Fatal(err)
		}
		if tok.Value != "fixture-token" || !tok.ExpiresAt.Equal(fakeGitHubNow().Add(time.Hour)) {
			t.Error("token value or expiry did not match")
		}
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestRepoTokenRenewsNearExpiry(t *testing.T) {
	app, _ := newTestApp(t, "example", "fixture-client-id", 99)
	var mints atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example-org/frosty/installation":
			writeFakeJSON(t, w, 200, map[string]int64{"id": 42})
		case "/app/installations/42/access_tokens":
			lifetime := time.Hour
			if mints.Add(1) == 1 {
				lifetime = 4 * time.Minute
			}
			writeFakeJSON(t, w, 201, map[string]any{"token": "fixture-token", "expires_at": fakeGitHubNow().Add(lifetime)})
		default:
			t.Error("unexpected GitHub endpoint")
			http.NotFound(w, r)
		}
	})
	c := NewClient([]*App{app}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
	if got, err := c.RepoToken(t.Context(), "example-org/frosty", Permissions{"contents": "read"}); err == nil || got.Value != "" {
		t.Error("token with fewer than five minutes remaining was returned")
	}
	if got, err := c.RepoToken(t.Context(), "example-org/frosty", Permissions{"contents": "read"}); err != nil || got.Value == "" {
		t.Fatalf("second token was not minted: %v", err)
	}
	if got := mints.Load(); got != 2 {
		t.Errorf("mints = %d, want 2", got)
	}
}

func TestInstallationForRepoTriesEachApp(t *testing.T) {
	first, firstKey := newTestApp(t, "first", "fixture-first-id", 98)
	second, secondKey := newTestApp(t, "second", "fixture-second-id", 99)
	var requests atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		request := requests.Add(1)
		if r.Method != http.MethodGet || (r.URL.Path != "/repos/example-org/frosty/installation" &&
			r.URL.Path != "/repos/example-org/other/installation") {
			t.Error("unexpected GitHub endpoint")
			http.NotFound(w, r)
			return
		}
		app, key := first, firstKey
		if request%2 == 0 {
			app, key = second, secondKey
		}
		if testJWTClaims(t, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), &key.PublicKey)["iss"] != app.ClientID {
			t.Error("request used the wrong app JWT")
		}
		if request == 2 {
			writeFakeJSON(t, w, 200, map[string]int64{"id": 7})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	c := NewClient([]*App{first, second}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
	for range 2 {
		app, id, err := c.InstallationForRepo(t.Context(), "example-org/frosty")
		if err != nil || app != second || id != 7 {
			t.Fatalf("wrong installation: id = %d, error = %v", id, err)
		}
	}
	_, _, err := c.InstallationForRepo(t.Context(), "example-org/other")
	if !errors.Is(err, ErrNotInstalled) {
		t.Errorf("error = %v, want ErrNotInstalled", err)
	}
	if got := requests.Load(); got != 4 {
		t.Errorf("requests = %d, want 4", got)
	}
}

func TestInstallationForRepoContinuesAfterAppFailure(t *testing.T) {
	first, _ := newTestApp(t, "first", "fixture-first-id", 98)
	second, _ := newTestApp(t, "second", "fixture-second-id", 99)
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"invalid signing key", 0},
		{"unauthorized", http.StatusUnauthorized},
		{"upstream error", http.StatusInternalServerError},
		{"invalid installation ID", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			firstApp := first
			wantRequests := int32(2)
			if tc.status == 0 {
				firstApp = NewApp("misconfigured", "example-org", "fixture-first-id", 98, nil, "")
				wantRequests = 1
			}
			var requests atomic.Int32
			srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 && tc.status != 0 {
					writeFakeJSON(t, w, tc.status, map[string]int64{"id": 0})
					return
				}
				writeFakeJSON(t, w, http.StatusOK, map[string]int64{"id": 7})
			})
			c := NewClient([]*App{firstApp, second}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
			app, id, err := c.InstallationForRepo(t.Context(), "example-org/frosty")
			if err != nil || app != second || id != 7 {
				t.Errorf("wrong installation: id = %d, error = %v", id, err)
			}
			if got := requests.Load(); got != wantRequests {
				t.Errorf("requests = %d, want %d", got, wantRequests)
			}
		})
	}
}

func TestInstallationForRepoPreservesFailureAfterNotFound(t *testing.T) {
	first, _ := newTestApp(t, "first", "fixture-first-id", 98)
	second, _ := newTestApp(t, "second", "fixture-second-id", 99)
	var requests atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			writeFakeJSON(t, w, http.StatusUnauthorized, map[string]string{"message": "Authentication failed"})
			return
		}
		http.NotFound(w, r)
	})
	c := NewClient([]*App{first, second}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
	_, _, err := c.InstallationForRepo(t.Context(), "example-org/frosty")
	var apiError *APIError
	if !errors.As(err, &apiError) || apiError.Status != http.StatusUnauthorized {
		t.Errorf("error = %v, want the first App's unauthorized response", err)
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
}

func TestInstallationForRepoHonorsCancellation(t *testing.T) {
	app, _ := newTestApp(t, "example", "fixture-client-id", 99)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var requests int
	httpClient := &http.Client{Transport: testHTTPTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		cancel()
		return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
	})}
	c := NewClient([]*App{app, app}, Options{HTTP: httpClient, Now: fakeGitHubNow})
	_, _, err := c.InstallationForRepo(ctx, "example-org/frosty")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want cancellation", err)
	}
	_, _, err = c.InstallationForRepo(ctx, "example-org/other")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want cancellation on entry", err)
	}
	if requests != 1 {
		t.Errorf("requests = %d, want 1", requests)
	}
}

func TestTokenNeverPrints(t *testing.T) {
	const value = "fixture-token"
	tok := Token{Value: value, ExpiresAt: fakeGitHubNow()}
	if got := fmt.Sprintf("%v %+v %#v", tok, tok, tok); got != "[redacted] [redacted] [redacted]" {
		t.Error("token formatting was not fully redacted")
	}
}

func TestRESTParsesAPIError(t *testing.T) {
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		writeFakeJSON(t, w, 422, map[string]string{
			"message":           "Validation Failed",
			"documentation_url": "https://docs.example.invalid/validation",
		})
	})
	c := NewClient(nil, Options{APIURL: srv.URL})
	_, err := c.REST(t.Context(), "fixture-token", http.MethodGet, "/test", nil, nil)
	var apiError *APIError
	if !errors.As(err, &apiError) || apiError.Status != 422 || apiError.Message != "Validation Failed" ||
		apiError.DocumentationURL != "https://docs.example.invalid/validation" ||
		!strings.Contains(err.Error(), "422") {
		t.Errorf("unexpected API error: %v", err)
	}
}

func TestGraphQLErrors(t *testing.T) {
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/graphql" {
			t.Error("unexpected GraphQL endpoint")
		}
		writeFakeJSON(t, w, 200, map[string]any{"errors": []map[string]string{{"message": "x"}}})
	})
	c := NewClient(nil, Options{APIURL: srv.URL})
	err := c.GraphQL(t.Context(), "fixture-token", "query { viewer { login } }", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "x") {
		t.Errorf("error = %v, want the GraphQL error", err)
	}
}

func TestGitHubErrorsRedactReflectedCredentials(t *testing.T) {
	const bearer = "fixture-bearer"
	app, _ := newTestApp(t, "example", "fixture-client-id", 99)
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		const reflected = "Validation Failed fixture-bearer fixture-client-secret"
		if r.URL.Path == "/graphql" {
			writeFakeJSON(t, w, 200, map[string]any{"errors": []map[string]string{{"message": reflected}}})
			return
		}
		writeFakeJSON(t, w, 422, map[string]string{
			"message":           reflected,
			"documentation_url": "https://docs.example.invalid/" + bearer,
		})
	})
	c := NewClient([]*App{app}, Options{APIURL: srv.URL})
	_, restErr := c.REST(t.Context(), bearer, http.MethodGet, "/test", nil, nil)
	queryErr := c.GraphQL(t.Context(), bearer, "query { viewer { login } }", nil, nil)
	for _, err := range []error{restErr, queryErr} {
		if err == nil {
			t.Fatal("expected an error")
		}
		text := fmt.Sprintf("%v %+v %#v", err, err, err)
		if !strings.Contains(text, "Validation Failed") || strings.Contains(text, bearer) || strings.Contains(text, "fixture-client-secret") {
			t.Error("unexpected error detail or leaked credentials")
		}
	}
}

func TestInstallationTokenRequiresNarrowScope(t *testing.T) {
	app, _ := newTestApp(t, "example", "fixture-client-id", 99)
	var mints atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		mints.Add(1)
		var got map[string]any
		want := map[string]any{"permissions": map[string]any{"metadata": "read"}}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, want) {
			t.Error("unexpected installation metadata token request")
		}
		writeFakeJSON(t, w, 201, map[string]any{"token": "fixture-token", "expires_at": fakeGitHubNow().Add(time.Hour)})
	})
	c := NewClient([]*App{app}, Options{APIURL: srv.URL, Now: fakeGitHubNow})
	for _, tc := range []struct {
		repos []string
		perms Permissions
	}{
		{[]string{"frosty"}, nil},
		{[]string{"frosty"}, Permissions{"administration": "write"}},
		{[]string{"another-org/frosty"}, Permissions{"contents": "read"}},
		{nil, Permissions{"contents": "read"}},
	} {
		if _, err := c.InstallationToken(t.Context(), app, 42, tc.repos, tc.perms); err == nil {
			t.Error("accepted an installation token without narrow scope")
		}
	}
	if _, err := c.InstallationToken(t.Context(), app, 42, nil, Permissions{"metadata": "read"}); err != nil {
		t.Fatal(err)
	}
	if got := mints.Load(); got != 1 {
		t.Errorf("mints = %d, want 1", got)
	}
}

type testHTTPTransport func(*http.Request) (*http.Response, error)

func (f testHTTPTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRESTDoesNotReflectTransportErrors(t *testing.T) {
	const bearer = "fixture-token"
	httpClient := &http.Client{Transport: testHTTPTransport(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("fixture transport error: " + r.Header.Get("Authorization"))
	})}
	c := NewClient(nil, Options{APIURL: "https://api.example.invalid", HTTP: httpClient})
	_, err := c.REST(t.Context(), bearer, http.MethodGet, "/test", nil, nil)
	if err == nil || strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), bearer) {
		t.Error("transport error was not safely reported")
	}
}

func TestRESTDiscardsResponseWithNilOutput(t *testing.T) {
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test", "present")
		_, _ = io.WriteString(w, "plain text")
	})
	c := NewClient(nil, Options{APIURL: srv.URL})
	h, err := c.REST(t.Context(), "", http.MethodGet, "/test", nil, nil)
	if err != nil || h.Get("X-Test") != "present" {
		t.Fatalf("unexpected REST result: %v", err)
	}
}

func TestRepoTokenRenewsCachedToken(t *testing.T) {
	app, _ := newTestApp(t, "example", "client", 1)
	var mints atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/a/b/installation":
			writeFakeJSON(t, w, 200, map[string]int{"id": 42})
		case "/app/installations/42/access_tokens":
			n := mints.Add(1)
			writeFakeJSON(t, w, 201, map[string]any{"token": fmt.Sprintf("fixture-%d", n), "expires_at": fakeGitHubNow().Add(time.Duration(n) * time.Hour)})
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
		}
	})
	now := fakeGitHubNow()
	c := NewClient([]*App{app}, Options{APIURL: srv.URL, Now: func() time.Time { return now }})
	for _, tc := range []struct {
		minutes int
		want    int32
	}{{0, 1}, {54, 1}, {56, 2}, {57, 2}} {
		now = fakeGitHubNow().Add(time.Duration(tc.minutes) * time.Minute)
		tok, err := c.RepoToken(t.Context(), "a/b", ReadPermissions)
		if err != nil || mints.Load() != tc.want || tok.Value != fmt.Sprintf("fixture-%d", tc.want) {
			t.Fatalf("at minute %d got %d mints, want %d, err %v", tc.minutes, mints.Load(), tc.want, err)
		}
	}
}

func TestLoadAppsPrivateKeyMode(t *testing.T) {
	_, key := newTestApp(t, "example", "client", 7)
	dir := t.TempDir()
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	path := filepath.Join(dir, "app.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret"), []byte("client-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	// systemd 257 delivers credentials as 0440 root:root and grants the unit's user
	// read access through an ACL, in a directory only that unit can reach. A
	// credential name is therefore refused only when others can read it; a plain
	// path is refused when group or others can.
	for _, mode := range []os.FileMode{0600, 0400, 0440, 0640, 0620, 0610, 0604, 0602, 0601} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"app.pem", path} {
			_, err := LoadApps([]config.App{{Name: "test", PrivateKeyFile: name, ClientSecretFile: "secret"}})
			allowed := mode&0077 == 0
			if name == "app.pem" {
				allowed = mode&0007 == 0
			}
			if allowed {
				if err != nil {
					t.Errorf("%o %s: %v", mode, name, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "readable") {
				t.Errorf("%o %s: want error naming file and its access, got %v", mode, name, err)
			}
		}
	}
}

func TestBotIdentityByInstallationSlug(t *testing.T) {
	app, _ := newTestApp(t, "configured-name", "client", 7)
	var calls atomic.Int32
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error(r.Method)
		}
		switch r.URL.EscapedPath() {
		case "/repos/o/one/installation", "/repos/o/two/installation":
			fmt.Fprint(w, `{"id":42,"app_slug":"snow"}`)
		case "/repos/o/other/installation":
			fmt.Fprint(w, `{"id":43,"app_slug":"ice"}`)
		case "/repos/o/missing/installation":
			fmt.Fprint(w, `{"id":44}`)
		case "/users/snow%5Bbot%5D":
			switch calls.Add(1) {
			case 1:
				w.WriteHeader(503)
			case 2:
				fmt.Fprint(w, `{"id":0}`)
			default:
				fmt.Fprint(w, `{"id":12345678901}`)
			}
		case "/users/ice%5Bbot%5D":
			fmt.Fprint(w, `{"id":456}`)
		default:
			t.Error(r.URL)
			http.NotFound(w, r)
		}
	})
	c := NewClient([]*App{app}, Options{APIURL: srv.URL})
	for _, repo := range []string{"o/missing", "o/one", "o/one"} {
		if _, _, err := c.BotIdentity(t.Context(), repo); err == nil {
			t.Errorf("accepted invalid identity for %s", repo)
		}
	}
	for _, repo := range []string{"o/one", "o/two"} {
		name, email, err := c.BotIdentity(t.Context(), repo)
		if err != nil || name != "snow[bot]" || email != "12345678901+snow[bot]@users.noreply.github.com" {
			t.Fatal(repo, name, email, err)
		}
	}
	name, email, err := c.BotIdentity(t.Context(), "o/other")
	if err != nil || name != "ice[bot]" || email != "456+ice[bot]@users.noreply.github.com" || calls.Load() != 3 {
		t.Fatal(name, email, calls.Load(), err)
	}
}
