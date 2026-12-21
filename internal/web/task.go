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
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type taskPage struct {
	pageLayout
	Task  store.Task
	Plan  delivery.Plan
	Steps []store.Step
	PR    *store.PRDetails
	// RefreshNote is the last PR refresh failure, empty once the task is
	// finished.
	RefreshNote string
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
