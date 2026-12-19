package ghread

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/redact"
)

type Anonymous struct {
	APIURL, UserAgent string
	HTTP              *http.Client
}

func (a Anonymous) get(ctx context.Context, repo, path string, q url.Values, redirect bool, token github.Token) (*http.Response, error) {
	repo, err := ValidRepo(repo)
	if err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(a.APIURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/repos/"+repo+path, nil)
	if err != nil {
		return nil, errors.New("invalid GitHub request")
	}
	req.URL.RawQuery = q.Encode()
	if token.Value != "" {
		req.Header.Set("Authorization", "Bearer "+token.Value)
	}
	if a.UserAgent != "" {
		req.Header.Set("User-Agent", a.UserAgent)
	}
	client := http.Client{Timeout: time.Minute}
	if a.HTTP != nil {
		client = *a.HTTP
	}
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if !redirect || len(via) > 1 || next.URL.User != nil {
			return http.ErrUseLastResponse
		}
		next.Header.Del("Authorization")
		return nil
	}
	resp, err := client.Do(req)
	// Transport errors can contain signed redirect URLs. Never return them.
	if err != nil {
		return nil, errors.New("GitHub request failed")
	}
	if resp.StatusCode/100 != 2 {
		resp.Body.Close()
		return nil, &HTTPError{Status: resp.StatusCode, Path: redact.Scrub(path)}
	}
	return resp, nil
}

func (a Anonymous) JSON(ctx context.Context, repo, path string, q url.Values, out any) (bool, error) {
	return a.json(ctx, repo, path, q, out, github.Token{})
}

func (a Anonymous) json(ctx context.Context, repo, path string, q url.Values, out any, token github.Token) (bool, error) {
	resp, err := a.get(ctx, repo, path, q, false, token)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	const maxBytes = 16 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return false, errors.New("cannot read GitHub response")
	}
	if len(body) > maxBytes {
		return false, errors.New("GitHub response exceeds 16 MiB")
	}
	if err := json.Unmarshal(body, out); err != nil {
		return false, errors.New("invalid GitHub response")
	}
	return strings.Contains(strings.Join(resp.Header.Values("Link"), ","), `rel="next"`), nil
}

func (a Anonymous) Text(ctx context.Context, repo, path string) (string, error) {
	return a.text(ctx, repo, path, github.Token{})
}

func (a Anonymous) text(ctx context.Context, repo, path string, token github.Token) (string, error) {
	resp, err := a.get(ctx, repo, path, nil, true, token)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	const maxBytes = 64 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return "", errors.New("cannot read GitHub response")
	}
	if len(body) > maxBytes {
		return "", errors.New("GitHub log exceeds 64 MiB")
	}
	return string(body), nil
}
