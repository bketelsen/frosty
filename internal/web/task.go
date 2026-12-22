package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/starfederation/datastar-go/datastar"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type taskPage struct {
	pageLayout
	Task  store.Task
	Plan  delivery.Plan
	Steps []store.Step
	// StepFields holds labelled receipt fields by step ID.
	StepFields map[int64]*stepFields
	PR         *store.PRDetails
	// RefreshNote is the last PR refresh failure, empty once the task is
	// finished.
	RefreshNote string
	// Why is set when the task has stopped; see whyStopped.
	Why *whyStopped
	// ActiveRun reports a running Stageflow run that Stop can cancel.
	ActiveRun bool
}

func (taskPage) Title() string { return "Task" }

// readTask loads everything the task page shows. The error wraps
// store.ErrNotFound when the task does not exist.
func (s *Server) readTask(ctx context.Context, id int64) (taskPage, error) {
	task, err := s.st.Task(ctx, id)
	if err != nil {
		return taskPage{}, err
	}
	owner, _ := tsauth.FromContext(ctx)
	p := taskPage{pageLayout: pageLayout{Identity: owner, GitHubConfigured: s.github != nil}, Task: task}
	if err = json.Unmarshal([]byte(task.PlanJSON), &p.Plan); err != nil {
		return p, errInvalidPlan
	}
	if p.Steps, err = s.st.Steps(ctx, id); err != nil {
		return p, fmt.Errorf("load steps: %w", err)
	}
	switch task.Status {
	case "merged", "closed", "withdrawn", "denied":
	default:
		p.RefreshNote = task.RefreshError
	}
	p.Why = stoppedReason(task, p.Steps)
	p.StepFields = map[int64]*stepFields{}
	for _, step := range p.Steps {
		if f := stepReceipt(step); f != nil {
			p.StepFields[step.ID] = f
		}
	}
	for _, step := range p.Steps {
		if step.FinishedAt == nil {
			p.ActiveRun = step.Status == "running" && step.RunID != ""
		}
	}
	pr, ok, err := s.st.PRDetailsByTask(ctx, id)
	if err != nil {
		return p, fmt.Errorf("load PR: %w", err)
	}
	if ok {
		p.PR = &pr
	}
	return p, nil
}

var errInvalidPlan = errors.New("invalid plan")

func (p taskPage) DocTitle() string {
	name := p.Task.Title
	if name == "" {
		name = p.Task.Name
	}
	return fmt.Sprintf("Task #%d · %s", p.Task.ID, redact.Scrub(name))
}

func (s *Server) task(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	p, err := s.readTask(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, errInvalidPlan):
		http.Error(w, "invalid plan", 500)
		return
	case err != nil:
		s.log.Error("load task page", "error", err)
		http.Error(w, "failed to load task", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, "layout.html", p); err != nil {
		s.log.Error("render task page")
	}
}

// liveTask patches the task page when the task, its steps or its PR change.
func (s *Server) liveTask(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	// Subscribe before reading so a concurrent commit cannot be missed.
	changes, cancel := s.st.Changes()
	defer cancel()
	ctx := r.Context()
	page, err := s.readTask(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	sse := datastar.NewSSE(w, r)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	fragment := "task-connected"
	for {
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("load live task", "error", err)
			}
			return
		}
		var html strings.Builder
		if err := s.templates.ExecuteTemplate(&html, fragment, page); err != nil {
			s.log.Error("render live task", "error", err)
			return
		}
		// Datastar splits on LF, but SSE clients also treat CR as a line ending.
		if sse.PatchElements(strings.ReplaceAll(html.String(), "\r", "&#13;")) != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-ticker.C:
		}
		fragment = "task-content"
		page, err = s.readTask(ctx, id)
	}
}

// whyStopped is the "Why it stopped" section's data.
type whyStopped struct {
	Status, Reason string
	Review         *lastReview
	// Excerpt is the scrubbed failing check output, empty unless the task's
	// latest step is a failed acceptance step that has one.
	Excerpt string
}

type lastReview struct {
	Verdict, SHA, Summary string
	Round, Try            int
	FinishedAt            *time.Time
}

// stepFields are the labelled fields shown for a step whose outcome is a receipt.
type stepFields struct {
	Verdict, SHA, Summary string
}

func parseReceipt(outcome string) (proof.Receipt, bool) {
	var r proof.Receipt
	if json.Unmarshal([]byte(outcome), &r) != nil {
		return proof.Receipt{}, false
	}
	return r, true
}

func receiptSHA(r proof.Receipt) string {
	if r.Reviewed != "" {
		return r.Reviewed
	}
	return r.Candidate
}

// stepReceipt returns the labelled fields of a step's outcome, or nil when the
// outcome is not a receipt with a verdict, candidate or reviewed SHA.
func stepReceipt(step store.Step) *stepFields {
	r, ok := parseReceipt(step.Outcome)
	if !ok || r.Verdict == "" && r.Candidate == "" && r.Reviewed == "" {
		return nil
	}
	return &stepFields{Verdict: r.Verdict, SHA: receiptSHA(r), Summary: redact.Scrub(r.Summary)}
}

func stoppedReason(task store.Task, steps []store.Step) *whyStopped {
	switch task.Status {
	case "needs_scope", "budget_exhausted", "error", "ci_failed", "publish_refused", "stale_base", "merged", "closed", "withdrawn", "denied":
	default:
		return nil
	}
	w := &whyStopped{Status: task.Status, Reason: redact.Scrub(task.Error)}
	var latest *store.Step
	var review *store.Step
	var receipt proof.Receipt
	for i := range steps {
		step := &steps[i]
		if latest == nil || step.ID > latest.ID {
			latest = step
		}
		if step.Name != "review" && step.Name != "replay_review" || review != nil && step.ID < review.ID {
			continue
		}
		if r, ok := parseReceipt(step.Outcome); ok && r.Verdict != "" {
			review, receipt = step, r
		}
	}
	if latest != nil && latest.Name == "acceptance" && latest.Status == "failed" {
		w.Excerpt = redact.Scrub(latest.Excerpt)
	}
	if review != nil {
		w.Review = &lastReview{Verdict: receipt.Verdict, SHA: receiptSHA(receipt), Summary: redact.Scrub(receipt.Summary), Round: review.Round, Try: review.Try, FinishedAt: review.FinishedAt}
	}
	return w
}

func stageCost(cost *float64) string {
	if cost == nil {
		return ""
	}
	return fmt.Sprintf("%.4f", *cost)
}

func stepUsage(raw json.RawMessage) *delivery.StageUsage {
	var u delivery.StageUsage
	if len(raw) == 0 || json.Unmarshal(raw, &u) != nil || (u.CostUSD == nil && u.Breakdown == nil) {
		return nil
	}
	return &u
}
