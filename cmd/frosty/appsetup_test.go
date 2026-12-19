package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bketelsen/frosty/internal/github"
)

const (
	appSetupTestState = "fixture-state"
	appSetupTestCode  = "fixture-conversion-code"
	appSetupTestWeb   = "https://github.com"
)

func TestAppSetupValidatesCallbackURL(t *testing.T) {
	for _, tc := range []struct {
		name, callback string
		valid          bool
	}{
		{name: "custom host", callback: "https://dashboard.example.test/github/callback", valid: true},
		{name: "wrong path", callback: "https://dashboard.example.test/callback"},
		{name: "trailing slash", callback: "https://dashboard.example.test/github/callback/"},
		{name: "escaped path", callback: "https://dashboard.example.test/github/%63allback"},
		{name: "query", callback: "https://dashboard.example.test/github/callback?example=value"},
		{name: "empty query", callback: "https://dashboard.example.test/github/callback?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			var out bytes.Buffer
			err := runAppSetup(ctx, []string{
				"-account", "example-owner", "-name", "Frosty Example", "-out", filepath.Join(t.TempDir(), "credentials"),
				"-webhook-url", "https://hooks.example.test/github/webhook", "-callback-url", tc.callback,
			}, &out, &out)
			if tc.valid {
				if !errors.Is(err, context.Canceled) || !strings.Contains(out.String(), "Open http://127.0.0.1:") {
					t.Fatal("command rejected a valid callback on a custom dashboard host")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "-callback-url") || out.Len() != 0 {
				t.Fatal("command accepted an invalid OAuth callback URL")
			}
		})
	}
	var help bytes.Buffer
	if err := runAppSetup(t.Context(), []string{"-help"}, &help, &help); err != nil || !strings.Contains(help.String(), "/github/callback") {
		t.Fatal("command help does not specify the dashboard OAuth callback path")
	}
}

func fakeAppSetupGitHub(t *testing.T, owner, slug string, calls *atomic.Int32) *github.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/app-manifests/"+appSetupTestCode+"/conversions" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected manifest conversion request")
		}
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{
			"id": 101, "slug": slug, "owner": map[string]string{"login": owner}, "html_url": appSetupTestWeb + "/apps/" + slug,
			"client_id": "fixture-client-id", "client_secret": "fixture-client-secret", "webhook_secret": "fixture-webhook-secret", "pem": "fixture-private-key",
		}); err != nil {
			t.Error("could not write fake conversion response")
		}
	}))
	t.Cleanup(srv.Close)
	return github.NewClient(nil, github.Options{APIURL: srv.URL, WebURL: appSetupTestWeb})
}

func setupAppTestHandler(t *testing.T, client *github.Client, dir string, org bool, out *bytes.Buffer) (http.Handler, <-chan error) {
	t.Helper()
	h, done, err := newAppSetupHandler(client, appSetupOptions{
		account: "example-owner", name: `Frosty "Example"`, webhookURL: "https://hooks.example.test/github/webhook",
		callbackURL: "https://frosty.example.test/github/callback", out: dir, org: org,
	}, "http://localhost/callback", appSetupTestState, out)
	if err != nil {
		t.Fatal("could not create manifest handler")
	}
	return h, done
}

func sendAppSetupRequest(h http.Handler, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://localhost"+target, nil))
	return w
}

func appSetupTestResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	default:
		t.Fatal("callback did not report completion")
		return nil
	}
}

func TestAppSetupCallbackWritesFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "credentials")
	var out bytes.Buffer
	var calls atomic.Int32
	client := fakeAppSetupGitHub(t, "Example-Owner", "frosty-example", &calls)
	h, done := setupAppTestHandler(t, client, dir, true, &out)
	page := sendAppSetupRequest(h, "/")
	for _, want := range []string{`action="https://github.com/organizations/example-owner/settings/apps/new?state=fixture-state"`, `name="manifest"`, "redirect_url", "document.getElementById"} {
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), want) {
			t.Errorf("setup page missing %q", want)
		}
	}
	personal, _ := setupAppTestHandler(t, client, dir, false, &out)
	if page := sendAppSetupRequest(personal, "/"); !strings.Contains(page.Body.String(), `action="https://github.com/settings/apps/new?state=fixture-state"`) {
		t.Error("personal setup page does not post to the account settings")
	}
	wrong := sendAppSetupRequest(h, "/callback?state=wrong&code="+appSetupTestCode)
	if wrong.Code != http.StatusBadRequest || calls.Load() != 0 {
		t.Fatal("callback accepted mismatched state")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("wrong-state request wrote to destination")
	}
	good := sendAppSetupRequest(h, "/callback?state="+appSetupTestState+"&code="+appSetupTestCode)
	if good.Code != http.StatusOK || appSetupTestResult(t, done) != nil || calls.Load() != 1 {
		t.Fatal("valid callback failed")
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0700 {
		t.Error("credential directory is missing or mode is not 0700")
	}
	for name, want := range map[string]string{
		"frosty-example.private-key.pem": "fixture-private-key",
		"frosty-example.client-secret":   "fixture-client-secret",
		"frosty-example.webhook-secret":  "fixture-webhook-secret",
	} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if data, readErr := os.ReadFile(path); err != nil || readErr != nil || info.Mode().Perm() != 0600 || string(data) != want {
			t.Errorf("%s is missing, incorrect, or mode is not 0600", name)
		}
		if strings.Contains(out.String(), want) || strings.Contains(good.Body.String(), want) {
			t.Error("callback surfaced a credential")
		}
	}
	for _, want := range []string{"[[apps]]", "app_id = 101", `account = "example-owner"`, "https://github.com/apps/frosty-example/installations/new"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("configuration output missing %q", want)
		}
	}
	if replay := sendAppSetupRequest(h, "/callback?state="+appSetupTestState+"&code="+appSetupTestCode); replay.Code != http.StatusBadRequest || calls.Load() != 1 {
		t.Fatal("callback accepted a replay")
	}
	if strings.Contains(out.String()+good.Body.String()+wrong.Body.String(), appSetupTestCode) {
		t.Error("callback surfaced the conversion code")
	}
}

func TestAppSetupRefusesOverwrite(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		name := "regular file"
		if symlink {
			name = "symlink"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			const original = "existing fixture"
			protected := filepath.Join(dir, "frosty-example.webhook-secret")
			if symlink {
				target := filepath.Join(t.TempDir(), "protected")
				if err := os.Symlink(target, protected); err != nil {
					t.Fatal(err)
				}
				protected = target
			}
			if err := os.WriteFile(protected, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			var calls atomic.Int32
			h, done := setupAppTestHandler(t, fakeAppSetupGitHub(t, "example-owner", "frosty-example", &calls), dir, false, &out)
			if w := sendAppSetupRequest(h, "/callback?state="+appSetupTestState+"&code="+appSetupTestCode); w.Code != http.StatusInternalServerError || appSetupTestResult(t, done) == nil {
				t.Fatal("callback did not fail on an existing credential")
			}
			data, err := os.ReadFile(protected)
			if err != nil || string(data) != original {
				t.Fatal("existing credential was modified")
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 3 || out.Len() != 0 {
				t.Fatal("expected two preserved credentials, the original file, and no configuration output")
			}
			checkSavedCredential(t, dir, "private-key.pem", "fixture-private-key")
			checkSavedCredential(t, dir, "client-secret", "fixture-client-secret")
		})
	}
}

func TestAppSetupRejectsUnexpectedOwnerAndUnsafePaths(t *testing.T) {
	for _, tc := range []struct{ name, owner, slug string }{
		{"unsafe slug", "example-owner", "../frosty-example"},
		{"directory symlink", "example-owner", "frosty-example"},
		{"insecure directory", "example-owner", "frosty-example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "credentials")
			target := dir
			switch tc.name {
			case "directory symlink":
				target = t.TempDir()
				if err := os.Symlink(target, dir); err != nil {
					t.Fatal(err)
				}
			case "insecure directory":
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0755); err != nil {
					t.Fatal(err)
				}
			}

			var out bytes.Buffer
			var calls atomic.Int32
			h, done := setupAppTestHandler(t, fakeAppSetupGitHub(t, tc.owner, tc.slug, &calls), dir, false, &out)
			if w := sendAppSetupRequest(h, "/callback?state="+appSetupTestState+"&code="+appSetupTestCode); w.Code != http.StatusInternalServerError || appSetupTestResult(t, done) == nil {
				t.Fatal("callback accepted an unexpected owner or unsafe destination")
			}
			entries, err := os.ReadDir(target)
			if (err != nil && !os.IsNotExist(err)) || len(entries) != 0 || out.Len() != 0 {
				t.Fatal("rejected setup left credentials or configuration output")
			}
		})
	}
}

func checkSavedCredential(t *testing.T, dir, suffix, want string) {
	t.Helper()
	path := filepath.Join(dir, "frosty-example."+suffix)
	info, err := os.Stat(path)
	data, readErr := os.ReadFile(path)
	if err != nil || readErr != nil || info.Mode().Perm() != 0600 || string(data) != want {
		t.Errorf("missing or incorrect 0600 credential %s", suffix)
	}
}

func TestAppSetupKeepsCredentialsOnValidationFailure(t *testing.T) {
	for _, owner := range []string{"another-owner", ""} {
		t.Run("owner="+owner, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "credentials")
			var out bytes.Buffer
			var calls atomic.Int32
			h, done := setupAppTestHandler(t, fakeAppSetupGitHub(t, owner, "frosty-example", &calls), dir, false, &out)
			w := sendAppSetupRequest(h, "/callback?state="+appSetupTestState+"&code="+appSetupTestCode)
			err := appSetupTestResult(t, done)
			if w.Code != 500 || err == nil {
				t.Fatal("expected failed setup")
			}
			message := err.Error()
			for _, want := range []string{"frosty-example", "101", "delete", "GitHub"} {
				if !strings.Contains(message, want) {
					t.Errorf("missing recovery guidance %q", want)
				}
			}
			if out.Len() != 0 {
				t.Error("unexpected configuration output")
			}
			for suffix, secret := range map[string]string{"private-key.pem": "fixture-private-key", "client-secret": "fixture-client-secret", "webhook-secret": "fixture-webhook-secret"} {
				checkSavedCredential(t, dir, suffix, secret)
				if strings.Contains(message+w.Body.String(), secret) {
					t.Error("credential surfaced in error")
				}
			}
		})
	}
}
