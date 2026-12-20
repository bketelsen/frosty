package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type taskPage struct {
	pageLayout
	Task  store.Task
	Plan  delivery.Plan
	Steps []store.Step
	PR    *store.PRDetails
}

func (taskPage) Title() string { return "Task" }

func (s *Server) task(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	task, err := s.st.Task(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "failed to load task", 500)
		return
	}
	owner, _ := tsauth.FromContext(ctx)
	p := taskPage{pageLayout: pageLayout{Identity: owner, GitHubConfigured: s.github != nil}, Task: task}
	if err = json.Unmarshal([]byte(task.PlanJSON), &p.Plan); err != nil {
		http.Error(w, "invalid plan", 500)
		return
	}
	if p.Steps, err = s.st.Steps(ctx, id); err != nil {
		http.Error(w, "failed to load steps", 500)
		return
	}
	pr, ok, err := s.st.PRDetailsByTask(ctx, id)
	if err != nil {
		http.Error(w, "failed to load PR", 500)
		return
	}
	if ok {
		p.PR = &pr
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, "layout.html", p); err != nil {
		s.log.Error("render task page")
	}
}
