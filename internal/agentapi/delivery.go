package agentapi

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/store"
)

func (a *API) WithLimits(defaults config.Limits) { a.defaults = defaults }

func (a *API) budget(ctx context.Context, n int) (int, error) {
	if n != 0 {
		return n, nil
	}
	limits, err := a.st.Limits(ctx, a.defaults)
	if limits.Budget == 0 {
		limits.Budget = 4
	}
	return limits.Budget, err
}

func (a *API) requiredTarget(ctx context.Context, repo string) (store.Target, error) {
	target, ok, err := a.st.Target(ctx, repo)
	if err == nil && !ok {
		err = fmt.Errorf("repository %s is not a saved target", repo)
	}
	return target, err
}

func (a *API) SaveDraft(ctx context.Context, d store.Draft) error {
	repo, err := ghread.ValidRepo(d.Repo)
	if err != nil {
		return err
	}
	target, err := a.requiredTarget(ctx, repo)
	if err != nil {
		return err
	}
	if d.BaseBranch == "" {
		d.BaseBranch = target.BaseBranch
	}
	if d.Check == "" {
		d.Check = target.Check
	}
	if d.Coder == "" {
		d.Coder = target.Coder
	}
	if d.Reviewer == "" {
		d.Reviewer = target.Reviewer
	}
	if d.Budget == 0 {
		d.Budget = target.Budget
	}
	d.Budget, err = a.budget(ctx, d.Budget)
	if err != nil {
		return err
	}
	if err = delivery.ValidateTitle(d.Title); err != nil {
		return err
	}
	if err = delivery.ValidateDraft(d); err != nil {
		return err
	}
	return a.st.SaveDraft(ctx, d)
}

func (a *API) DeleteDraft(ctx context.Context, name string) error { return a.st.DeleteDraft(ctx, name) }
func (a *API) Drafts(ctx context.Context) ([]store.Draft, error)  { return a.st.Drafts(ctx) }
func (a *API) SaveTarget(ctx context.Context, t store.Target) error {
	repo, err := ghread.ValidRepo(t.Repo)
	if err != nil {
		return err
	}
	installed, err := a.st.InstallationRepos(ctx)
	if err != nil {
		return err
	}
	for _, r := range installed {
		if r.FullName != repo {
			continue
		}
		if t.BaseBranch == "" {
			t.BaseBranch = r.DefaultBranch
		}
		t.Budget, err = a.budget(ctx, t.Budget)
		if err != nil {
			return err
		}
		if err = delivery.ValidateDraft(store.Draft{Name: "target", Spec: "defaults", Repo: repo, BaseBranch: t.BaseBranch, Check: t.Check, Coder: t.Coder, Reviewer: t.Reviewer, Budget: t.Budget}); err != nil {
			return err
		}
		return a.st.SaveTarget(ctx, t)
	}
	return errors.New("repository does not have an installed GitHub App")
}

func (a *API) Targets(ctx context.Context) ([]store.Target, error) { return a.st.Targets(ctx) }

type BatchPreview struct {
	ID     int64           `json:"id"`
	Digest string          `json:"digest"`
	Plans  []delivery.Plan `json:"plans,omitempty"`
	URL    string          `json:"url"`
	// Warnings name drafts in the batch whose specs name the same file.
	Warnings []string `json:"warnings,omitempty"`
}

// MaxBatchPerRepo caps one batch's tasks in a repository. A batch is planned
// on one base; a long queue in one repository starts its last tasks on an
// old base (ADR-0023).
const MaxBatchPerRepo = 6

// specPath matches a file path a spec names: at least one directory and an
// extension, such as internal/web/templates/memory.html.
var specPath = regexp.MustCompile(`[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+\.[A-Za-z0-9]+`)

// overlapWarnings lists pairs of drafts in the same repository whose specs
// name the same file, so they can be ordered or merged before approval.
func overlapWarnings(drafts []store.Draft) []string {
	var warnings []string
	for i, a := range drafts {
		paths := map[string]bool{}
		for _, p := range specPath.FindAllString(a.Spec, -1) {
			paths[p] = true
		}
		for _, b := range drafts[i+1:] {
			if !strings.EqualFold(a.Repo, b.Repo) {
				continue
			}
			var shared []string
			for _, p := range specPath.FindAllString(b.Spec, -1) {
				if paths[p] && !slices.Contains(shared, p) {
					shared = append(shared, p)
				}
			}
			if len(shared) > 0 {
				warnings = append(warnings, fmt.Sprintf("drafts %q and %q both name %s: put them in order or merge them", a.Name, b.Name, strings.Join(shared, ", ")))
			}
		}
	}
	return warnings
}

func (a *API) SubmitBatch(ctx context.Context, names []string) (BatchPreview, error) {
	if len(names) == 0 {
		return BatchPreview{}, errors.New("provide draft names in order")
	}
	drafts, err := a.Drafts(ctx)
	if err != nil {
		return BatchPreview{}, err
	}
	byName := map[string]store.Draft{}
	for _, d := range drafts {
		byName[d.Name] = d
	}
	perRepo := map[string]int{}
	var chosen []store.Draft
	for _, name := range names {
		if d, ok := byName[name]; ok {
			perRepo[strings.ToLower(d.Repo)]++
			chosen = append(chosen, d)
		}
	}
	for repo, n := range perRepo {
		if n > MaxBatchPerRepo {
			return BatchPreview{}, fmt.Errorf("a batch holds at most %d tasks per repository; %s has %d: split it, and put tasks that touch the same files in order", MaxBatchPerRepo, repo, n)
		}
	}
	var preview BatchPreview
	preview.Warnings = overlapWarnings(chosen)
	var tasks []store.Task
	for _, name := range names {
		d, ok := byName[name]
		if !ok {
			return BatchPreview{}, errors.New("missing or repeated draft name")
		}
		delete(byName, name)
		if _, err = a.requiredTarget(ctx, d.Repo); err != nil {
			return BatchPreview{}, err
		}
		if err = delivery.ValidateTitle(d.Title); err != nil {
			return BatchPreview{}, fmt.Errorf("draft %q: %w", name, err)
		}
		if err = delivery.ValidateDraft(d); err != nil {
			return BatchPreview{}, err
		}
		var branch struct{ Commit struct{ SHA string } }
		if a.gh == nil {
			return BatchPreview{}, errors.New("GitHub reader unavailable")
		}
		if _, err = a.gh.JSON(ctx, d.Repo, "/branches/"+url.PathEscape(d.BaseBranch), nil, &branch); err != nil {
			return BatchPreview{}, errors.New("could not resolve base branch")
		}
		p, err := delivery.BuildPlan(ctx, d, branch.Commit.SHA)
		if err != nil {
			return BatchPreview{}, err
		}
		body, err := digest.Canonical(p)
		if err != nil {
			return BatchPreview{}, err
		}
		hash, err := digest.Of(p)
		if err != nil {
			return BatchPreview{}, err
		}
		tasks = append(tasks, store.Task{Name: name, Title: p.Title, Repo: p.Repo, PlanJSON: string(body), PlanDigest: hash, Budget: p.Budget})
		preview.Plans = append(preview.Plans, p)
	}
	preview.Digest, err = delivery.BatchDigest(preview.Plans)
	if err != nil {
		return BatchPreview{}, err
	}
	b, err := a.st.CreateBatch(ctx, preview.Digest, tasks)
	if err != nil {
		return BatchPreview{}, err
	}
	preview.ID = b.ID
	preview.URL = fmt.Sprintf("/batches/%d", b.ID)
	return preview, nil
}

type WorkRef struct {
	TaskID  int64 `json:"task_id,omitempty"`
	BatchID int64 `json:"batch_id,omitempty"`
}

// WorkTask preserves the task fields in both work tools. Expose only the
// PR metadata callers need, keeping GitHub check text out of the result.
type WorkTask struct {
	store.Task
	PRURL   string `json:"pr_url,omitempty"`
	HeadSHA string `json:"head_sha,omitempty"`
	CIState string `json:"ci_state,omitempty"`
}

func workTask(t store.Task, pr store.PR) WorkTask {
	return WorkTask{Task: t, PRURL: pr.URL, HeadSHA: pr.HeadSHA, CIState: pr.CIState}
}

// WorkSummary is the compact row list_work returns. It leaves out the plan,
// spec, review summaries and feedback; get_work has the full record. HeadSHA
// is not encoded; callers use it to label the error text's source.
type WorkSummary struct {
	ID           int64      `json:"id"`
	BatchID      int64      `json:"batch_id"`
	Position     int        `json:"position"`
	Name         string     `json:"name"`
	Title        string     `json:"title"`
	Repo         string     `json:"repo"`
	Status       string     `json:"status"`
	Step         string     `json:"step"`
	Round        int        `json:"round"`
	AttemptsUsed int        `json:"attempts_used"`
	Budget       int        `json:"budget"`
	Granted      int        `json:"granted,omitempty"`
	PRNumber     int        `json:"pr_number,omitempty"`
	PRURL        string     `json:"pr_url,omitempty"`
	CIState      string     `json:"ci_state,omitempty"`
	Error        string     `json:"error"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	StartedAt    *time.Time `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at"`
	HeadSHA      string     `json:"-"`
}

type Work struct {
	Task      WorkTask         `json:"task"`
	Steps     []store.Step     `json:"steps"`
	Questions []store.Question `json:"questions,omitempty"`
}

func (a *API) ListWork(ctx context.Context, status string) ([]WorkSummary, error) {
	var filters []string
	if strings.TrimSpace(status) != "" {
		filters = append(filters, status)
	}
	tasks, err := a.st.TasksByStatus(ctx, filters...)
	if err != nil {
		return nil, err
	}
	prs, err := a.st.PRs(ctx)
	if err != nil {
		return nil, err
	}
	byTask := make(map[int64]store.PR, len(prs))
	for _, pr := range prs {
		byTask[pr.TaskID] = pr.PR
	}
	out := make([]WorkSummary, len(tasks))
	for i, t := range tasks {
		pr := byTask[t.ID]
		out[i] = WorkSummary{
			ID: t.ID, BatchID: t.BatchID, Position: t.Position, Name: t.Name, Title: t.Title, Repo: t.Repo,
			Status: t.Status, Step: t.Step, Round: t.Round, AttemptsUsed: t.AttemptsUsed, Budget: t.Budget, Granted: t.Granted,
			PRNumber: pr.Number, PRURL: pr.URL, CIState: pr.CIState, Error: t.Error,
			CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, StartedAt: t.StartedAt, FinishedAt: t.FinishedAt,
			HeadSHA: pr.HeadSHA,
		}
	}
	return out, nil
}

func (a *API) GetWork(ctx context.Context, id int64) (Work, error) {
	t, err := a.st.Task(ctx, id)
	if err != nil {
		return Work{}, err
	}
	pr, _, err := a.st.PRByTask(ctx, id)
	if err != nil {
		return Work{}, err
	}
	steps, err := a.st.Steps(ctx, id)
	if err != nil {
		return Work{}, err
	}
	questions, err := a.st.Questions(ctx, id)
	return Work{Task: workTask(t, pr), Steps: steps, Questions: questions}, err
}

func (a *API) Withdraw(ctx context.Context, ref WorkRef) error {
	switch {
	case ref.TaskID > 0 && ref.BatchID == 0:
		return a.explainRefusal(ctx, ref.TaskID, "withdrawn", a.st.WithdrawTask(ctx, ref.TaskID))
	case ref.BatchID > 0 && ref.TaskID == 0:
		b, _, err := a.st.Batch(ctx, ref.BatchID)
		if err != nil {
			return err
		}
		return a.st.DecideBatch(ctx, b.ID, b.Digest, "withdrawn", "agent")
	default:
		return errors.New("provide either task_id or batch_id")
	}
}

func (a *API) Retry(ctx context.Context, id int64) error {
	return a.explainRefusal(ctx, id, "retried", a.st.RetryTask(ctx, id))
}

// explainRefusal turns the store's not found for an existing task into a
// message that names the task and its status. A missing task stays not found.
func (a *API) explainRefusal(ctx context.Context, id int64, verb string, err error) error {
	updating := errors.Is(err, store.ErrUpdatingPR)
	if !updating && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	t, terr := a.st.Task(ctx, id)
	if terr != nil {
		return terr
	}
	if updating {
		return fmt.Errorf("task %d can't be %s while it is %s: %w", id, verb, t.Status, err)
	}
	return fmt.Errorf("task %d can't be %s while it is %s", id, verb, t.Status)
}

// ReviewSummary is a listing row for an advisory review. Findings stay in
// get_pr_review.
type ReviewSummary struct {
	ID      int64  `json:"id"`
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Status  string `json:"status"`
	Verdict string `json:"verdict,omitempty"`
	HeadSHA string `json:"head_sha"`
	Title   string `json:"title"`
	Focus   string `json:"focus,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// ListPRReviews returns queued, running and finished reviews, newest first,
// optionally for one repository.
func (a *API) ListPRReviews(ctx context.Context, repo string) ([]ReviewSummary, error) {
	all, err := a.st.PRReviews(ctx)
	if err != nil {
		return nil, err
	}
	out := []ReviewSummary{}
	for _, r := range all {
		if repo == "" || r.Repo == repo {
			out = append(out, ReviewSummary{ID: r.ID, Repo: r.Repo, Number: r.Number, Status: r.Status, Verdict: r.Verdict, HeadSHA: r.HeadSHA, Title: r.Title, Focus: r.Focus, Summary: r.Summary})
		}
	}
	return out, nil
}

// RerunInfo is a CI rerun request and its status.
type RerunInfo struct {
	ID          int64  `json:"id"`
	Repo        string `json:"repo"`
	RunID       int64  `json:"run_id"`
	Attempt     int    `json:"attempt"`
	Workflow    string `json:"workflow,omitempty"`
	Event       string `json:"event,omitempty"`
	HeadSHA     string `json:"head_sha"`
	RequestedBy string `json:"requested_by"`
	Reason      string `json:"reason,omitempty"`
	Status      string `json:"status"`
}

func rerunInfo(r store.Rerun) RerunInfo {
	return RerunInfo{ID: r.ID, Repo: r.Repo, RunID: r.RunID, Attempt: r.Attempt, Workflow: r.Workflow, Event: r.Event, HeadSHA: r.HeadSHA, RequestedBy: r.RequestedBy, Reason: r.Reason, Status: r.Status}
}

// ListReruns returns rerun requests, newest first, optionally for one repository.
func (a *API) ListReruns(ctx context.Context, repo string) ([]RerunInfo, error) {
	all, err := a.st.Reruns(ctx)
	if err != nil {
		return nil, err
	}
	out := []RerunInfo{}
	for _, r := range all {
		if repo == "" || r.Repo == repo {
			out = append(out, rerunInfo(r))
		}
	}
	return out, nil
}

// Prioritize moves a queued task to the front of the queue (ADR-0023).
func (a *API) Prioritize(ctx context.Context, id int64) error { return a.st.PrioritizeTask(ctx, id) }

func (a *API) RequestRerun(ctx context.Context, repo string, id int64, reason string) (int64, error) {
	return delivery.RequestRerun(ctx, a.st, a.gh, repo, id, reason, "agent")
}
