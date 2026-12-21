package web

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type repoRow struct {
	store.Repository
	Target bool
	App    string
	Watch  string
}

type reposPage struct {
	pageLayout
	Rows        []repoRow
	Groups      []store.Group
	Suggestions []string
}

func (reposPage) Title() string    { return "Repositories" }
func (reposPage) DocTitle() string { return "Repositories" }

type repoPage struct {
	pageLayout
	Repo    store.Repository
	Choices store.RepositoryChoices
	Groups  []store.Group
	Member  map[string]bool
	Target  *store.Target
	App     string
	Watch   string
}

func (repoPage) Title() string      { return "Repository" }
func (p repoPage) DocTitle() string { return p.Repo.FullName + " · Repositories" }

// portfolio is what both pages read: every registered repository with its
// target, watch and App, all from stored rows. It makes no GitHub calls.
type portfolio struct {
	repos     []store.Repository
	groups    []store.Group
	targets   map[string]store.Target
	watches   map[string]string
	apps      map[string]string
	installed []store.InstallationRepo
}

func (s *Server) loadPortfolio(r *http.Request) (portfolio, error) {
	ctx := r.Context()
	var p portfolio
	var err error
	if p.repos, err = s.st.Repositories(ctx); err != nil {
		return p, err
	}
	if p.groups, err = s.st.Groups(ctx); err != nil {
		return p, err
	}
	targets, err := s.st.Targets(ctx)
	if err != nil {
		return p, err
	}
	p.targets = map[string]store.Target{}
	for _, t := range targets {
		p.targets[strings.ToLower(t.Repo)] = t
	}
	watches, err := s.st.Watches(ctx)
	if err != nil {
		return p, err
	}
	p.watches = map[string]string{}
	for _, wt := range watches {
		label := "Paused"
		if wt.Enabled {
			label = fmt.Sprintf("Every %d h", wt.EveryHours)
		}
		p.watches[strings.ToLower(wt.Repo)] = label
	}
	p.apps = map[string]string{}
	if s.github != nil {
		if p.installed, err = s.st.InstallationRepos(ctx); err != nil {
			return p, err
		}
		for _, in := range p.installed {
			if _, ok := p.apps[strings.ToLower(in.FullName)]; !ok {
				p.apps[strings.ToLower(in.FullName)] = in.App
			}
		}
	}
	return p, nil
}

func (p portfolio) watch(repo string) string {
	if w, ok := p.watches[strings.ToLower(repo)]; ok {
		return w
	}
	return "None"
}

// repos lists every registered repository with Brian's attributes for it,
// and offers forms to add a repository and to save a group.
func (s *Server) repos(w http.ResponseWriter, r *http.Request) {
	p, err := s.loadPortfolio(r)
	if err != nil {
		http.Error(w, "Could not load repositories", 500)
		return
	}
	page := reposPage{pageLayout: pageLayout{GitHubConfigured: s.github != nil}, Groups: p.groups}
	page.Identity, _ = tsauth.FromContext(r.Context())
	registered := map[string]bool{}
	for _, repo := range p.repos {
		key := strings.ToLower(repo.FullName)
		registered[key] = true
		_, target := p.targets[key]
		page.Rows = append(page.Rows, repoRow{Repository: repo, Target: target, App: p.apps[key], Watch: p.watch(repo.FullName)})
	}
	seen := map[string]bool{}
	for _, in := range p.installed {
		key := strings.ToLower(in.FullName)
		if !registered[key] && !seen[key] {
			seen[key] = true
			page.Suggestions = append(page.Suggestions, key)
		}
	}
	s.render(w, page, "render repositories")
}

// repo shows one repository: its attribute and group forms, and its delivery
// settings when it is a target.
func (s *Server) repo(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("owner") + "/" + r.PathValue("name")
	repo, err := s.st.Repository(r.Context(), name)
	if err != nil {
		var v *store.ValidationError
		if errors.Is(err, store.ErrNotFound) || errors.As(err, &v) {
			http.Error(w, "Repository not registered", http.StatusNotFound)
			return
		}
		http.Error(w, "Could not load the repository", 500)
		return
	}
	p, err := s.loadPortfolio(r)
	if err != nil {
		http.Error(w, "Could not load the repository", 500)
		return
	}
	choices, err := s.st.RepositoryChoices(r.Context())
	if err != nil {
		http.Error(w, "Could not load the repository", 500)
		return
	}
	key := strings.ToLower(repo.FullName)
	page := repoPage{pageLayout: pageLayout{GitHubConfigured: s.github != nil}, Repo: repo, Choices: choices, Groups: p.groups, Member: map[string]bool{}, App: p.apps[key], Watch: p.watch(repo.FullName)}
	page.Identity, _ = tsauth.FromContext(r.Context())
	for _, g := range repo.Groups {
		page.Member[g] = true
	}
	if t, ok := p.targets[key]; ok {
		page.Target = &t
	}
	s.render(w, page, "render repository")
}

func (s *Server) render(w http.ResponseWriter, page any, failure string) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.templates.ExecuteTemplate(w, "layout.html", page); err != nil {
		s.log.Error(failure)
	}
}

func (s *Server) addRepository(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Repo string `json:"repo"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	repo, added, err := s.st.AddRepository(r.Context(), in.Repo)
	if err == nil {
		w.Header().Set("Frosty-Location", "/repos/"+repo.FullName)
		if added {
			s.portfolioDone(w, r, nil, store.Event{Kind: "repository", Summary: "Added repository " + repo.FullName, Subject: repo.FullName})
			return
		}
	}
	s.portfolioDone(w, r, err, store.Event{})
}

func (s *Server) setRepositoryAttributes(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Purpose     string `json:"purpose"`
		Criticality string `json:"criticality"`
		Lifecycle   string `json:"lifecycle"`
		Priority    string `json:"priority"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name := r.PathValue("owner") + "/" + r.PathValue("name")
	err := s.st.SetRepositoryAttributes(r.Context(), name, store.RepositoryAttributes{Purpose: in.Purpose, Criticality: in.Criticality, Lifecycle: in.Lifecycle, Priority: in.Priority})
	s.portfolioDone(w, r, err, store.Event{Kind: "repository", Summary: "Set attributes of " + strings.ToLower(name), Subject: strings.ToLower(name)})
}

func (s *Server) setRepositoryGroups(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Groups []string `json:"groups"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name := r.PathValue("owner") + "/" + r.PathValue("name")
	err := s.st.SetRepositoryGroups(r.Context(), name, in.Groups)
	s.portfolioDone(w, r, err, store.Event{Kind: "repository", Summary: "Set groups of " + strings.ToLower(name), Subject: strings.ToLower(name)})
}

func (s *Server) saveGroup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key     string `json:"key"`
		Title   string `json:"title"`
		Purpose string `json:"purpose"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	g, err := s.st.SaveGroup(r.Context(), store.GroupInput{Key: in.Key, Title: in.Title, Purpose: in.Purpose})
	s.portfolioDone(w, r, err, store.Event{Kind: "group", Summary: "Saved group " + g.Key, Subject: g.Key})
}

// portfolioDone answers a portfolio write. A successful write with an event
// appends it; a validation error is a 400 with its reason.
func (s *Server) portfolioDone(w http.ResponseWriter, r *http.Request, err error, event store.Event) {
	if err == nil && event.Kind != "" {
		_, err = s.st.AppendEvent(r.Context(), event)
	}
	var v *store.ValidationError
	switch {
	case errors.As(err, &v) && v.Field == "repo":
		http.Error(w, "Use owner/name, for example frostyard/nsl.", http.StatusBadRequest)
	case errors.As(err, &v):
		http.Error(w, v.Error(), http.StatusBadRequest)
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "Repository not registered", http.StatusNotFound)
	case err != nil:
		http.Error(w, "Could not save", http.StatusInternalServerError)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
