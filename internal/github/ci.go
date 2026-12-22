package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"
)

type CheckRunState struct {
	ID                                                        int64
	StartedAt                                                 time.Time
	Name, Status, Conclusion, App, HTMLURL, Event, DetailsURL string
	AppID, CheckSuiteID                                       int64
}

func (r CheckRunState) FromApp(app *App) bool {
	return r.AppID > 0 && r.AppID == app.AppID
}

type StatusState struct {
	Context   string `json:"context"`
	State     string `json:"state"`
	TargetURL string `json:"target_url"`
}

type Requirements struct {
	Names, Warnings []string
}

func (c *Client) RequiredChecks(ctx context.Context, tok Token, repo, branch string) (Requirements, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return Requirements{}, err
	}
	var result Requirements
	unavailable := func(source string, err error) bool {
		var api *APIError
		if !errors.As(err, &api) || api.Status != http.StatusForbidden && api.Status != http.StatusNotFound {
			return false
		}
		result.Warnings = append(result.Warnings, fmt.Sprintf("Required checks from %s could not be read (%d)", source, api.Status))
		return true
	}
	root := "/repos/" + repo
	branch = url.PathEscape(branch)
	type check struct {
		Context string `json:"context"`
	}
	var classic struct {
		Protection struct {
			Required struct {
				Contexts []string `json:"contexts"`
				Checks   []check  `json:"checks"`
			} `json:"required_status_checks"`
		} `json:"protection"`
	}
	_, err = c.REST(ctx, tok.Value, http.MethodGet, root+"/branches/"+branch, nil, &classic)
	if err != nil && !unavailable("branch protection", err) {
		return Requirements{}, err
	}
	names := classic.Protection.Required.Contexts
	for _, check := range classic.Protection.Required.Checks {
		names = append(names, check.Context)
	}

	var rulesetNames []string
	err = c.syncPages(ctx, tok.Value, root+"/rules/branches/"+branch, func(raw json.RawMessage) error {
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Checks []check `json:"required_status_checks"`
			} `json:"parameters"`
		}
		if json.Unmarshal(raw, &rules) != nil || rules == nil {
			return errors.New("github: invalid branch rules response")
		}
		for _, rule := range rules {
			if rule.Type == "required_status_checks" {
				for _, check := range rule.Parameters.Checks {
					rulesetNames = append(rulesetNames, check.Context)
				}
			}
		}
		return nil
	})
	// If a later page is unavailable, don't enforce just part of a source.
	if err == nil {
		names = append(names, rulesetNames...)
	} else if !unavailable("rulesets", err) {
		return Requirements{}, err
	}
	slices.Sort(names)
	result.Names = slices.Compact(names)
	return result, nil
}

func (c *Client) CheckRuns(ctx context.Context, tok Token, repo, sha string) ([]CheckRunState, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	var runs []CheckRunState
	path := "/repos/" + repo + "/commits/" + url.PathEscape(sha) + "/check-runs"
	err = c.syncPages(ctx, tok.Value, path, func(raw json.RawMessage) error {
		var page struct {
			Runs []struct {
				ID         int64     `json:"id"`
				StartedAt  time.Time `json:"started_at"`
				Name       string    `json:"name"`
				Status     string    `json:"status"`
				Conclusion string    `json:"conclusion"`
				App        struct {
					Slug string `json:"slug"`
					ID   int64  `json:"id"`
				} `json:"app"`
				HTMLURL    string `json:"html_url"`
				DetailsURL string `json:"details_url"`
				Suite      struct {
					ID int64 `json:"id"`
				} `json:"check_suite"`
			} `json:"check_runs"`
		}
		if json.Unmarshal(raw, &page) != nil || page.Runs == nil {
			return errors.New("github: invalid check runs response")
		}
		for _, r := range page.Runs {
			runs = append(runs, CheckRunState{
				ID: r.ID, StartedAt: r.StartedAt, Name: r.Name, Status: r.Status, Conclusion: r.Conclusion, App: r.App.Slug, AppID: r.App.ID,
				HTMLURL: r.HTMLURL, DetailsURL: r.DetailsURL, CheckSuiteID: r.Suite.ID,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}

// CIRuns joins Actions triggers to checks and returns the workflow runs from
// the same read. Publication reconciliation uses CheckRuns alone because its
// write token has no Actions permission.
func (c *Client) CIRuns(ctx context.Context, tok Token, repo, sha string) ([]CheckRunState, []WorkflowRun, error) {
	runs, err := c.CheckRuns(ctx, tok, repo, sha)
	if err != nil {
		return nil, nil, err
	}
	workflows, err := c.WorkflowRuns(ctx, tok, repo, sha)
	if err != nil {
		return nil, nil, err
	}
	events := make(map[int64]string)
	for _, r := range workflows {
		if r.SuiteID > 0 && (r.HeadSHA == "" || r.HeadSHA == sha) {
			events[r.SuiteID] = r.Event
		}
	}
	for i := range runs {
		runs[i].Event = events[runs[i].CheckSuiteID]
	}
	return runs, workflows, nil
}

type WorkflowRun struct {
	Name       string    `json:"name"`
	HeadSHA    string    `json:"head_sha"`
	HTMLURL    string    `json:"html_url"`
	Event      string    `json:"event"`
	SuiteID    int64     `json:"check_suite_id"`
	CreatedAt  time.Time `json:"created_at"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
}

func (c *Client) WorkflowRuns(ctx context.Context, tok Token, repo, sha string) ([]WorkflowRun, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	var runs []WorkflowRun
	var total int
	path := "/repos/" + repo + "/actions/runs?head_sha=" + url.QueryEscape(sha)
	err = c.syncPages(ctx, tok.Value, path, func(raw json.RawMessage) error {
		var page struct {
			Runs  []WorkflowRun `json:"workflow_runs"`
			Total int           `json:"total_count"`
		}
		if json.Unmarshal(raw, &page) != nil || page.Runs == nil {
			return errors.New("github: invalid workflow runs response")
		}
		total = max(total, page.Total)
		runs = append(runs, page.Runs...)
		return nil
	})
	if err == nil && len(runs) < total {
		return nil, errors.New("github: incomplete workflow runs response")
	}
	return runs, err
}

func (c *Client) CombinedStatus(ctx context.Context, tok Token, repo, sha string) ([]StatusState, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	var statuses []StatusState
	path := "/repos/" + repo + "/commits/" + url.PathEscape(sha) + "/status"
	err = c.syncPages(ctx, tok.Value, path, func(raw json.RawMessage) error {
		var page struct {
			Statuses []StatusState `json:"statuses"`
		}
		if json.Unmarshal(raw, &page) != nil || page.Statuses == nil {
			return errors.New("github: invalid combined status response")
		}
		statuses = append(statuses, page.Statuses...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return statuses, nil
}

func (c *Client) Compare(ctx context.Context, tok Token, repo, base, head string) (string, error) {
	status, _, err := c.CompareBase(ctx, tok, repo, base, head)
	return status, err
}

// CompareBase returns the relationship and the common ancestor reported by GitHub.
func (c *Client) CompareBase(ctx context.Context, tok Token, repo, base, head string) (string, string, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return "", "", err
	}
	path := "/repos/" + repo + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head)
	var response struct {
		Status    string               `json:"status"`
		MergeBase struct{ SHA string } `json:"merge_base_commit"`
	}
	if _, err := c.REST(ctx, tok.Value, http.MethodGet, path, nil, &response); err != nil {
		return "", "", err
	}
	switch response.Status {
	case "identical", "ahead", "behind", "diverged":
		return response.Status, response.MergeBase.SHA, nil
	default:
		return "", "", errors.New("github: invalid compare status")
	}
}
