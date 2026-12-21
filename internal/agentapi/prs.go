package agentapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/store"
)

func (a *API) WithGitHubLogin(login string) { a.githubLogin = login }

// Keep this projection separate from GitHub's raw review and file responses.
// Neither model text, review bodies nor patches are part of these tools.
type PR struct {
	Repo      string       `json:"repo"`
	Number    int          `json:"number"`
	TaskID    int64        `json:"task_id"`
	State     string       `json:"state"`
	HeadSHA   string       `json:"head_sha"`
	CIState   string       `json:"ci_state"`
	Review    string       `json:"owner_review"`
	URL       string       `json:"url"`
	Files     []FileCounts `json:"files,omitempty"`
	Truncated bool         `json:"truncated,omitempty"`
}
type FileCounts struct {
	Filename  string `json:"filename"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

// storedPR is the projection of a stored PR, with no GitHub reads.
func storedPR(p store.PR) PR {
	return PR{Repo: p.Repo, Number: p.Number, TaskID: p.TaskID, State: p.State, HeadSHA: p.HeadSHA, CIState: p.CIState, Review: "unknown", URL: p.URL}
}

func (a *API) prSummary(ctx context.Context, p store.PR) PR {
	result := storedPR(p)
	if a.gh == nil || a.githubLogin == "" {
		return result
	}
	state := "none"
	for page := 1; page <= 100; page++ {
		var reviews []struct {
			User     struct{ Login string }
			State    string
			CommitID string `json:"commit_id"`
		}
		next, err := a.gh.JSON(ctx, p.Repo, fmt.Sprintf("/pulls/%d/reviews", p.Number), url.Values{"page": {strconv.Itoa(page)}, "per_page": {"100"}}, &reviews)
		if err != nil {
			return result
		}
		for _, r := range reviews {
			if strings.EqualFold(r.User.Login, a.githubLogin) {
				state = "none"
				if r.CommitID == p.HeadSHA {
					state = r.State
				}
			}
		}
		if !next {
			result.Review = state
			break
		}
	}
	return result
}

func (a *API) ListPRs(ctx context.Context) ([]PR, error) {
	prs, err := a.st.PRs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PR, 0, len(prs))
	for _, p := range prs {
		if p.State == "merged" || p.State == "closed" {
			out = append(out, storedPR(p.PR))
			continue
		}
		out = append(out, a.prSummary(ctx, p.PR))
	}
	return out, nil
}

func (a *API) GetPR(ctx context.Context, repo string, n int) (PR, error) {
	repo, err := ghread.ValidRepo(repo)
	if err != nil {
		return PR{}, err
	}
	p, ok, err := a.st.PRByNumber(ctx, repo, n)
	if err != nil || !ok {
		return PR{}, errors.New("unknown Frosty pull request")
	}
	result := a.prSummary(ctx, p)
	if a.gh == nil {
		return result, nil
	}
	for page := 1; page <= 3; page++ {
		var files []FileCounts
		next, err := a.gh.JSON(ctx, p.Repo, fmt.Sprintf("/pulls/%d/files", n), url.Values{"page": {strconv.Itoa(page)}, "per_page": {"100"}}, &files)
		if err != nil {
			return PR{}, githubError(err)
		}
		result.Files = append(result.Files, files...)
		result.Truncated = next
		if !next {
			break
		}
	}
	return result, nil
}

func (a *API) RequestPRReview(ctx context.Context, repo string, n int, focus string) (int64, error) {
	return delivery.RequestPRReview(ctx, a.st, a.gh, repo, n, focus)
}
func (a *API) GetPRReview(ctx context.Context, id int64) (store.PRReview, error) {
	return a.st.PRReview(ctx, id)
}

func (a *API) CancelPRReview(ctx context.Context, id int64) error {
	if err := a.st.CancelPRReview(ctx, id); err != nil {
		return errors.New("review is not queued or running")
	}
	return nil
}
