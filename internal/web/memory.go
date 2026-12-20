package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/starfederation/datastar-go/datastar"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type memoryPage struct {
	pageLayout
	Watches []watchRow
	// CanCheck, CanReview and CanRerun say whether the existing path behind
	// each snapshot action is available; the buttons render only then.
	CanCheck, CanReview, CanRerun bool
	Findings                      []findingRow
	Plans                         []planRow
}

func (memoryPage) Title() string    { return "Memory" }
func (memoryPage) DocTitle() string { return "Memory" }

type watchRow struct {
	store.Watch
	Items []watchItem
	// Checked and CheckedTitle say what an unflagged watch looked at.
	Checked, CheckedTitle string
}

type findingRow struct {
	store.Finding
	Refs []string
}

type planRow struct {
	store.Plan
	Done, Percent int
	Next          *store.Milestone
}

func (s *Server) readMemory(ctx context.Context) (memoryPage, error) {
	var page memoryPage
	page.Identity, _ = tsauth.FromContext(ctx)
	page.GitHubConfigured = s.github != nil
	page.CanCheck = s.canCheck()
	page.CanReview = s.canReview()
	page.CanRerun = s.canRerun()
	watches, err := s.st.Watches(ctx)
	if err != nil {
		return page, err
	}
	for _, w := range watches {
		snap, items, found, err := s.st.LatestSnapshot(ctx, w.Repo)
		if err != nil {
			return page, err
		}
		row := watchRow{Watch: w}
		if found {
			row.Checked = fmt.Sprintf("%d open PRs · %d failing workflows", snap.PullRequests, snap.FailedWorkflows)
			row.CheckedTitle = fmt.Sprintf("Newest run of each workflow among the last %d runs on %s. Issues are not checked.", snap.Runs, snap.DefaultBranch)
		}
		for _, item := range items {
			row.Items = append(row.Items, s.watchItem(ctx, w.Repo, item, page))
		}
		page.Watches = append(page.Watches, row)
	}
	findings, err := s.st.Findings(ctx, "", "")
	if err != nil {
		return page, err
	}
	for _, f := range findings {
		ref := "finding:" + f.Key
		links, err := s.st.LinksFor(ctx, ref)
		if err != nil {
			return page, err
		}
		row := findingRow{Finding: f}
		for _, link := range links {
			other := link.To
			if other == ref {
				other = link.From
			}
			row.Refs = append(row.Refs, other)
		}
		page.Findings = append(page.Findings, row)
	}
	plans, err := s.st.Plans(ctx, "")
	if err != nil {
		return page, err
	}
	for _, p := range plans {
		row := planRow{Plan: p}
		for i, m := range p.Milestones {
			switch m.Status {
			case "done":
				row.Done++
			case "planned", "in_progress":
				if row.Next == nil {
					row.Next = &p.Milestones[i]
				}
			}
		}
		if len(p.Milestones) > 0 {
			row.Percent = 100 * row.Done / len(p.Milestones)
		}
		page.Plans = append(page.Plans, row)
	}
	return page, nil
}

func (s *Server) memory(w http.ResponseWriter, r *http.Request) {
	page, err := s.readMemory(r.Context())
	if err != nil {
		http.Error(w, "failed to load memory", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.ExecuteTemplate(w, "layout.html", page); err != nil {
		s.log.Error("render Memory page")
	}
}

func (s *Server) liveMemory(w http.ResponseWriter, r *http.Request) {
	changes, cancel := s.st.Changes()
	defer cancel()
	ctx := r.Context()
	sse := datastar.NewSSE(w, r)
	fragment := "memory-connected"
	for {
		page, err := s.readMemory(ctx)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("load live memory")
			}
			return
		}
		var html strings.Builder
		if err := s.templates.ExecuteTemplate(&html, fragment, page); err != nil {
			s.log.Error("render live memory")
			return
		}
		if err := sse.PatchElements(strings.ReplaceAll(html.String(), "\r", "&#13;")); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changes:
			fragment = "memory-panels"
		}
	}
}

func (s *Server) pauseWatch(w http.ResponseWriter, r *http.Request) {
	var signals struct {
		Repo   string `json:"repo"`
		Paused *bool  `json:"paused"`
	}
	if datastar.ReadSignals(r, &signals) != nil || signals.Paused == nil || signals.Repo == "" {
		http.Error(w, "expected repo and paused", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	_, err := s.st.GetMemory(ctx, "watch:"+signals.Repo)
	if err == nil {
		_, err = s.st.SaveWatch(ctx, store.WatchInput{Repo: signals.Repo, Enabled: new(!*signals.Paused)})
	}
	verb := "Resumed"
	if *signals.Paused {
		verb = "Paused"
	}
	s.finishAction(w, r, err, store.Event{Kind: "memory.watch", Summary: verb + " watch", Subject: signals.Repo})
}

func (s *Server) undeferFinding(w http.ResponseWriter, r *http.Request) {
	var signals struct {
		Key string `json:"key"`
	}
	if datastar.ReadSignals(r, &signals) != nil || signals.Key == "" {
		http.Error(w, "expected key", http.StatusBadRequest)
		return
	}
	err := s.st.UndeferFinding(r.Context(), signals.Key)
	s.finishAction(w, r, err, store.Event{Kind: "memory.finding", Summary: "Reopened deferred finding", Subject: signals.Key})
}

func (s *Server) finishAction(w http.ResponseWriter, r *http.Request, err error, event store.Event) {
	if err == nil {
		event.Summary += " " + event.Subject
		_, err = s.st.AppendEvent(r.Context(), event)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case err != nil:
		http.Error(w, "failed to update memory", http.StatusInternalServerError)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// refHref returns the dashboard path a link reference points at, or "" when
// the reference has no page. Only task, batch and watch targets are linked.
func refHref(ref string) string {
	kind, key, _ := strings.Cut(ref, ":")
	switch kind {
	case "task", "batch":
		if id, err := strconv.ParseInt(key, 10, 64); err == nil && id > 0 {
			if kind == "batch" {
				return "/batches/" + key
			}
			return "/tasks/" + key
		}
	case "watch":
		if key != "" {
			return "#watch-" + key
		}
	}
	return ""
}
