package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

var ErrUserNotLinked = errors.New("github: user account not linked for this app")

type UserToken struct {
	Access           string
	AccessExpiresAt  time.Time
	Refresh          string
	RefreshExpiresAt time.Time
}

func (UserToken) String() string                 { return "[redacted]" }
func (UserToken) GoString() string               { return "[redacted]" }
func (UserToken) Format(state fmt.State, _ rune) { writeRedacted(state) }

func (c *Client) UserAuthorizeURL(app *App, state, redirectURI string) string {
	if app == nil {
		return ""
	}
	params := url.Values{
		"client_id":    {app.ClientID},
		"state":        {state},
		"redirect_uri": {redirectURI},
	}
	endpoint, _ := relativeEndpoint(c.webURL, "/login/oauth/authorize?"+params.Encode())
	return endpoint
}

func (c *Client) ExchangeUserCode(ctx context.Context, app *App, code, redirectURI string) (UserToken, error) {
	return c.requestUserToken(ctx, app, url.Values{"code": {code}, "redirect_uri": {redirectURI}})
}

func (c *Client) RefreshUserToken(ctx context.Context, app *App, refresh string) (UserToken, error) {
	return c.requestUserToken(ctx, app, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
}

func (c *Client) requestUserToken(ctx context.Context, app *App, form url.Values) (UserToken, error) {
	if app == nil || app.ClientID == "" || app.clientSecret == "" {
		return UserToken{}, errors.New("github: app requires OAuth client credentials")
	}
	endpoint, err := relativeEndpoint(c.webURL, "/login/oauth/access_token")
	if err != nil {
		return UserToken{}, err
	}
	form.Set("client_id", app.ClientID)
	form.Set("client_secret", app.clientSecret)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return UserToken{}, errors.New("github: could not create OAuth token request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.do(req)
	if err != nil {
		return UserToken{}, err
	}
	defer resp.Body.Close()
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	var payload struct {
		Access           string          `json:"access_token"`
		AccessExpiresIn  int64           `json:"expires_in"`
		Refresh          string          `json:"refresh_token"`
		RefreshExpiresIn int64           `json:"refresh_token_expires_in"`
		Error            json.RawMessage `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); err != nil {
		if !ok {
			return UserToken{}, fmt.Errorf("github: OAuth token endpoint returned HTTP %d", resp.StatusCode)
		}
		if ctx.Err() != nil {
			return UserToken{}, ctx.Err()
		}
		return UserToken{}, errors.New("github: could not decode OAuth token response")
	}
	if len(payload.Error) != 0 {
		var code string
		if json.Unmarshal(payload.Error, &code) == nil && code == "bad_refresh_token" {
			return UserToken{}, fmt.Errorf("github: refresh token was rejected: %w", ErrUserNotLinked)
		}
		if !ok {
			return UserToken{}, fmt.Errorf("github: OAuth token endpoint returned HTTP %d", resp.StatusCode)
		}
		return UserToken{}, errors.New("github: OAuth token request was rejected")
	}
	if !ok {
		return UserToken{}, fmt.Errorf("github: OAuth token endpoint returned HTTP %d", resp.StatusCode)
	}
	const maxExpirySeconds = int64((1<<63 - 1) / time.Second)
	if payload.Access == "" || payload.Refresh == "" ||
		payload.AccessExpiresIn <= 0 || payload.AccessExpiresIn > maxExpirySeconds ||
		payload.RefreshExpiresIn <= 0 || payload.RefreshExpiresIn > maxExpirySeconds {
		return UserToken{}, errors.New("github: incomplete or invalid OAuth token response")
	}
	now := c.now().UTC()
	return UserToken{
		Access:           payload.Access,
		AccessExpiresAt:  now.Add(time.Duration(payload.AccessExpiresIn) * time.Second),
		Refresh:          payload.Refresh,
		RefreshExpiresAt: now.Add(time.Duration(payload.RefreshExpiresIn) * time.Second),
	}, nil
}

func (c *Client) UserLogin(ctx context.Context, access string) (string, error) {
	var user struct {
		Login string `json:"login"`
	}
	if _, err := c.REST(ctx, access, http.MethodGet, "/user", nil, &user); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("github: could not read the authenticated user")
	}
	if user.Login == "" {
		return "", errors.New("github: authenticated user response is missing a login")
	}
	return user.Login, nil
}

type UserTokenStore interface {
	RevokeGitHubUserToken(ctx context.Context, app, deliveryID string) (bool, error)
	SaveGitHubUserToken(ctx context.Context, t store.GitHubUserToken) error
	GitHubUserToken(ctx context.Context, app string) (store.GitHubUserToken, bool, error)
}

type UserTokens struct {
	client        *Client
	store         UserTokenStore
	expectedLogin string
	cache         *userTokenCache
}

type userTokenCache struct {
	mu   sync.Mutex
	apps map[string]*userTokenState
}

type userTokenState struct {
	inUse   chan struct{}
	access  UserToken
	pending store.GitHubUserToken
}

func (UserTokens) String() string                 { return "[redacted]" }
func (UserTokens) GoString() string               { return "[redacted]" }
func (UserTokens) Format(state fmt.State, _ rune) { writeRedacted(state) }

func NewUserTokens(c *Client, st UserTokenStore, expectedLogin string) *UserTokens {
	return &UserTokens{
		client: c, store: st, expectedLogin: expectedLogin,
		cache: &userTokenCache{apps: make(map[string]*userTokenState)},
	}
}

func (u *UserTokens) acquire(ctx context.Context, app *App) (*userTokenState, error) {
	if app == nil {
		return nil, errors.New("github: app is required for user authorization")
	}
	u.cache.mu.Lock()
	state := u.cache.apps[app.Name]
	if state == nil {
		state = &userTokenState{inUse: make(chan struct{}, 1)}
		u.cache.apps[app.Name] = state
	}
	u.cache.mu.Unlock()
	select {
	case state.inUse <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-state.inUse
			return nil, err
		}
		return state, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (u *UserTokens) Link(ctx context.Context, app *App, code, redirectURI string) (string, error) {
	state, err := u.acquire(ctx, app)
	if err != nil {
		return "", err
	}
	defer func() { <-state.inUse }()
	// Finish the exchange and save even if the caller leaves after the code is consumed.
	oauthCtx := context.WithoutCancel(ctx)
	token, err := u.client.ExchangeUserCode(oauthCtx, app, code, redirectURI)
	if err != nil {
		return "", err
	}
	login, err := u.client.UserLogin(oauthCtx, token.Access)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(u.expectedLogin, login) {
		return "", errors.New("github: authenticated login does not match the configured user")
	}
	if err := u.saveRotation(ctx, state, app.Name, login, token); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return login, nil
}

// Revoke serializes a webhook revocation with linking and token rotation.
// Only clear cached and pending tokens if the delivery was newly committed.
func (u *UserTokens) Revoke(ctx context.Context, appID int64, deliveryID string) (bool, error) {
	for _, app := range u.client.apps {
		if app.AppID != appID {
			continue
		}
		state, err := u.acquire(ctx, app)
		if err != nil {
			return false, err
		}
		defer func() { <-state.inUse }()
		fresh, err := u.store.RevokeGitHubUserToken(ctx, app.Name, deliveryID)
		if err == nil && fresh {
			state.access = UserToken{}
			state.pending = store.GitHubUserToken{}
		}
		return fresh, err
	}
	return false, errors.New("github: unknown app for authorization revocation")
}

func (u *UserTokens) Access(ctx context.Context, app *App) (string, error) {
	state, err := u.acquire(ctx, app)
	if err != nil {
		return "", err
	}
	defer func() { <-state.inUse }()
	if err := u.savePending(ctx, state); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if state.access.AccessExpiresAt.After(u.client.now().Add(tokenRenewal)) {
		return state.access.Access, nil
	}
	stored, linked, err := u.store.GitHubUserToken(ctx, app.Name)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("github: could not read the stored user token")
	}
	if !linked || stored.Refresh == "" || stored.Login == "" || !strings.EqualFold(u.expectedLogin, stored.Login) {
		return "", ErrUserNotLinked
	}
	if !stored.RefreshExpiresAt.IsZero() && !u.client.now().Before(stored.RefreshExpiresAt) {
		return "", fmt.Errorf("github: refresh token expired: %w", ErrUserNotLinked)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// GitHub may consume the old refresh token as soon as it receives the request.
	// Keep the HTTP client's timeout and finish saving if the caller cancels.
	token, err := u.client.RefreshUserToken(context.WithoutCancel(ctx), app, stored.Refresh)
	if errors.Is(err, ErrUserNotLinked) {
		// Record the rejection so Settings shows the link as expired without asking GitHub.
		stored.RefreshExpiresAt, stored.UpdatedAt = u.client.now().UTC(), u.client.now().UTC()
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		_ = u.store.SaveGitHubUserToken(saveCtx, stored)
		return "", err
	}
	if err != nil {
		return "", err
	}
	if err := u.saveRotation(ctx, state, app.Name, stored.Login, token); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !token.AccessExpiresAt.After(u.client.now().Add(tokenRenewal)) {
		return "", errors.New("github: user access token expires within five minutes")
	}
	return state.access.Access, nil
}

func (u *UserTokens) saveRotation(ctx context.Context, state *userTokenState, app, login string, token UserToken) error {
	state.pending = store.GitHubUserToken{
		App: app, Login: login, Refresh: token.Refresh,
		RefreshExpiresAt: token.RefreshExpiresAt, UpdatedAt: u.client.now().UTC(),
	}
	// Retain the rotation for a persistence retry, and gate access on that save.
	state.access = UserToken{Access: token.Access, AccessExpiresAt: token.AccessExpiresAt}
	return u.savePending(ctx, state)
}

func (u *UserTokens) savePending(ctx context.Context, state *userTokenState) error {
	if state.pending.Refresh == "" {
		return nil
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	if err := u.store.SaveGitHubUserToken(saveCtx, state.pending); err != nil {
		return errors.New("github: could not save the rotated user token")
	}
	state.pending = store.GitHubUserToken{}
	return nil
}
