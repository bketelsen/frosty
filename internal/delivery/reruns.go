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
	Name, Event        string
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
	row, err := st.RequestRerun(ctx, store.Rerun{
		Repo: repo, RunID: id, Attempt: run.Attempt, HeadSHA: run.HeadSHA, RequestedBy: by, Reason: reason,
		Workflow: redact.Scrub(run.Name), Event: redact.Scrub(run.Event),
	})
	if err != nil {
		return 0, errors.New("run already requested or outside watched repositories and tracked PR heads")
	}
	return row, nil
}

var (
	ErrRerunIneligible = errors.New("no longer eligible")
	ErrRunChanged      = errors.New("run changed")
	ErrRerunUnknown    = errors.New("rerun outcome unknown")
)

// ExecuteRerun runs only after the dashboard verifies a bound assertion.
// Win the request once. After unknown, even a lost reply is never retried.
func ExecuteRerun(ctx context.Context, st *store.Store, gh *github.Client, r store.Rerun) error {
	app, installation, err := gh.FreshInstallationForRepo(ctx, r.Repo)
	if err != nil && !errors.Is(err, github.ErrNotInstalled) {
		return errors.New("cannot check rerun permission")
	}
	eligible, err := st.ClaimRerun(ctx, r.ID, app != nil)
	if err != nil {
		return err
	}
	if !eligible {
		return ErrRerunIneligible
	}
	persist := context.WithoutCancel(ctx)
	revert := func(cause error) error {
		return errors.Join(cause, st.TransitionRerun(persist, r.ID, "approved", "requested"))
	}
	if app == nil {
		return revert(errors.New("cannot obtain rerun permission"))
	}
	_, name, _ := strings.Cut(r.Repo, "/")
	tok, err := gh.InstallationToken(ctx, app, installation, []string{name}, github.Permissions{"actions": "write"})
	if err != nil {
		return revert(errors.New("cannot obtain rerun permission"))
	}
	path := fmt.Sprintf("/repos/%s/actions/runs/%d", r.Repo, r.RunID)
	var live workflowRun
	if _, err = gh.REST(ctx, tok.Value, http.MethodGet, path, nil, &live); err != nil {
		return revert(errors.New("cannot recheck workflow run"))
	}
	if !live.failed(r.RunID) || live.HeadSHA != r.HeadSHA || live.Attempt != r.Attempt {
		if err = st.TransitionRerun(persist, r.ID, "approved", "refused"); err != nil {
			return err
		}
		return ErrRunChanged
	}
	if err = st.TransitionRerun(persist, r.ID, "approved", "unknown"); err != nil {
		return revert(err)
	}
	if err = gh.RerunFailedJobs(ctx, tok, r.Repo, r.RunID); err != nil {
		return ErrRerunUnknown
	}
	return st.TransitionRerun(persist, r.ID, "unknown", "done")
}
