package github

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestManifestPermissionsExact(t *testing.T) {
	manifest := Manifest("Frosty Example", "https://hooks.example.test/github/webhook", "http://localhost/callback", "https://frosty.example.test/github/callback")
	want := map[string]string{
		"contents": "write", "pull_requests": "write", "checks": "write", "actions": "write",
		"issues": "read", "statuses": "read", "metadata": "read",
	}
	if got := manifest["default_permissions"]; !reflect.DeepEqual(got, want) {
		t.Errorf("default_permissions = %v, want %v", got, want)
	}
	delete(manifest, "default_permissions")
	delete(manifest, "default_events")
	fields := map[string]any{
		"name": "Frosty Example", "url": "https://github.com/bketelsen/frosty",
		"hook_attributes": map[string]any{"url": "https://hooks.example.test/github/webhook", "active": true},
		"redirect_url":    "http://localhost/callback", "callback_urls": []string{"https://frosty.example.test/github/callback"},
		"description": "Frosty delivery service (private)", "public": false,
		"request_oauth_on_install": false, "setup_on_update": false,
	}
	if !reflect.DeepEqual(manifest, fields) {
		t.Errorf("manifest = %v, want %v", manifest, fields)
	}
}

func TestManifestEventsExact(t *testing.T) {
	want := []string{"pull_request", "pull_request_review", "check_run", "check_suite", "status", "workflow_run", "push", "issues"}
	if got := Manifest("", "", "", "")["default_events"]; !reflect.DeepEqual(got, want) {
		t.Errorf("default_events = %v, want %v", got, want)
	}
}

func TestConvertManifest(t *testing.T) {
	const code = "fixture/code?with-query"
	want := ManifestResult{
		ID: 101, Slug: "frosty-example", ClientID: "fixture-client-id", ClientSecret: "fixture-client-secret",
		WebhookSecret: "fixture-webhook-secret", PEM: "fixture-private-key", HTMLURL: "https://github.com/apps/frosty-example", Owner: "example-owner",
	}
	srv := newFakeGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.EscapedPath() != "/app-manifests/fixture%2Fcode%3Fwith-query/conversions" || r.URL.RawQuery != "" {
			t.Error("unexpected manifest conversion request")
		}
		if r.Header.Get("Authorization") != "" || r.Header.Get("User-Agent") != "frosty/test" ||
			r.Header.Get("Accept") != "application/vnd.github+json" || r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Error("unexpected manifest conversion headers")
		}
		writeFakeJSON(t, w, http.StatusCreated, map[string]any{
			"id": want.ID, "slug": want.Slug, "client_id": want.ClientID, "client_secret": want.ClientSecret,
			"webhook_secret": want.WebhookSecret, "pem": want.PEM, "html_url": want.HTMLURL, "owner": map[string]string{"login": want.Owner},
		})
	})
	c := NewClient(nil, Options{APIURL: srv.URL, UserAgent: "frosty/test"})
	result, err := c.ConvertManifest(t.Context(), code)
	if err != nil || result != want {
		t.Fatal("conversion did not return the expected app metadata and credentials")
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		if fmt.Sprintf(format, result) != "[redacted]" {
			t.Errorf("manifest result formatting with %s was not redacted", format)
		}
	}

	t.Run("reflected credentials", func(t *testing.T) {
		failure := newFakeGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			writeFakeJSON(t, w, http.StatusBadRequest, map[string]string{"message": code + " " + want.ClientSecret})
		})
		c := NewClient(nil, Options{APIURL: failure.URL})
		got, err := c.ConvertManifest(t.Context(), code)
		if err == nil || got != (ManifestResult{}) || strings.Contains(err.Error(), code) || strings.Contains(err.Error(), want.ClientSecret) {
			t.Fatal("failure returned manifest data or reflected credentials")
		}
	})
}
