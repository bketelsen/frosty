package webhook

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

type Notice struct {
	AppID          int64  `json:"app_id"`
	Event          string `json:"event"`
	Action         string `json:"action,omitempty"`
	DeliveryID     string `json:"delivery_id"`
	InstallationID int64  `json:"installation_id,omitempty"`
	Repo           string `json:"repo,omitempty"`
	Number         int    `json:"number,omitempty"`
	Ref            string `json:"ref,omitempty"`
	HeadSHA        string `json:"head_sha,omitempty"`
}

func ParseNotice(appID int64, event, deliveryID string, body []byte) (Notice, error) {
	type headSHA struct {
		SHA string `json:"head_sha"`
	}
	var payload *struct {
		Action string `json:"action"`
		Number int    `json:"number"`
		Ref    string `json:"ref"`
		After  string `json:"after"`
		SHA    string `json:"sha"`
		Repo   struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
		PullRequest struct {
			Number int `json:"number"`
			Head   struct {
				SHA string `json:"sha"`
			} `json:"head"`
		} `json:"pull_request"`
		Issue struct {
			Number int `json:"number"`
		} `json:"issue"`
		CheckRun    headSHA `json:"check_run"`
		CheckSuite  headSHA `json:"check_suite"`
		WorkflowRun headSHA `json:"workflow_run"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return Notice{}, errors.New("invalid webhook payload")
	}
	n := Notice{
		AppID: appID, Event: event, DeliveryID: deliveryID, Action: payload.Action,
		InstallationID: payload.Installation.ID, Repo: strings.ToLower(payload.Repo.FullName),
	}
	switch event {
	case "pull_request", "pull_request_review":
		n.Number = payload.Number
		if n.Number == 0 {
			n.Number = payload.PullRequest.Number
		}
		n.HeadSHA = payload.PullRequest.Head.SHA
	case "push":
		n.Ref, n.HeadSHA = payload.Ref, payload.After
	case "check_run":
		n.HeadSHA = payload.CheckRun.SHA
	case "check_suite":
		n.HeadSHA = payload.CheckSuite.SHA
	case "workflow_run":
		n.HeadSHA = payload.WorkflowRun.SHA
	case "issues":
		n.Number = payload.Issue.Number
	case "status":
		n.HeadSHA = payload.SHA
	}
	return n, nil
}

var (
	repoPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9_.-]{1,100}$`)
	deliveryPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

func (n Notice) Validate() error {
	switch n.Event {
	case "pull_request", "pull_request_review", "check_run", "check_suite", "status",
		"workflow_run", "push", "issues", "installation", "installation_repositories", "ping":
	default:
		return errors.New("unsupported webhook event")
	}
	if n.AppID <= 0 || n.InstallationID < 0 || n.Number < 0 {
		return errors.New("invalid webhook app, installation, or item number")
	}
	if n.Repo != "" && !repoPattern.MatchString(n.Repo) {
		return errors.New("invalid webhook repository")
	}
	if !deliveryPattern.MatchString(n.DeliveryID) {
		return errors.New("invalid webhook delivery ID")
	}
	return nil
}
