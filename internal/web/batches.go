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

type batchPage struct {
	pageLayout
	Batch   store.Batch
	Plans   []planPreview
	Summary string
}

type planPreview struct {
	delivery.Plan
	Fingerprint string
}

func (batchPage) Title() string { return "Batch" }

func (s *Server) batch(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	b, tasks, err := s.st.Batch(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "failed to load batch", 500)
		return
	}
	owner, _ := tsauth.FromContext(r.Context())
	p := batchPage{pageLayout: pageLayout{Identity: owner, GitHubConfigured: s.github != nil}, Batch: b}
	for _, task := range tasks {
		var plan delivery.Plan
		if err = json.Unmarshal([]byte(task.PlanJSON), &plan); err != nil {
			http.Error(w, "invalid plan", 500)
			return
		}
		p.Plans = append(p.Plans, planPreview{plan, task.PlanDigest})
	}
	if b.Status == "awaiting_approval" && s.keys != nil {
		p.Summary = batchSummary(b.ID, len(tasks), b.Digest)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, "layout.html", p); err != nil {
		s.log.Error("render batch page")
	}
}
