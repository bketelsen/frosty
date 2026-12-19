package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var ErrNotInstalled = errors.New("github: app not installed on repository")

func writeRedacted(state fmt.State) {
	_, _ = io.WriteString(state, "[redacted]")
}

type APIError struct {
	Status                    int
	Message, DocumentationURL string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("github: API returned %d: %s", e.Status, e.Message)
}

func (c *Client) readAPIError(resp *http.Response, secrets ...string) *APIError {
	var detail struct {
		Message          string `json:"message"`
		DocumentationURL string `json:"documentation_url"`
	}
	result := &APIError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&detail) == nil {
		if detail.Message != "" {
			result.Message = c.redact(detail.Message, secrets...)
		}
		result.DocumentationURL = c.redact(detail.DocumentationURL, secrets...)
	}
	return result
}

var tokenPattern = regexp.MustCompile(`(?:gh[pousr]_|github_pat_)[A-Za-z0-9_-]+|eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

func (c *Client) redact(message string, secrets ...string) string {
	values := make([]string, 0, 3*(len(secrets)+len(c.apps)))
	add := func(secret string) {
		if secret != "" {
			values = append(values, secret, url.PathEscape(secret), url.QueryEscape(secret))
		}
	}
	for _, secret := range secrets {
		add(secret)
	}
	for _, app := range c.apps {
		if app != nil {
			add(app.clientSecret)
		}
	}
	// Match longer values first so an overlapping shorter secret cannot expose a suffix.
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(values))
	for _, value := range values {
		pairs = append(pairs, value, "[redacted]")
	}
	return tokenPattern.ReplaceAllString(strings.NewReplacer(pairs...).Replace(message), "[redacted]")
}
