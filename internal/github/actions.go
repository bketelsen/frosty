package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

func (c *Client) ApprovePull(ctx context.Context, user Token, repo string, n int, head string) error {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return err
	}
	if head == "" {
		return errors.New("github: approval needs a head")
	}
	_, err = c.REST(ctx, user.Value, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, n), map[string]string{"event": "APPROVE", "commit_id": head}, nil)
	return err
}

type Review struct {
	ID                     int64
	Login, State, CommitID string
}

// PullReviews returns the latest review per user.
func (c *Client) PullReviews(ctx context.Context, tok Token, repo string, n int) ([]Review, error) {
	history, err := c.ReviewHistory(ctx, tok, repo, n)
	if err != nil {
		return nil, err
	}
	var reviews []Review
	index := map[string]int{}
	for _, r := range history {
		login := strings.ToLower(r.Login)
		i, ok := index[login]
		if !ok {
			i = len(reviews)
			index[login] = i
			reviews = append(reviews, Review{})
		}
		reviews[i] = r
	}
	return reviews, nil
}

// ReviewHistory includes earlier approvals even when a later review is a comment.
func (c *Client) ReviewHistory(ctx context.Context, tok Token, repo string, n int) ([]Review, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	var reviews []Review
	err = c.syncPages(ctx, tok.Value, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, n), func(raw json.RawMessage) error {
		var page []struct {
			ID       int64
			User     struct{ Login string }
			State    string
			CommitID string `json:"commit_id"`
		}
		if json.Unmarshal(raw, &page) != nil || page == nil {
			return errors.New("github: invalid reviews")
		}
		for _, r := range page {
			if r.User.Login != "" {
				reviews = append(reviews, Review{ID: r.ID, Login: r.User.Login, State: r.State, CommitID: r.CommitID})
			}
		}
		return nil
	})
	return reviews, err
}

func (c *Client) MarkReady(ctx context.Context, user Token, nodeID string) error {
	const query = `mutation($id: ID!) { markPullRequestReadyForReview(input:{pullRequestId:$id}) { pullRequest { id isDraft } } }`
	var result struct {
		MarkPullRequestReadyForReview struct {
			PullRequest struct {
				ID      string
				IsDraft bool
			}
		}
	}
	if err := c.GraphQL(ctx, user.Value, query, map[string]any{"id": nodeID}, &result); err != nil {
		return err
	}
	p := result.MarkPullRequestReadyForReview.PullRequest
	if p.ID != nodeID || p.IsDraft {
		return errors.New("github: could not confirm ready status")
	}
	return nil
}

func mergeVars(nodeID, head, method string) map[string]any {
	return map[string]any{"id": nodeID, "head": head, "method": strings.ToUpper(method)}
}

// MergePull merges at exactly head. For a squash merge with a headline, it
// sets the commit message to that headline and an empty body: GitHub's default
// squash message adds a Co-authored-by trailer for every commit author other
// than the merger.
func (c *Client) MergePull(ctx context.Context, user Token, nodeID, head, method, headline string) (merged, blocked bool, err error) {
	query := `mutation($id: ID!, $head: GitObjectID!, $method: PullRequestMergeMethod!) {
 mergePullRequest(input:{pullRequestId:$id, expectedHeadOid:$head, mergeMethod:$method}) { pullRequest { merged } }
 }`
	vars := mergeVars(nodeID, head, method)
	if headline != "" && strings.EqualFold(method, "squash") {
		query = `mutation($id: ID!, $head: GitObjectID!, $method: PullRequestMergeMethod!, $headline: String!, $body: String!) {
 mergePullRequest(input:{pullRequestId:$id, expectedHeadOid:$head, mergeMethod:$method, commitHeadline:$headline, commitBody:$body}) { pullRequest { merged } }
 }`
		vars["headline"], vars["body"] = headline, ""
	}
	var result struct {
		MergePullRequest struct{ PullRequest struct{ Merged bool } }
	}
	err = c.GraphQL(ctx, user.Value, query, vars, &result)
	if err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "required status check") || strings.Contains(msg, "is not mergeable") {
			return false, true, nil
		}
		return false, false, err
	}
	if !result.MergePullRequest.PullRequest.Merged {
		return false, false, errors.New("github: merge not confirmed")
	}
	return true, false, nil
}

// RepoMergeSettings reports which merge methods the repository allows. It uses
// GraphQL because REST GET /repos/{repo} omits the allow_* fields for tokens
// without write access, such as Frosty's read-only installation tokens. A
// missing answer is an error, never "not allowed".
func (c *Client) RepoMergeSettings(ctx context.Context, tok Token, repo string) (squash, merge, rebase bool, err error) {
	repo, err = normalizeRepo(repo)
	if err != nil {
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	const query = `query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { squashMergeAllowed mergeCommitAllowed rebaseMergeAllowed } }`
	var result struct {
		Repository *struct {
			Squash *bool `json:"squashMergeAllowed"`
			Merge  *bool `json:"mergeCommitAllowed"`
			Rebase *bool `json:"rebaseMergeAllowed"`
		} `json:"repository"`
	}
	if err = c.GraphQL(ctx, tok.Value, query, map[string]any{"owner": owner, "name": name}, &result); err != nil {
		return
	}
	r := result.Repository
	if r == nil || r.Squash == nil || r.Merge == nil || r.Rebase == nil {
		return false, false, false, errors.New("github: repository merge settings unavailable")
	}
	return *r.Squash, *r.Merge, *r.Rebase, nil
}

type PullFile struct {
	Filename, Status     string
	PreviousFilename     string `json:"previous_filename"`
	Additions, Deletions int
	Patch                string
}

func (c *Client) CompareFiles(ctx context.Context, tok Token, repo, base, head string) ([]PullFile, bool, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, false, err
	}
	if !pullSHA.MatchString(base) || !pullSHA.MatchString(head) {
		return nil, false, errors.New("github: missing or invalid comparison SHA")
	}
	var result struct {
		Files []PullFile `json:"files"`
	}
	path := "/repos/" + repo + "/compare/" + base + "..." + head
	if _, err = c.REST(ctx, tok.Value, http.MethodGet, path, nil, &result); err != nil {
		return nil, false, err
	}
	if result.Files == nil {
		return nil, false, errors.New("github: missing comparison files")
	}
	// GitHub may stop at exactly 300 without indicating that more files exist.
	truncated := len(result.Files) >= 300
	files := result.Files[:min(300, len(result.Files))]
	remaining := 1 << 20
	for i := range files {
		f := &files[i]
		if len(f.Patch) > remaining {
			f.Patch = ""
			remaining = 0
			truncated = true
		}
		if f.Patch == "" && f.Additions+f.Deletions > 0 {
			truncated = true
		}
		remaining -= len(f.Patch)
	}
	return files, truncated, nil
}

// RerunFailedJobs must not replay a POST through a 307 or 308, including
// redirects to the same origin. Keep the shared client's policy unchanged.
func (c *Client) RerunFailedJobs(ctx context.Context, tok Token, repo string, id int64) error {
	repo, err := normalizeRepo(repo)
	if err != nil || id <= 0 {
		return errors.New("github: invalid rerun target")
	}
	once := *c
	hc := *c.http
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	once.http = &hc
	_, err = once.REST(ctx, tok.Value, http.MethodPost, fmt.Sprintf("/repos/%s/actions/runs/%d/rerun-failed-jobs", repo, id), nil, nil)
	return err
}
