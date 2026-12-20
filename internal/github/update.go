package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	var comments []string
	err = c.syncPages(ctx, tok.Value, fmt.Sprintf("/repos/%s/issues/%d/comments", repo, n), func(raw json.RawMessage) error {
		var page []struct{ Body string }
		if json.Unmarshal(raw, &page) != nil || page == nil {
			return errors.New("github: invalid comments")
		}
		for _, comment := range page {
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
