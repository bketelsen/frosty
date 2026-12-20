package web

import (
	"net/http"

	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type settingsPage struct {
	pageLayout
	Limits []settingsLimit
}

type settingsLimit struct {
	humanapi.LimitRow
	Label string
	Min   int
	Max   int
}

func (settingsPage) Title() string    { return "Settings" }
func (settingsPage) DocTitle() string { return "Settings" }

var limitLabels = map[string]string{
	"max_tasks":          "Most tasks at once",
	"max_tasks_per_repo": "Most tasks per repository",
	"budget":             "Default budget (attempts)",
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	rows, err := s.human.Limits(r.Context())
	if err != nil {
		http.Error(w, "Could not load settings", 500)
		return
	}
	page := settingsPage{pageLayout: pageLayout{GitHubConfigured: s.github != nil, Settings: true}}
	page.Identity, _ = tsauth.FromContext(r.Context())
	for _, row := range rows {
		l := settingsLimit{LimitRow: row, Label: limitLabels[row.Key], Min: 1}
		if row.Key == "budget" {
			l.Max = 10
		}
		page.Limits = append(page.Limits, l)
	}
	w.Header().Set("Cache-Control", "no-store")
	if err = s.templates.ExecuteTemplate(w, "layout.html", page); err != nil {
		s.log.Error("render settings")
	}
}

// changeLimits applies a change that only lowers limits. A raise answers 409
// "passkey required" and the page then takes it through /passkey/begin.
func (s *Server) changeLimits(w http.ResponseWriter, r *http.Request) {
	var in struct{ Binding string }
	if !readJSON(w, r, &in) {
		return
	}
	needs, _, err := s.human.LimitsPreview(r.Context(), in.Binding)
	if err == nil && needs {
		http.Error(w, "passkey required", http.StatusConflict)
		return
	}
	if err == nil {
		err = s.human.ChangeLimits(r.Context(), in.Binding, approver(r, ""))
	}
	if err != nil {
		decisionError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
