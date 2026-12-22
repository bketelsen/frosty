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
	runs, err := c.checkRuns(ctx, tok, repo, sha, false)
	if err != nil {
		return nil, err
	}
	return runs, nil
}

func (c *Client) checkRuns(ctx context.Context, tok Token, repo, sha string, requireComplete bool) ([]CheckRunState, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	var runs []CheckRunState
	var total int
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
			Total json.RawMessage `json:"total_count"`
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
		if requireComplete {
			return recordEvidenceTotal(&total, page.Total)
		}
		return nil
	})
	if err == nil && requireComplete && len(runs) < total {
		err = errors.New("github: incomplete check runs response")
	}
	return runs, err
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
	joinWorkflowEvents(sha, runs, workflows)
	return runs, workflows, nil
}

// ReadyLabelRuns joins Actions events like CIRuns, but also returns partial
// evidence: a negative report can justify withdrawal when the full snapshot
// cannot be verified. Workflows are read even when their outcomes do not count,
// because their events determine which jobs count as PR CI.
func (c *Client) ReadyLabelRuns(ctx context.Context, tok Token, repo, sha string) ([]CheckRunState, []WorkflowRun, error) {
	runs, err := c.checkRuns(ctx, tok, repo, sha, true)
	workflows, workflowErr := c.workflowRuns(ctx, tok, repo, sha, true)
	joinWorkflowEvents(sha, runs, workflows)
	return runs, workflows, errors.Join(err, workflowErr)
}

func joinWorkflowEvents(sha string, runs []CheckRunState, workflows []WorkflowRun) {
	events := make(map[int64]string)
	for _, r := range workflows {
		if r.SuiteID > 0 && (r.HeadSHA == "" || r.HeadSHA == sha) {
			events[r.SuiteID] = r.Event
		}
	}
	for i := range runs {
		runs[i].Event = events[runs[i].CheckSuiteID]
	}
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
	return c.workflowRuns(ctx, tok, repo, sha, false)
}

func (c *Client) workflowRuns(ctx context.Context, tok Token, repo, sha string, keepPartial bool) ([]WorkflowRun, error) {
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
		err = errors.New("github: incomplete workflow runs response")
		if !keepPartial {
			return nil, err
		}
	}
	return runs, err
}

func (c *Client) CombinedStatus(ctx context.Context, tok Token, repo, sha string) ([]StatusState, error) {
	statuses, err := c.combinedStatus(ctx, tok, repo, sha, false)
	if err != nil {
		return nil, err
	}
	return statuses, nil
}

// ReadyLabelStatuses keeps partially read statuses for the same reason as
// ReadyLabelRuns. A truncated list still returns an error.
func (c *Client) ReadyLabelStatuses(ctx context.Context, tok Token, repo, sha string) ([]StatusState, error) {
	return c.combinedStatus(ctx, tok, repo, sha, true)
}

func (c *Client) combinedStatus(ctx context.Context, tok Token, repo, sha string, requireComplete bool) ([]StatusState, error) {
	repo, err := normalizeRepo(repo)
	if err != nil {
		return nil, err
	}
	var statuses []StatusState
	var total int
	path := "/repos/" + repo + "/commits/" + url.PathEscape(sha) + "/status"
	err = c.syncPages(ctx, tok.Value, path, func(raw json.RawMessage) error {
		var page struct {
			Statuses []StatusState   `json:"statuses"`
			Total    json.RawMessage `json:"total_count"`
		}
		if json.Unmarshal(raw, &page) != nil || page.Statuses == nil {
			return errors.New("github: invalid combined status response")
		}
		statuses = append(statuses, page.Statuses...)
		if requireComplete {
			return recordEvidenceTotal(&total, page.Total)
		}
		return nil
	})
	if err == nil && requireComplete && len(statuses) < total {
		err = errors.New("github: incomplete combined status response")
	}
	return statuses, err
}

// Only label evidence reads check totals for checks and statuses. Do not
// change what the existing approval and CI readers accept.
func recordEvidenceTotal(total *int, value json.RawMessage) error {
	if value != nil {
		var n int
		if err := json.Unmarshal(value, &n); err != nil || n < 0 {
			return errors.New("github: invalid evidence total")
		}
		*total = max(*total, n)
	}
	return nil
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
