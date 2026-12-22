package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

type NewPull struct{ Title, Body, Head, Base string }

type Pull struct {
	Title, NodeID, BaseSHA                                    string
	Number                                                    int
	URL, HeadSHA, HeadRef, BaseRef, HeadRepo, BaseRepo, State string
	Draft, Merged                                             bool
	ReadyLabelKnown, HasReadyLabel                            bool // known if GitHub included the labels list
	// Conflicting is true only when GitHub reported mergeable: false (a
	// merge conflict with the base). It is false while GitHub is still
	// computing (null) and when the PR is mergeable.
	Conflicting bool
}

type pullRef struct {
	SHA  string `json:"sha"`
	Ref  string `json:"ref"`
	Repo struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

type pullResponse struct {
	Title     string                  `json:"title"`
	NodeID    string                  `json:"node_id"`
	Number    int                     `json:"number"`
	URL       string                  `json:"html_url"`
	Head      pullRef                 `json:"head"`
	Base      pullRef                 `json:"base"`
	State     string                  `json:"state"`
	Draft     bool                    `json:"draft"`
	Merged    bool                    `json:"merged"`
	Mergeable *bool                   `json:"mergeable"`
	Labels    []struct{ Name string } `json:"labels"`
}

func (p pullResponse) pull() Pull {
	hasReadyLabel := false
	for _, l := range p.Labels {
		if l.Name == ReadyLabel {
			hasReadyLabel = true
			break
		}
	}
	return Pull{
		Title: p.Title, NodeID: p.NodeID, BaseSHA: p.Base.SHA, Number: p.Number, URL: p.URL, State: p.State, Draft: p.Draft, Merged: p.Merged,
		HeadSHA: p.Head.SHA, HeadRef: p.Head.Ref, BaseRef: p.Base.Ref,
		HeadRepo: strings.ToLower(p.Head.Repo.FullName), BaseRepo: strings.ToLower(p.Base.Repo.FullName),
		Conflicting: p.Mergeable != nil && !*p.Mergeable, ReadyLabelKnown: p.Labels != nil, HasReadyLabel: hasReadyLabel,
	}
}

func (c *Client) CreatePull(ctx context.Context, tok Token, repo string, p NewPull) (Pull, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return Pull{}, err
	}
	body := map[string]any{"title": p.Title, "body": p.Body, "head": p.Head, "base": p.Base, "draft": true}
	var response pullResponse
	if _, err := c.REST(ctx, tok.Value, http.MethodPost, "/repos/"+repo+"/pulls", body, &response); err != nil {
		return Pull{}, err
	}
	return response.pull(), nil
}

func (c *Client) FindOpenPull(ctx context.Context, tok Token, repo, headOwner, branch string) (Pull, bool, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return Pull{}, false, err
	}
	path := "/repos/" + repo + "/pulls?state=open&head=" + url.QueryEscape(headOwner+":"+branch)
	var pulls []pullResponse
	if _, err := c.REST(ctx, tok.Value, http.MethodGet, path, nil, &pulls); err != nil {
		return Pull{}, false, err
	}
	if pulls == nil || len(pulls) > 1 {
		return Pull{}, false, errors.New("github: expected a list of at most one open pull for the head")
	}
	if len(pulls) == 0 {
		return Pull{}, false, nil
	}
	return pulls[0].pull(), true, nil
}

var pullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// GetPull reconciles a missed PR notice when CI polls after a restart.
func (c *Client) GetPull(ctx context.Context, tok Token, repo string, number int) (Pull, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return Pull{}, err
	}
	var response pullResponse
	if _, err = c.REST(ctx, tok.Value, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), nil, &response); err != nil {
		return Pull{}, err
	}
	p := response.pull()
	if p.Number != number || (p.State != "closed" && p.State != "open") ||
		(p.State == "open" || p.HeadSHA != "") && (!pullSHA.MatchString(p.HeadSHA) || p.HeadSHA == tok.Value) ||
		p.BaseSHA != "" && (!pullSHA.MatchString(p.BaseSHA) || p.BaseSHA == tok.Value) {
		return Pull{}, errors.New("github: invalid PR response")
	}
	return p, nil
}

type CheckRun struct{ Name, HeadSHA, DetailsURL, Summary, Text string }

func (c *Client) CreateCheckRun(ctx context.Context, tok Token, repo string, r CheckRun) error {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return err
	}
	output := map[string]string{"title": r.Name, "summary": r.Summary}
	if r.Text != "" {
		output["text"] = r.Text
	}
	body := map[string]any{
		"name": r.Name, "head_sha": r.HeadSHA, "details_url": r.DetailsURL,
		"status": "completed", "conclusion": "success", "output": output,
	}
	_, err = c.REST(ctx, tok.Value, http.MethodPost, "/repos/"+repo+"/check-runs", body, nil)
	return err
}
