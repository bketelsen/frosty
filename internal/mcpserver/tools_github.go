package mcpserver

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
)

type repository struct {
	paging
	Repo string `json:"repo" jsonschema:"GitHub owner/repo"`
	// An unusually large GitHub response may itself need several text pages.
	GitHubPage int `json:"github_page,omitempty" jsonschema:"Keep this GitHub page fixed when continuing a large response"`
}

type runsInput struct {
	repository
	RunID  int64  `json:"run_id,omitempty" jsonschema:"Specific workflow run ID"`
	Branch string `json:"branch,omitempty" jsonschema:"Branch filter"`
	SHA    string `json:"sha,omitempty" jsonschema:"Head commit filter"`
}

type jobsInput struct {
	repository
	RunID   int64 `json:"run_id" jsonschema:"Workflow run ID"`
	Attempt int   `json:"attempt,omitempty" jsonschema:"Attempt number, default latest"`
}

type logInput struct {
	paging
	Repo   string `json:"repo" jsonschema:"GitHub owner/repo"`
	JobID  int64  `json:"job_id" jsonschema:"Actions job ID"`
	Mode   string `json:"mode,omitempty" jsonschema:"failures (default) or full"`
	Search string `json:"search,omitempty" jsonschema:"Literal case-insensitive search with context, overrides mode"`
}

type issueInput struct {
	repository
	Number int `json:"number,omitempty" jsonschema:"Issue or PR number, omit to list open issues and PRs"`
}

type pullInput struct {
	repository
	Number int `json:"number" jsonschema:"Issue or PR number"`
}

type discussionInput struct {
	pullInput
	Kind string `json:"kind,omitempty" jsonschema:"comments (default), reviews or inline"`
}

type fileInput struct {
	repository
	Path string `json:"path" jsonschema:"Repository-relative text file path"`
	Ref  string `json:"ref" jsonschema:"Branch, tag or commit"`
}

type compareInput struct {
	repository
	Base string `json:"base" jsonschema:"Base revision"`
	Head string `json:"head" jsonschema:"Head revision"`
}

func (r repository) read(ctx context.Context, a *agentapi.API, path string, q url.Values, list bool) (string, error) {
	upstream, part := 1, max(1, r.Page)
	if list {
		if r.GitHubPage > 0 {
			upstream = r.GitHubPage
		} else {
			upstream, part = part, 1
		}
		if upstream > 1 {
			q.Set("page", strconv.Itoa(upstream))
		}
	}
	wrapped, next, err := a.Evidence(ctx, r.Repo, path, q)
	if err != nil {
		return "", err
	}
	result, more, err := evidencePage(wrapped, part, nil)
	if err != nil {
		return "", err
	}
	switch {
	case more && list:
		result += "\nFor more, call again with github_page=" + strconv.Itoa(upstream) + " and page=" + strconv.Itoa(part+1) + "."
	case more:
		result += nextPage(part)
	case next && list:
		result += "\nFor more, omit github_page and use page=" + strconv.Itoa(upstream+1) + "."
	}
	return result, nil
}

func githubTools(s *mcp.Server, a *agentapi.API) {
	add(s, "gh_runs", "Read a workflow run or list runs.", func(ctx context.Context, in runsInput) (string, error) {
		path := "/actions/runs"
		q := url.Values{}
		if in.RunID != 0 {
			path += "/" + strconv.FormatInt(in.RunID, 10)
		} else {
			if in.Branch != "" {
				q.Set("branch", in.Branch)
			}
			if in.SHA != "" {
				q.Set("head_sha", in.SHA)
			}
		}
		return in.read(ctx, a, path, q, in.RunID == 0)
	})
	add(s, "gh_jobs", "List jobs for a workflow run attempt.", func(ctx context.Context, in jobsInput) (string, error) {
		path := "/actions/runs/" + strconv.FormatInt(in.RunID, 10)
		if in.Attempt != 0 {
			path += "/attempts/" + strconv.Itoa(in.Attempt)
		}
		return in.read(ctx, a, path+"/jobs", url.Values{}, true)
	})
	add(s, "gh_job_log", "Inspect failures, search, or page through a scrubbed job log.", func(ctx context.Context, in logInput) (string, error) {
		var filter func(string) string
		if in.Search != "" || in.Mode == "failures" || in.Mode == "" {
			filter = func(log string) string { return contextLines(log, in.Search) }
		} else if in.Mode != "full" {
			return "", errors.New("mode: expected failures or full")
		}
		wrapped, err := a.EvidenceText(ctx, in.Repo, "/actions/jobs/"+strconv.FormatInt(in.JobID, 10)+"/logs")
		if err != nil {
			return "", err
		}
		text, more, err := evidencePage(wrapped, in.Page, filter)
		if more {
			text += nextPage(max(1, in.Page))
		}
		return text, err
	})
	add(s, "gh_issue", "Get one issue or PR, or recently updated open ones.", func(ctx context.Context, in issueInput) (string, error) {
		if in.Number != 0 {
			return in.read(ctx, a, "/issues/"+strconv.Itoa(in.Number), nil, false)
		}
		return in.read(ctx, a, "/issues", url.Values{"state": {"open"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {"30"}}, true)
	})
	add(s, "gh_discussion", "Read issue comments, PR reviews or inline comments.", func(ctx context.Context, in discussionInput) (string, error) {
		n := strconv.Itoa(in.Number)
		var path string
		switch in.Kind {
		case "", "comments":
			path = "/issues/" + n + "/comments"
		case "reviews":
			path = "/pulls/" + n + "/reviews"
		case "inline":
			path = "/pulls/" + n + "/comments"
		default:
			return "", errors.New("kind: expected comments, reviews or inline")
		}
		return in.read(ctx, a, path, url.Values{}, true)
	})
	add(s, "gh_pr_files", "List files changed by a pull request.", func(ctx context.Context, in pullInput) (string, error) {
		return in.read(ctx, a, "/pulls/"+strconv.Itoa(in.Number)+"/files", url.Values{}, true)
	})
	add(s, "gh_file", "Read a UTF-8 text file at a revision.", func(ctx context.Context, in fileInput) (string, error) {
		segments := strings.Split(in.Path, "/")
		for i, v := range segments {
			if v == "" || v == "." || v == ".." {
				return "", errors.New("path: expected repository-relative file")
			}
			segments[i] = url.PathEscape(v)
		}
		if in.Ref == "" {
			return "", errors.New("ref: required")
		}
		return in.read(ctx, a, "/contents/"+strings.Join(segments, "/"), url.Values{"ref": {in.Ref}}, false)
	})
	add(s, "gh_compare", "Compare two revisions.", func(ctx context.Context, in compareInput) (string, error) {
		return in.read(ctx, a, "/compare/"+url.PathEscape(in.Base)+"..."+url.PathEscape(in.Head), url.Values{}, true)
	})
}

var failureLine = regexp.MustCompile(`(?i)##\[error\]|\berror\b|\bfailed\b|\bfailure\b|\bpanic\b`)

func contextLines(log, search string) string {
	lines := strings.Split(log, "\n")
	search = strings.ToLower(search)
	var out []string
	end := 0
	for i, line := range lines {
		if search != "" {
			if !strings.Contains(strings.ToLower(line), search) {
				continue
			}
		} else if !failureLine.MatchString(line) {
			continue
		}
		start := max(end, i-3)
		end = min(len(lines), i+4)
		out = append(out, lines[start:end]...)
		if search == "" && len(out) >= 400 {
			return strings.Join(out[:400], "\n")
		}
	}
	return strings.Join(out, "\n")
}
