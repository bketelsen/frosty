package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

type workflowRun struct {
	ID                 int64
	HeadSHA            string `json:"head_sha"`
	Attempt            int    `json:"run_attempt"`
	Status, Conclusion string
}

var gitSHA = regexp.MustCompile("^[0-9a-f]{40}$")

func (r workflowRun) failed(id int64) bool {
	return r.ID == id && r.Attempt > 0 && gitSHA.MatchString(r.HeadSHA) && r.Status == "completed" && r.Conclusion == "failure"
}

func RequestRerun(ctx context.Context, st *store.Store, gh ghread.Reader, repo string, id int64, reason, by string) (int64, error) {
	repo, err := ghread.ValidRepo(repo)
	if err != nil || id < 1 || strings.TrimSpace(reason) == "" || redact.Scrub(reason) != reason {
		return 0, errors.New("provide repository, run ID and reason without credentials")
	}
	var run workflowRun
	if gh == nil {
		return 0, errors.New("GitHub unavailable")
	}
	if _, err = gh.JSON(ctx, repo, fmt.Sprintf("/actions/runs/%d", id), nil, &run); err != nil || !run.failed(id) {
		return 0, errors.New("expected a completed failed workflow run")
	}
	row, err := st.RequestRerun(ctx, store.Rerun{Repo: repo, RunID: id, Attempt: run.Attempt, HeadSHA: run.HeadSHA, RequestedBy: by, Reason: reason})
	if err != nil {
		return 0, errors.New("run already requested or outside watched repositories and tracked PR heads")
	}
	return row, nil
}

var (
	ErrRunChanged   = errors.New("run changed")
	ErrRerunUnknown = errors.New("rerun outcome unknown")
)

// ExecuteRerun runs only after the dashboard verifies a bound assertion.
// Win the request once. After unknown, even a lost reply is never retried.
func ExecuteRerun(ctx context.Context, st *store.Store, gh *github.Client, r store.Rerun) error {
	tok, err := gh.RepoToken(ctx, r.Repo, github.Permissions{"actions": "write"})
	if err != nil {
		return errors.New("cannot obtain rerun permission")
	}
	if err = st.TransitionRerun(ctx, r.ID, "requested", "approved"); err != nil {
		return err
	}
	path := fmt.Sprintf("/repos/%s/actions/runs/%d", r.Repo, r.RunID)
	var live workflowRun
	if _, err = gh.REST(ctx, tok.Value, http.MethodGet, path, nil, &live); err != nil {
		if err = st.TransitionRerun(context.WithoutCancel(ctx), r.ID, "approved", "requested"); err != nil {
			return err
		}
		return errors.New("cannot recheck workflow run")
	}
	if !live.failed(r.RunID) || live.HeadSHA != r.HeadSHA || live.Attempt != r.Attempt {
		if err = st.TransitionRerun(context.WithoutCancel(ctx), r.ID, "approved", "refused"); err != nil {
			return err
		}
		return ErrRunChanged
	}
	if err = st.TransitionRerun(ctx, r.ID, "approved", "unknown"); err != nil {
		return err
	}
	if err = gh.RerunFailedJobs(ctx, tok, r.Repo, r.RunID); err != nil {
		return ErrRerunUnknown
	}
	return st.TransitionRerun(context.WithoutCancel(ctx), r.ID, "unknown", "done")
}
