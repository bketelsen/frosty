package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

func Manifest(name, webhookURL, redirectURL, callbackURL string) map[string]any {
	return map[string]any{
		"name":                     name,
		"description":              "Frosty delivery service (private)",
		"url":                      "https://github.com/bketelsen/frosty",
		"hook_attributes":          map[string]any{"url": webhookURL, "active": true},
		"redirect_url":             redirectURL,
		"callback_urls":            []string{callbackURL},
		"public":                   false,
		"request_oauth_on_install": false,
		"setup_on_update":          false,
		"default_permissions": map[string]string{
			"contents": "write", "pull_requests": "write", "checks": "write", "actions": "write",
			"issues": "read", "statuses": "read", "metadata": "read",
		},
		"default_events": []string{
			"pull_request", "pull_request_review", "check_run", "check_suite", "status", "workflow_run", "push", "issues",
		},
	}
}

type ManifestResult struct {
	ID                                                        int64
	Slug, ClientID, ClientSecret, WebhookSecret, PEM, HTMLURL string
	Owner                                                     string
}

func (ManifestResult) String() string                 { return "[redacted]" }
func (ManifestResult) GoString() string               { return "[redacted]" }
func (ManifestResult) Format(state fmt.State, _ rune) { writeRedacted(state) }

var manifestSlugPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

func (c *Client) ManifestCreateURL(account, state string, org bool) (string, error) {
	path := "/settings/apps/new"
	if org {
		path = "/organizations/" + url.PathEscape(account) + path
	}
	return relativeEndpoint(c.webURL, path+"?"+url.Values{"state": {state}}.Encode())
}

// ConvertManifest consumes the one-time code. Save the returned credentials
// before validating the remaining App metadata with ValidateManifestResult.
func (c *Client) ConvertManifest(ctx context.Context, code string) (ManifestResult, error) {
	if strings.TrimSpace(code) == "" || code == "." || code == ".." {
		return ManifestResult{}, errors.New("github: manifest conversion code is missing or invalid")
	}
	endpoint, err := relativeEndpoint(c.apiURL, "/app-manifests/"+url.PathEscape(code)+"/conversions")
	if err != nil {
		return ManifestResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return ManifestResult{}, errors.New("github: could not create manifest conversion request")
	}
	// The URL contains a one-time credential, so never forward it as a Referer.
	client := *c
	httpClient := *c.http
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.http = &httpClient
	resp, err := client.do(req)
	if err != nil {
		return ManifestResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ManifestResult{}, fmt.Errorf("github: manifest conversion returned HTTP %d", resp.StatusCode)
	}
	const maxResponse = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(body) > maxResponse {
		return ManifestResult{}, errors.New("github: could not read manifest conversion response")
	}
	var payload struct {
		ID            int64  `json:"id"`
		Slug          string `json:"slug"`
		ClientID      string `json:"client_id"`
		ClientSecret  string `json:"client_secret"`
		WebhookSecret string `json:"webhook_secret"`
		PEM           string `json:"pem"`
		HTMLURL       string `json:"html_url"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ManifestResult{}, errors.New("github: could not decode manifest conversion response")
	}
	// Only accept safe credential filenames and complete secrets here.
	if !manifestSlugPattern.MatchString(payload.Slug) || strings.TrimSpace(payload.ClientSecret) == "" ||
		strings.TrimSpace(payload.WebhookSecret) == "" || strings.TrimSpace(payload.PEM) == "" {
		return ManifestResult{}, errors.New("github: invalid or incomplete manifest credentials")
	}
	return ManifestResult{
		ID: payload.ID, Slug: payload.Slug, ClientID: payload.ClientID, ClientSecret: payload.ClientSecret,
		WebhookSecret: payload.WebhookSecret, PEM: payload.PEM, HTMLURL: strings.TrimSuffix(payload.HTMLURL, "/"), Owner: payload.Owner.Login,
	}, nil
}

func (c *Client) ValidateManifestResult(result ManifestResult) error {
	if result.ID <= 0 || strings.TrimSpace(result.Owner) == "" || strings.TrimSpace(result.ClientID) == "" {
		return errors.New("github: invalid or incomplete manifest conversion response")
	}
	appURL, err := relativeEndpoint(c.webURL, "/apps/"+result.Slug)
	if err != nil || result.HTMLURL != appURL {
		return errors.New("github: invalid app URL in manifest conversion response")
	}
	return nil
}
