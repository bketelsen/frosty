package web

import (
	"context"
	"embed"
	"html/template"
	"log/slog"
	"net/http"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/humanapi"
	"github.com/bketelsen/frosty/internal/passkey"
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
	reader    ghread.Reader
	st        *store.Store
	log       *slog.Logger
	templates *template.Template
	github    *githubSettings
	stageflow bool
	human     *humanapi.API
	keys      *passkey.Service
	login     string
	version   string
	refresh   func(context.Context, string) (store.Snapshot, error)
}

func New(st *store.Store, log *slog.Logger) (*Server, error) {
	s := &Server{st: st, log: log}
	templates, err := template.New("").Funcs(template.FuncMap{
		"stepUsage": stepUsage,
		"stageCost": stageCost,
		"scrub":     redact.Scrub, "payload": payload, "shortSHA": shortSHA, "shortDigest": shortDigest, "rerunSummary": rerunSummary, "taskActions": s.actionsWithGrant, "clampArg": clampArg,
		"version":       func() string { return s.version },
		"versionCommit": func() bool { return isCommitPrefix(s.version) },
	}).ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, err
	}
	s.templates = templates
	return s, nil
}

// WithVersion sets the build version shown in every page's footer. The
// caller (cmd/frosty) decides the value; this package only renders it.
func (s *Server) WithVersion(v string) { s.version = v }

// isCommitPrefix reports whether v is 7 to 40 lowercase hexadecimal digits.
func isCommitPrefix(v string) bool {
	if len(v) < 7 || len(v) > 40 {
		return false
	}
	for _, c := range v {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (s *Server) WithStageflow() { s.stageflow = true }

func (s *Server) WithHuman(h *humanapi.API, keys *passkey.Service, login string) {
	s.human, s.keys, s.login = h, keys, login
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.work)
	mux.HandleFunc("GET /live/work", s.liveWork)
	mux.HandleFunc("GET /batches/{id}", s.batch)
	mux.HandleFunc("GET /tasks/{id}", s.task)
	mux.HandleFunc("GET /live/tasks/{id}", s.liveTask)
	mux.HandleFunc("GET /questions/{id}", s.question)
	mux.HandleFunc("GET /prs", s.prs)
	mux.HandleFunc("GET /pr-reviews/{id}", s.advisoryReview)
	mux.Handle("/pr-reviews/{id}/stop", protect(http.HandlerFunc(s.stopReview)))
	mux.HandleFunc("GET /prs/{owner}/{repo}/{n}", s.pr)
	mux.HandleFunc("GET /live/prs/{owner}/{repo}/{n}", s.livePR)
	if s.keys != nil {
		mux.Handle("/reruns/request", protect(http.HandlerFunc(s.requestRerun)))
		mux.Handle("/reruns/{id}/dismiss", protect(http.HandlerFunc(s.dismissRerun)))
		mux.HandleFunc("GET /settings", s.settings)
		mux.Handle("/settings/limits", protect(http.HandlerFunc(s.changeLimits)))
		mux.HandleFunc("GET /settings/passkeys", s.settingsPasskeys)
		mux.Handle("/passkey/begin", protect(http.HandlerFunc(s.beginAction)))
		mux.Handle("/passkey/finish", protect(http.HandlerFunc(s.finishPasskeyAction)))
		mux.Handle("/settings/passkeys/register/begin", protect(http.HandlerFunc(s.beginRegistration)))
		mux.Handle("/settings/passkeys/register/finish", protect(http.HandlerFunc(s.finishRegistration)))
		mux.Handle("/batches/{id}/deny", protect(http.HandlerFunc(s.denyBatch)))
	}
	mux.Handle("/work/{id}/{action}", protect(http.HandlerFunc(s.workAction)))
	mux.HandleFunc("GET /memory", s.memory)
	mux.HandleFunc("GET /repos", s.repos)
	mux.HandleFunc("GET /repos/{owner}/{name}", s.repo)
	mux.Handle("/repos/add", protect(http.HandlerFunc(s.addRepository)))
	mux.Handle("/repos/{owner}/{name}/attributes", protect(http.HandlerFunc(s.setRepositoryAttributes)))
	mux.Handle("/repos/{owner}/{name}/groups", protect(http.HandlerFunc(s.setRepositoryGroups)))
	mux.Handle("/groups/save", protect(http.HandlerFunc(s.saveGroup)))
	mux.HandleFunc("GET /live/memory", s.liveMemory)
	mux.Handle("/memory/watches/pause", protect(http.HandlerFunc(s.pauseWatch)))
	if s.canCheck() {
		mux.Handle("/memory/watches/check", protect(http.HandlerFunc(s.checkWatch)))
	}
	if s.canReview() {
		mux.Handle("/memory/reviews/request", protect(http.HandlerFunc(s.requestItemReview)))
	}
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

// clampText is the argument of the "clamped" template.
type clampText struct {
	ID   int64
	Text string
}

func clampArg(id int64, text string) clampText { return clampText{ID: id, Text: text} }

// shortSHA is the 7-character form of a commit SHA; pages put the full value
// in a title attribute.
func shortSHA(s string) string { return truncate(s, 7) }

// shortDigest is the 12-character form of a plan or batch fingerprint.
func shortDigest(s string) string { return truncate(s, 12) }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// DocTitle lives here, not in passkeys.go, which this change leaves alone.
func (passkeyPage) DocTitle() string { return "Passkeys" }
