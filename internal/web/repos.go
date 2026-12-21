package web

import (
	"fmt"
	"net/http"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type repoRow struct {
	store.Target
	App   string
	Watch string
}

type reposPage struct {
	pageLayout
	Rows []repoRow
}

func (reposPage) Title() string    { return "Repositories" }
func (reposPage) DocTitle() string { return "Repositories" }

// repos lists every saved target with its delivery settings. It is read-only
// and makes no GitHub calls: the App and watch columns come from stored rows.
func (s *Server) repos(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	targets, err := s.st.Targets(ctx)
	if err == nil {
		var watches []store.Watch
		if watches, err = s.st.Watches(ctx); err == nil {
			var installed []store.InstallationRepo
			if s.github != nil {
				installed, err = s.st.InstallationRepos(ctx)
			}
			if err == nil {
				s.renderRepos(w, r, targets, watches, installed)
				return
			}
		}
	}
	http.Error(w, "Could not load repositories", 500)
}

func (s *Server) renderRepos(w http.ResponseWriter, r *http.Request, targets []store.Target, watches []store.Watch, installed []store.InstallationRepo) {
	apps := map[string]string{}
	for _, in := range installed {
		if _, ok := apps[in.FullName]; !ok {
			apps[in.FullName] = in.App
		}
	}
	every := map[string]store.Watch{}
	for _, wt := range watches {
		every[wt.Repo] = wt
	}
	page := reposPage{pageLayout: pageLayout{GitHubConfigured: s.github != nil}}
	page.Identity, _ = tsauth.FromContext(r.Context())
	for _, t := range targets {
		row := repoRow{Target: t, App: apps[t.Repo], Watch: "None"}
		if wt, ok := every[t.Repo]; ok {
			if wt.Enabled {
				row.Watch = fmt.Sprintf("Every %d h", wt.EveryHours)
			} else {
				row.Watch = "Paused"
			}
		}
		page.Rows = append(page.Rows, row)
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := s.templates.ExecuteTemplate(w, "layout.html", page); err != nil {
		s.log.Error("render repositories")
	}
}
