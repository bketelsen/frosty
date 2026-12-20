package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/redact"
)

func prTools(s *mcp.Server, a *agentapi.API) {
	add(s, "request_pr_review", "Queue a private advisory review of a pull request. No GitHub writes.", func(ctx context.Context, in struct {
		Repo   string `json:"repo"`
		Number int    `json:"number"`
		Focus  string `json:"focus,omitempty"`
	}) (string, error) {
		id, err := a.RequestPRReview(ctx, in.Repo, in.Number, in.Focus)
		return jsonResult(1)(map[string]int64{"id": id}, err)
	})
	add(s, "cancel_pr_review", "Stop a queued or running advisory review.", func(ctx context.Context, in struct {
		ID int64 `json:"id"`
	}) (string, error) {
		return "Stop requested", a.CancelPRReview(ctx, in.ID)
	})
	add(s, "get_pr_review", "Read a private advisory review and its findings.", func(ctx context.Context, in struct {
		paging
		ID int64 `json:"id"`
	}) (string, error) {
		r, err := a.GetPRReview(ctx, in.ID)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(r)
		if err != nil {
			return "", err
		}
		return untrustedJSONPage(fmt.Sprintf("github:%s/pulls/%d", r.Repo, r.Number), b, in.Page)
	})
	add(s, "list_pr_reviews", "List advisory PR reviews, queued and finished, newest first, optionally for one repository.", func(ctx context.Context, in struct {
		paging
		Repo string `json:"repo,omitempty"`
	}) (string, error) {
		rs, err := a.ListPRReviews(ctx, in.Repo)
		if err != nil {
			return "", err
		}
		return untrustedListPage(rs, func(r agentapi.ReviewSummary) string {
			return fmt.Sprintf("github:%s/pulls/%d", r.Repo, r.Number)
		}, in.Page)
	})
	add(s, "list_reruns", "List CI rerun requests with their status, newest first, optionally for one repository. The owner decides each request.", func(ctx context.Context, in struct {
		paging
		Repo string `json:"repo,omitempty"`
	}) (string, error) {
		rs, err := a.ListReruns(ctx, in.Repo)
		if err != nil {
			return "", err
		}
		return untrustedListPage(rs, func(r agentapi.RerunInfo) string {
			return fmt.Sprintf("github:%s/actions/runs/%d", r.Repo, r.RunID)
		}, in.Page)
	})
	add(s, "list_prs", "List tracked Frosty PRs with head, state, CI, owner review and URL.", func(ctx context.Context, in paging) (string, error) {
		prs, err := a.ListPRs(ctx)
		if err != nil {
			return "", err
		}
		return prPage(prs, in.Page)
	})
	add(s, "get_pr", "Read a tracked PR and its changed file names and counts, without patches.", func(ctx context.Context, in struct {
		paging
		Repo   string `json:"repo"`
		Number int    `json:"number"`
	}) (string, error) {
		pr, err := a.GetPR(ctx, in.Repo, in.Number)
		if err != nil {
			return "", err
		}
		return prPage([]agentapi.PR{pr}, in.Page)
	})
}

// Page inside each wrapper so no fragment loses its source or trust label.
func prPage(prs []agentapi.PR, page int) (string, error) {
	return untrustedListPage(prs, func(pr agentapi.PR) string {
		return fmt.Sprintf("github:%s/pulls/%d", pr.Repo, pr.Number)
	}, page)
}

func untrustedListPage[T any](prs []T, source func(T) string, page int) (string, error) {
	if len(prs) == 0 {
		return "[]", nil
	}
	page = max(1, page)
	var out strings.Builder
	current := 1
	for _, pr := range prs {
		b, err := json.Marshal(pr)
		if err != nil {
			return "", err
		}
		raw := redact.Untrusted(source(pr), string(b))
		for part := 1; ; part++ {
			text, more, err := evidencePage(raw, part, nil)
			if err != nil {
				return "", err
			}
			if out.Len()+len(text) > 59000 && out.Len() > 0 {
				if current == page {
					return out.String() + nextPage(page), nil
				}
				current++
				out.Reset()
			}
			out.WriteString(text)
			out.WriteByte('\n')
			if !more {
				break
			}
		}
	}
	if current != page {
		return "", nil
	}
	return out.String(), nil
}
