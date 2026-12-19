package web

import (
	"net/http"
	"strings"

	"github.com/starfederation/datastar-go/datastar"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

const activityLimit = 50

type workPage struct {
	pageLayout
	Events []store.Event
}

func (workPage) Title() string { return "Work" }

func (s *Server) work(w http.ResponseWriter, r *http.Request) {
	id, _ := tsauth.FromContext(r.Context())
	events, err := s.st.RecentEvents(r.Context(), activityLimit)
	if err != nil {
		s.log.Error("load activity", "error", err)
		http.Error(w, "failed to load activity", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	data := workPage{pageLayout: pageLayout{Identity: id, GitHubConfigured: s.github != nil}, Events: events}
	if err := s.templates.ExecuteTemplate(w, "layout.html", data); err != nil {
		s.log.Error("render Work page", "error", err)
	}
}

func (s *Server) liveWork(w http.ResponseWriter, r *http.Request) {
	// Subscribe before reading so a concurrent commit cannot be missed.
	changes, cancel := s.st.Changes()
	defer cancel()
	ctx := r.Context()
	sse := datastar.NewSSE(w, r)
	fragment := "connected"
	for {
		events, err := s.st.RecentEvents(ctx, activityLimit)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("load live activity", "error", err)
			}
			return
		}
		var html strings.Builder
		if err := s.templates.ExecuteTemplate(&html, fragment, events); err != nil {
			s.log.Error("render live activity", "error", err)
			return
		}
		// Datastar splits on LF, but SSE clients also treat CR as a line ending.
		patch := strings.ReplaceAll(html.String(), "\r", "&#13;")
		if err := sse.PatchElements(patch); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changes:
			fragment = "activity"
		}
	}
}
