package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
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
	// Anchor is the row's id: opaque, since a key may be scrubbed for show.
	Anchor string
	Fixes  []prLink
}

// findingAnchor is a finding row's id, stable and distinct for each key.
func findingAnchor(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "finding-" + hex.EncodeToString(sum[:8])
}

// blockerLink is a finding that blocks an initiative, with its row's id.
type blockerLink struct{ Key, Anchor string }

// prLink is a PR that fixed a finding, with its GitHub URL.
type prLink struct{ Ref, URL string }

type planRow struct {
	store.Plan
	Done, Percent int
	Next          *store.Milestone
	Blockers      []blockerLink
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
		row := findingRow{Finding: f, Anchor: findingAnchor(f.Key)}
		for _, ref := range f.FixedBy {
			repo, number, _ := strings.Cut(ref, "#")
			row.Fixes = append(row.Fixes, prLink{ref, "https://github.com/" + repo + "/pull/" + number})
		}
		page.Findings = append(page.Findings, row)
	}
	plans, err := s.st.Plans(ctx, "")
	if err != nil {
		return page, err
	}
	for _, p := range plans {
		row := planRow{Plan: p}
		for _, k := range p.Initiative.BlockedBy {
			row.Blockers = append(row.Blockers, blockerLink{k, findingAnchor(k)})
		}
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
