package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Permissions map[string]string

var ReadPermissions = Permissions{
	"contents": "read", "issues": "read", "pull_requests": "read", "actions": "read",
	"checks": "read", "statuses": "read", "metadata": "read",
}

var PublishPermissions = Permissions{
	"contents": "write", "pull_requests": "write", "checks": "write",
}

type Token struct {
	Value     string
	ExpiresAt time.Time
}

func (Token) String() string                 { return "[redacted]" }
func (Token) GoString() string               { return "[redacted]" }
func (Token) Format(state fmt.State, _ rune) { writeRedacted(state) }

type installation struct {
	slug      string
	app       *App
	id        int64
	expiresAt time.Time
}

type installationTokenKey struct {
	app          *App
	installation int64
	scope        string
}

type installationTokenScope struct {
	Repositories []string    `json:"repositories,omitempty"`
	Permissions  Permissions `json:"permissions"`
}

const (
	installationTTL = 10 * time.Minute
	tokenRenewal    = 5 * time.Minute
)

var repoSegmentPattern = regexp.MustCompile(`^[a-z0-9._-]+$`)

func normalizeRepo(repo string) (string, error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	owner, name, _ := strings.Cut(repo, "/")
	if !validRepoSegment(owner) || !validRepoSegment(name) {
		return "", errors.New("github: repository must be owner/name")
	}
	return repo, nil
}

func validRepoSegment(segment string) bool {
	return segment != "." && segment != ".." && repoSegmentPattern.MatchString(segment)
}

func (c *Client) InstallationForRepo(ctx context.Context, repo string) (*App, int64, error) {
	inst, err := c.installationForRepo(ctx, repo)
	return inst.app, inst.id, err
}

func (c *Client) installationForRepo(ctx context.Context, repo string) (installation, error) {
	if err := ctx.Err(); err != nil {
		return installation{}, err
	}
	repo, err := normalizeRepo(repo)
	if err != nil {
		return installation{}, err
	}
	c.cache.mu.Lock()
	cached, ok := c.cache.installations[repo]
	c.cache.mu.Unlock()
	if ok && c.now().Before(cached.expiresAt) {
		return cached, nil
	}

	return c.fetchInstallation(ctx, repo)
}

// FreshInstallationForRepo bypasses the discovery cache for an authorization check.
func (c *Client) FreshInstallationForRepo(ctx context.Context, repo string) (*App, int64, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, 0, err
	}
	inst, err := c.fetchInstallation(ctx, repo)
	return inst.app, inst.id, err
}

func (c *Client) fetchInstallation(ctx context.Context, repo string) (installation, error) {
	var firstFailure error
	for _, app := range c.apps {
		inst, appErr := c.lookupInstallation(ctx, app, repo)
		if err := ctx.Err(); err != nil {
			return installation{}, err
		}
		if appErr != nil {
			if firstFailure == nil {
				firstFailure = appErr
			}
			continue
		}
		if inst.id == 0 {
			continue
		}
		inst.expiresAt = c.now().Add(installationTTL)
		c.cache.mu.Lock()
		c.cache.installations[repo] = inst
		c.cache.mu.Unlock()
		return inst, nil
	}
	if firstFailure != nil {
		return installation{}, firstFailure
	}
	return installation{}, ErrNotInstalled
}

func (c *Client) lookupInstallation(ctx context.Context, app *App, repo string) (installation, error) {
	token, err := c.AppJWT(app)
	if err != nil {
		return installation{}, err
	}
	var response struct {
		ID   int64  `json:"id"`
		Slug string `json:"app_slug"`
	}
	if _, err := c.REST(ctx, token, http.MethodGet, "/repos/"+repo+"/installation", nil, &response); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return installation{}, nil
		}
		return installation{}, err
	}
	if response.ID <= 0 {
		return installation{}, errors.New("github: invalid installation ID in response")
	}
	return installation{app: app, id: response.ID, slug: response.Slug}, nil
}

// BotIdentity returns the Git author and committer for the installed App.
// Bot user IDs are stable across installation and access token renewals.
func (c *Client) BotIdentity(ctx context.Context, repo string) (name, email string, err error) {
	inst, err := c.installationForRepo(ctx, repo)
	if err != nil {
		return "", "", err
	}
	if !validRepoSegment(inst.slug) {
		return "", "", errors.New("github: invalid App slug in installation response")
	}
	name = inst.slug + "[bot]"
	c.cache.mu.Lock()
	id := c.cache.botIDs[inst.slug]
	c.cache.mu.Unlock()
	if id == 0 {
		var user struct {
			ID int64 `json:"id"`
		}
		if _, err := c.REST(ctx, "", http.MethodGet, "/users/"+url.PathEscape(name), nil, &user); err != nil {
			return "", "", err
		}
		if user.ID <= 0 {
			return "", "", errors.New("github: invalid App bot user ID in response")
		}
		id = user.ID
		c.cache.mu.Lock()
		c.cache.botIDs[inst.slug] = id
		c.cache.mu.Unlock()
	}
	return name, fmt.Sprintf("%d+%s@users.noreply.github.com", id, name), nil
}

func (c *Client) RepoToken(ctx context.Context, repo string, perms Permissions) (Token, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return Token{}, err
	}
	app, id, err := c.InstallationForRepo(ctx, repo)
	if err != nil {
		return Token{}, err
	}
	_, name, _ := strings.Cut(repo, "/")
	return c.InstallationToken(ctx, app, id, []string{name}, perms)
}

func (c *Client) InstallationToken(ctx context.Context, app *App, installationID int64, repos []string, perms Permissions) (Token, error) {
	if installationID <= 0 {
		return Token{}, errors.New("github: installation ID must be positive")
	}
	scope, err := tokenScope(repos, perms)
	if err != nil {
		return Token{}, err
	}
	// The scope contains strings only. Its JSON representation orders the permission keys.
	encoded, err := json.Marshal(scope)
	if err != nil {
		return Token{}, errors.New("github: could not encode installation token scope")
	}
	key := installationTokenKey{app: app, installation: installationID, scope: string(encoded)}
	c.cache.mu.Lock()
	cached, ok := c.cache.tokens[key]
	c.cache.mu.Unlock()
	if ok && cached.ExpiresAt.After(c.now().Add(tokenRenewal)) {
		return cached, nil
	}

	appJWT, err := c.AppJWT(app)
	if err != nil {
		return Token{}, err
	}
	var response struct {
		Value     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	if _, err := c.REST(ctx, appJWT, http.MethodPost, path, json.RawMessage(encoded), &response); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			// This endpoint issues credentials the client has not seen before.
			return Token{}, &APIError{Status: apiErr.Status, Message: http.StatusText(apiErr.Status)}
		}
		return Token{}, err
	}
	token := Token(response)
	if strings.TrimSpace(token.Value) == "" || !token.ExpiresAt.After(c.now().Add(tokenRenewal)) {
		return Token{}, errors.New("github: installation token missing or expires within five minutes")
	}
	c.cache.mu.Lock()
	c.cache.tokens[key] = token
	c.cache.mu.Unlock()
	return token, nil
}

func tokenScope(repos []string, perms Permissions) (installationTokenScope, error) {
	if len(perms) == 0 {
		return installationTokenScope{}, errors.New("github: installation token requires explicit permissions")
	}
	for permission, access := range perms {
		switch permission {
		case "contents", "pull_requests", "checks", "actions":
			if access == "read" || access == "write" {
				continue
			}
		case "issues", "statuses", "metadata":
			if access == "read" {
				continue
			}
		}
		return installationTokenScope{}, errors.New("github: installation token permissions exceed app scope")
	}
	if len(repos) == 0 && (len(perms) != 1 || perms["metadata"] != "read") {
		return installationTokenScope{}, errors.New("github: installation-wide tokens may only read metadata")
	}

	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		name := strings.ToLower(strings.TrimSpace(repo))
		if !validRepoSegment(name) {
			return installationTokenScope{}, errors.New("github: installation token requires repository names without owners")
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return installationTokenScope{Repositories: slices.Compact(names), Permissions: perms}, nil
}
