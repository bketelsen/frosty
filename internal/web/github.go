package web

import (
	"crypto/rand"
	"encoding/base64"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

type GitHubDeps struct {
	Client  *github.Client
	Users   *github.UserTokens
	Store   *store.Store
	BaseURL string
	// Now is the clock for link expiry; nil means time.Now.
	Now func() time.Time
}

type githubSettings struct {
	GitHubDeps
	mu     sync.Mutex
	states map[string]githubLinkState
}

type githubLinkState struct {
	app     *github.App
	expires time.Time
}

type githubSettingsPage struct {
	pageLayout
	Apps []githubAppView
}

func (githubSettingsPage) Title() string    { return "GitHub settings" }
func (githubSettingsPage) DocTitle() string { return "GitHub settings" }

type githubAppView struct {
	Name, Account, LinkURL, Login string
	Repos                         []store.InstallationRepo
	Linked                        bool
	RefreshExpiresAt              time.Time
	RefreshExpired                bool
}

// WithGitHub configures the GitHub routes before Handler is called.
func (s *Server) WithGitHub(d GitHubDeps) {
	s.github = &githubSettings{GitHubDeps: d, states: make(map[string]githubLinkState)}
}

func (s *Server) settingsGitHub(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, _ := tsauth.FromContext(ctx)
	data := githubSettingsPage{pageLayout: pageLayout{Identity: id, GitHubConfigured: true, Settings: true}}
	repos, err := s.github.Store.InstallationRepos(ctx)
	if err != nil {
		http.Error(w, "Could not load installed repositories.", http.StatusInternalServerError)
		return
	}
	appRepos := make(map[string][]store.InstallationRepo)
	for _, repo := range repos {
		appRepos[repo.App] = append(appRepos[repo.App], repo)
	}
	now := time.Now()
	if s.github.Now != nil {
		now = s.github.Now()
	}
	for _, app := range s.github.Client.Apps() {
		tok, linked, err := s.github.Store.GitHubUserToken(ctx, app.Name)
		if err != nil {
			http.Error(w, "Could not load GitHub link status.", http.StatusInternalServerError)
			return
		}
		segment := url.PathEscape(app.Name)
		if segment == "." || segment == ".." {
			segment = strings.ReplaceAll(segment, ".", "%2E")
		}
		data.Apps = append(data.Apps, githubAppView{
			Name: app.Name, Account: app.Account, LinkURL: "/github/link/" + segment,
			Repos: appRepos[app.Name], Linked: linked, Login: tok.Login, RefreshExpiresAt: tok.RefreshExpiresAt.UTC(),
			RefreshExpired: linked && !now.Before(tok.RefreshExpiresAt),
		})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.templates.ExecuteTemplate(w, "layout.html", data); err != nil {
		s.log.Error("render GitHub settings", "error", err)
	}
}

func (g *githubSettings) redirectURI() string {
	return strings.TrimRight(g.BaseURL, "/") + "/github/callback"
}

func (s *Server) linkGitHub(w http.ResponseWriter, r *http.Request) {
	g := s.github
	for _, app := range g.Client.Apps() {
		if app.Name != r.PathValue("app") {
			continue
		}
		var random [32]byte
		rand.Read(random[:])
		state := base64.RawURLEncoding.EncodeToString(random[:])
		location := g.Client.UserAuthorizeURL(app, state, g.redirectURI())
		if location == "" {
			http.Error(w, "GitHub authorization URL is unavailable.", http.StatusInternalServerError)
			return
		}
		now := time.Now()
		g.mu.Lock()
		maps.DeleteFunc(g.states, func(_ string, state githubLinkState) bool {
			return !now.Before(state.expires)
		})
		g.states[state] = githubLinkState{app: app, expires: now.Add(10 * time.Minute)}
		g.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, location, http.StatusFound)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) callbackGitHub(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	g := s.github
	query := r.URL.Query()
	state := query.Get("state")
	g.mu.Lock()
	pending, ok := g.states[state]
	delete(g.states, state)
	g.mu.Unlock()
	if !ok || !time.Now().Before(pending.expires) {
		http.Error(w, "GitHub authorization state is invalid or expired.", http.StatusBadRequest)
		return
	}
	if query.Has("error") {
		http.Error(w, "GitHub authorization was declined.", http.StatusBadRequest)
		return
	}
	code := query.Get("code")
	if code == "" {
		http.Error(w, "GitHub authorization code is missing.", http.StatusBadRequest)
		return
	}
	if _, err := g.Users.Link(r.Context(), pending.app, code, g.redirectURI()); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/settings/github", http.StatusSeeOther)
}
