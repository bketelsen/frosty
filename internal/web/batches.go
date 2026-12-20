package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type batchPage struct {
	pageLayout
	Batch    store.Batch
	Plans    []planPreview
	Summary  string
	Rows     []batchRow
	Approved bool
}

// batchRow is one line of the batch summary table.
type batchRow struct {
	Position    int
	TaskID      int64
	Title, Repo string
	Budget      int
	Check       string
	PRRepo      string
	PRNumber    int
}

// pendingBatch is a Needs you row: the batch with a short task digest.
type pendingBatch struct {
	store.Batch
	Count int
	Shown []batchRow
	More  int
}

const pendingTitles = 5

func taskTitle(t store.Task, plan delivery.Plan) string {
	title := plan.Title
	if title == "" {
		title = t.Title
	}
	if title == "" {
		title = t.Name
	}
	return redact.Scrub(title)
}

func (s *Server) pendingBatches(ctx context.Context, batches []store.Batch) ([]pendingBatch, error) {
	var out []pendingBatch
	for _, b := range batches {
		_, tasks, err := s.st.Batch(ctx, b.ID)
		if err != nil {
			return nil, err
		}
		pb := pendingBatch{Batch: b, Count: len(tasks)}
		for i, t := range tasks {
			if i == pendingTitles {
				pb.More = len(tasks) - pendingTitles
				break
			}
			var plan delivery.Plan
			_ = json.Unmarshal([]byte(t.PlanJSON), &plan)
			pb.Shown = append(pb.Shown, batchRow{Position: t.Position, TaskID: t.ID, Title: taskTitle(t, plan), Repo: redact.Scrub(t.Repo)})
		}
		out = append(out, pb)
	}
	return out, nil
}

type planPreview struct {
	delivery.Plan
	Fingerprint string
}

func (batchPage) Title() string { return "Batch" }

func (p batchPage) DocTitle() string { return fmt.Sprintf("Batch #%d", p.Batch.ID) }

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
	var prs map[int64]store.PRDetails
	p.Approved = b.Status == "approved"
	if p.Approved {
		list, err := s.st.PRs(r.Context())
		if err != nil {
			http.Error(w, "failed to load batch", 500)
			return
		}
		prs = make(map[int64]store.PRDetails, len(list))
		for _, pr := range list {
			prs[pr.TaskID] = pr
		}
	}
	for _, task := range tasks {
		var plan delivery.Plan
		if err = json.Unmarshal([]byte(task.PlanJSON), &plan); err != nil {
			http.Error(w, "invalid plan", 500)
			return
		}
		p.Plans = append(p.Plans, planPreview{plan, task.PlanDigest})
		row := batchRow{Position: task.Position, TaskID: task.ID, Title: taskTitle(task, plan), Repo: redact.Scrub(task.Repo), Budget: task.Budget, Check: redact.Scrub(plan.Check)}
		if pr, ok := prs[task.ID]; ok {
			row.PRRepo, row.PRNumber = pr.Repo, pr.Number
		}
		p.Rows = append(p.Rows, row)
	}
	if b.Status == "awaiting_approval" && s.keys != nil {
		p.Summary = batchSummary(b.ID, len(tasks), b.Digest)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, "layout.html", p); err != nil {
		s.log.Error("render batch page")
	}
}
