package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

func (c *Client) DismissReview(ctx context.Context, tok Token, repo string, n int, reviewID int64) error {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return err
	}
	if reviewID <= 0 {
		return errors.New("github: missing review ID")
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/dismissals", repo, n, reviewID)
	body := map[string]string{"message": "Frosty updated the PR; review the new head"}
	_, err = c.REST(ctx, tok.Value, http.MethodPut, path, body, nil)
	return err
}

func (c *Client) ListComments(ctx context.Context, tok Token, repo string, n int) ([]string, error) {
	return c.listComments(ctx, tok, repo, n, nil)
}

// ListAppComments uses GitHub's installation slug, which can differ from
// the local configuration name. Missing identity never proves authorship.
func (c *Client) ListAppComments(ctx context.Context, tok Token, repo string, n int) ([]string, error) {
	inst, err := c.installationForRepo(ctx, repo)
	if err != nil {
		return nil, err
	}
	return c.listComments(ctx, tok, repo, n, &inst)
}

func (c *Client) listComments(ctx context.Context, tok Token, repo string, n int, author *installation) ([]string, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	var comments []string
	err = c.syncPages(ctx, tok.Value, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n), func(raw json.RawMessage) error {
		var page []struct {
			Body string
			User struct{ Type, Login string }
			App  struct{ ID int64 } `json:"performed_via_github_app"`
		}
		if json.Unmarshal(raw, &page) != nil || page == nil {
			return errors.New("github: invalid comments")
		}
		for _, comment := range page {
			if author != nil {
				bot := author.slug != "" && comment.User.Type == "Bot" && strings.EqualFold(comment.User.Login, author.slug+"[bot]")
				app := author.app.AppID > 0 && comment.App.ID == author.app.AppID
				if !bot && !app {
					continue
				}
			}
			comments = append(comments, c.redact(comment.Body, tok.Value))
		}
		return nil
	})
	return comments, err
}

func (c *Client) CreateComment(ctx context.Context, tok Token, repo string, n int, body string) error {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n)
	_, err = c.REST(ctx, tok.Value, http.MethodPost, path, map[string]string{"body": body}, nil)
	return err
}

func (c *Client) ClosePull(ctx context.Context, tok Token, repo string, n int) error {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d", repo, n)
	var result pullResponse
	if _, err := c.REST(ctx, tok.Value, http.MethodPatch, path, map[string]string{"state": "closed"}, &result); err != nil {
		return err
	}
	if result.Number != n || result.State != "closed" || result.Merged {
		return errors.New("github: PR closure not confirmed")
	}
	return nil
}

// ContainsBase compares immutable commits. A missing comparison (for
// example, a discarded base) cannot establish ancestry. Keep transient
// failures distinct from evidence that the branch was rewritten.
func (c *Client) ContainsBase(ctx context.Context, tok Token, repo, base, tip string) (bool, error) {
	status, err := c.Compare(ctx, tok, repo, base, tip)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return false, nil
	}
	return status == "identical" || status == "ahead", err
}
