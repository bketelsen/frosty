package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
)

type CheckRunState struct {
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
				Name       string `json:"name"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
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
				Name: r.Name, Status: r.Status, Conclusion: r.Conclusion, App: r.App.Slug, AppID: r.App.ID,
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

// CIRuns joins Actions triggers to checks. Publication reconciliation uses
// CheckRuns alone because its write token has no Actions permission.
func (c *Client) CIRuns(ctx context.Context, tok Token, repo, sha string) ([]CheckRunState, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	runs, err := c.CheckRuns(ctx, tok, repo, sha)
	if err != nil {
		return nil, err
	}
	events := make(map[int64]string)
	path := "/repos/" + repo + "/actions/runs?head_sha=" + url.QueryEscape(sha)
	err = c.syncPages(ctx, tok.Value, path, func(raw json.RawMessage) error {
		var page struct {
			Runs []struct {
				Event   string `json:"event"`
				SuiteID int64  `json:"check_suite_id"`
			} `json:"workflow_runs"`
		}
		if json.Unmarshal(raw, &page) != nil || page.Runs == nil {
			return errors.New("github: invalid workflow runs response")
		}
		for _, r := range page.Runs {
			if r.SuiteID > 0 {
				events[r.SuiteID] = r.Event
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range runs {
		runs[i].Event = events[runs[i].CheckSuiteID]
	}
	return runs, nil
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
	repo, err := normalizeRepo(repo)
	if err != nil {
		return "", err
	}
	path := "/repos/" + repo + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head)
	var response struct {
		Status string `json:"status"`
	}
	if _, err := c.REST(ctx, tok.Value, http.MethodGet, path, nil, &response); err != nil {
		return "", err
	}
	switch response.Status {
	case "identical", "ahead", "behind", "diverged":
		return response.Status, nil
	default:
		return "", errors.New("github: invalid compare status")
	}
}
