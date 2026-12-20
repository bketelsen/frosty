package web

import (
	"embed"
	"html/template"
	"log/slog"
	"net/http"

	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/tsauth"
)

//go:embed templates/*.html static/*
var assets embed.FS

type pageLayout struct {
	Identity         tsauth.Identity
	GitHubConfigured bool
	Settings         bool
}

type Server struct {
	st        *store.Store
	log       *slog.Logger
	templates *template.Template
	github    *githubSettings
	stageflow bool
}

func New(st *store.Store, log *slog.Logger) (*Server, error) {
	templates, err := template.New("").Funcs(template.FuncMap{"scrub": redact.Scrub}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Server{st: st, log: log, templates: templates}, nil
}

func (s *Server) WithStageflow() { s.stageflow = true }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.work)
	mux.HandleFunc("GET /live/work", s.liveWork)
	mux.HandleFunc("GET /batches/{id}", s.batch)
	mux.HandleFunc("GET /tasks/{id}", s.task)
	mux.Handle("/work/{id}/{action}", protect(http.HandlerFunc(s.workAction)))
	mux.HandleFunc("GET /memory", s.memory)
	mux.HandleFunc("GET /live/memory", s.liveMemory)
	mux.Handle("/memory/watches/pause", protect(http.HandlerFunc(s.pauseWatch)))
	mux.Handle("/memory/findings/undefer", protect(http.HandlerFunc(s.undeferFinding)))
	mux.Handle("GET /static/", http.FileServerFS(assets))
	if s.github != nil {
		mux.HandleFunc("GET /settings/github", s.settingsGitHub)
		mux.HandleFunc("GET /github/link/{app}", s.linkGitHub)
		mux.HandleFunc("GET /github/callback", s.callbackGitHub)
		headOAuth := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", "GET")
			http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
		}
		mux.HandleFunc("HEAD /github/link/{app}", headOAuth)
		mux.HandleFunc("HEAD /github/callback", headOAuth)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := tsauth.FromContext(r.Context()); !ok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
