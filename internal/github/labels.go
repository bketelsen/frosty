package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// ReadyLabel is frostyard core's signal to the owner (ADR-0068, ADR-0077):
// the review passed at the PR head, CI is green and nothing else is pending.
const ReadyLabel = "ready-for-human"

// AddLabel adds one label to a pull request. GitHub creates a label the
// repository does not have yet. A publish token (pull_requests: write) is
// enough.
func (c *Client) AddLabel(ctx context.Context, tok Token, repo string, number int, name string) error {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/repos/%s/issues/%d/labels", repo, number)
	_, err = c.REST(ctx, tok.Value, http.MethodPost, path, map[string][]string{"labels": {name}}, nil)
	return err
}

// RemoveLabel removes one label from a pull request. A label the pull request
// no longer carries is not an error.
func (c *Client) RemoveLabel(ctx context.Context, tok Token, repo string, number int, name string) error {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/repos/%s/issues/%d/labels/%s", repo, number, url.PathEscape(name))
	_, err = c.REST(ctx, tok.Value, http.MethodDelete, path, nil, nil)
	var api *APIError
	if errors.As(err, &api) && api.Status == http.StatusNotFound {
		return nil
	}
	return err
}
