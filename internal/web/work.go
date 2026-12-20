package web

import (
	"net/http"
	"strings"
	"time"

	"github.com/starfederation/datastar-go/datastar"
)

const activityLimit = 50

func (workPage) Title() string    { return "Work" }
func (workPage) DocTitle() string { return "Work" }

func (s *Server) work(w http.ResponseWriter, r *http.Request) {
	data, err := s.readWork(r.Context())
	if err != nil {
		s.log.Error("load activity", "error", err)
		http.Error(w, "failed to load activity", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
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
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	fragment := "connected"
	for {
		page, err := s.readWork(ctx)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("load live activity", "error", err)
			}
			return
		}
		var html strings.Builder
		if err := s.templates.ExecuteTemplate(&html, fragment, page); err != nil {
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
		case <-ticker.C:
		}
		fragment = "work-content"
	}
}
