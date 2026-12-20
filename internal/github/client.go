package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Options struct {
	APIURL, WebURL, UserAgent string
	HTTP                      *http.Client
	Now                       func() time.Time
}

type Client struct {
	apps      []*App
	apiURL    string
	webURL    string
	userAgent string
	http      *http.Client
	now       func() time.Time
	cache     *clientCache
}

type clientCache struct {
	mu            sync.Mutex
	installations map[string]installation
	botIDs        map[string]int64
	tokens        map[installationTokenKey]Token
	syncInstalls  chan struct{}
}

func (Client) String() string                 { return "[redacted]" }
func (Client) GoString() string               { return "[redacted]" }
func (Client) Format(state fmt.State, _ rune) { writeRedacted(state) }

func NewClient(apps []*App, opts Options) *Client {
	if opts.APIURL == "" {
		opts.APIURL = "https://api.github.com"
	}
	if opts.WebURL == "" {
		opts.WebURL = "https://github.com"
	}
	if opts.UserAgent == "" {
		opts.UserAgent = "frosty/dev"
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	httpClient := &http.Client{}
	if opts.HTTP != nil {
		*httpClient = *opts.HTTP
	}
	if httpClient.Timeout <= 0 || httpClient.Timeout > 20*time.Second {
		httpClient.Timeout = 20 * time.Second
	}
	checkRedirect := httpClient.CheckRedirect
	httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// Never forward bearer headers or credential bodies to a different origin.
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return http.ErrUseLastResponse
		}
		if checkRedirect != nil {
			return checkRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("github: too many redirects")
		}
		return nil
	}
	return &Client{
		apps: slices.Clone(apps), apiURL: strings.TrimRight(opts.APIURL, "/"), webURL: strings.TrimRight(opts.WebURL, "/"),
		userAgent: opts.UserAgent, http: httpClient, now: opts.Now,
		cache: &clientCache{
			installations: make(map[string]installation),
			botIDs:        make(map[string]int64),
			tokens:        make(map[installationTokenKey]Token),
			syncInstalls:  make(chan struct{}, 1),
		},
	}
}

func (c *Client) Apps() []*App { return slices.Clone(c.apps) }

func (c *Client) REST(ctx context.Context, token, method, path string, body, out any) (http.Header, error) {
	endpoint, err := relativeEndpoint(c.apiURL, path)
	if err != nil {
		return nil, err
	}
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, errors.New("github: could not encode request")
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, input)
	if err != nil {
		return nil, errors.New("github: could not create request")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return resp.Header, c.readAPIError(resp, token)
	case out == nil:
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			return resp.Header, errors.New("github: could not read API response")
		}
	case resp.StatusCode != http.StatusNoContent:
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return resp.Header, errors.New("github: could not decode API response")
		}
	}
	return resp.Header, nil
}

// ValidEndpointBase checks a configured HTTP(S) base before paths are appended.
func ValidEndpointBase(base string) bool {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(base, "?#") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n != 0
	}
	return true
}

func relativeEndpoint(base, path string) (string, error) {
	if !ValidEndpointBase(base) {
		return "", errors.New("github: invalid endpoint base URL")
	}
	ref, err := url.Parse(path)
	if err != nil || ref.Scheme != "" || ref.Host != "" || strings.HasPrefix(path, "//") || ref.Fragment != "" {
		return "", errors.New("github: API path must be relative")
	}
	return base + "/" + strings.TrimPrefix(path, "/"), nil
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", c.userAgent)
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := c.http.Do(req)
	if err != nil {
		if cause := req.Context().Err(); cause != nil {
			return nil, cause
		}
		return nil, errors.New("github: HTTP request failed")
	}
	return resp, nil
}

func (c *Client) GraphQL(ctx context.Context, token, query string, vars map[string]any, out any) error {
	body := struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables,omitempty"`
	}{Query: query, Variables: vars}
	var response struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if _, err := c.REST(ctx, token, http.MethodPost, "/graphql", body, &response); err != nil {
		return err
	}
	if len(response.Errors) > 0 {
		messages := make([]string, 0, len(response.Errors))
		for _, item := range response.Errors {
			if item.Message != "" {
				messages = append(messages, c.redact(item.Message, token))
			}
		}
		if len(messages) == 0 {
			return errors.New("github: GraphQL returned an error")
		}
		return fmt.Errorf("github: GraphQL: %s", strings.Join(messages, ", "))
	}
	if out != nil && json.Unmarshal(response.Data, out) != nil {
		return errors.New("github: could not decode GraphQL data")
	}
	return nil
}
