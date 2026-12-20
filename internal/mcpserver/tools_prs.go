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
		raw := redact.Untrusted(fmt.Sprintf("github:%s/pulls/%d", pr.Repo, pr.Number), string(b))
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
