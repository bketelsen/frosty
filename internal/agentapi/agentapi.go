// Package agentapi is the entire authority available to MCP tool handlers.
package agentapi

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/frosty/internal/config"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/memory"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

type API struct {
	githubLogin string
	defaults    config.Limits
	st          *store.Store
	gh          ghread.Reader
	col         *memory.Collector
	version     string
	log         *slog.Logger
}

func New(st *store.Store, gh ghread.Reader, col *memory.Collector, version string, log *slog.Logger) *API {
	return &API{st: st, gh: gh, col: col, version: version, log: log}
}

type Status struct {
	Version      string `json:"version"`
	Watches      int    `json:"watches"`
	WatchErrors  int    `json:"watch_errors"`
	OpenFindings int    `json:"open_findings"`
	ActivePlans  int    `json:"active_plans"`
}

func (a *API) Status(ctx context.Context) (Status, error) {
	ws, err := a.Watches(ctx)
	if err != nil {
		return Status{}, err
	}
	fs, err := a.Findings(ctx, "", "open")
	if err != nil {
		return Status{}, err
	}
	ps, err := a.Plans(ctx, "active")
	if err != nil {
		return Status{}, err
	}
	v := Status{Version: a.version, Watches: len(ws), OpenFindings: len(fs), ActivePlans: len(ps)}
	for _, w := range ws {
		if w.Error != "" {
			v.WatchErrors++
		}
	}
	return v, nil
}

func (a *API) record(ctx context.Context, err error, verb, noun, key string) error {
	if err != nil {
		return err
	}
	key = redact.Scrub(key)
	_, err = a.st.AppendEvent(ctx, store.Event{Kind: "memory." + noun, Subject: key, Summary: verb + " " + noun + " " + key})
	return err
}

var issuePath = regexp.MustCompile(`^/([^/]+/[^/]+)/(?:issues|pull)/([1-9][0-9]*)/?$`)

func (a *API) SaveFinding(ctx context.Context, in store.FindingInput) (store.Finding, error) {
	repo, err := ghread.ValidRepo(in.Repo)
	if err != nil {
		return store.Finding{}, err
	}
	in.Repo = repo
	if in.Key != "" {
		in.Key = strings.ToLower(strings.TrimSpace(in.Key))
	} else {
		u, err := url.Parse(in.SourceURL)
		if err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "github.com") && u.User == nil {
			if m := issuePath.FindStringSubmatch(u.Path); m != nil && strings.EqualFold(m[1], repo) {
				in.Key = repo + "#" + m[2]
			}
		}
	}
	f, err := a.st.SaveFinding(ctx, in)
	return f, a.record(ctx, err, "Saved", "finding", f.Key)
}

func (a *API) DeferFinding(ctx context.Context, key, reason, revisitWhen string) error {
	return a.record(ctx, a.st.DeferFinding(ctx, key, reason, revisitWhen), "Deferred", "finding", key)
}

func (a *API) ResolveFinding(ctx context.Context, key, status, resolution string) error {
	verb := "Resolved"
	if status == "dismissed" {
		verb = "Dismissed"
	}
	return a.record(ctx, a.st.ResolveFinding(ctx, key, status, resolution), verb, "finding", key)
}

func (a *API) SaveInitiative(ctx context.Context, in store.InitiativeInput) (store.Initiative, error) {
	i, err := a.st.SaveInitiative(ctx, in)
	return i, a.record(ctx, err, "Saved", "initiative", i.Key)
}

func (a *API) SaveMilestone(ctx context.Context, in store.MilestoneInput) (store.Milestone, error) {
	m, err := a.st.SaveMilestone(ctx, in)
	return m, a.record(ctx, err, "Saved", "milestone", m.Key)
}

func (a *API) Link(ctx context.Context, l store.Link) error {
	for _, ref := range []*string{&l.From, &l.To} {
		kind, key, _ := strings.Cut(*ref, ":")
		if strings.TrimSpace(key) == "" {
			return &store.ValidationError{Field: "ref", Message: "expected kind:value"}
		}
		switch kind {
		case "finding", "initiative", "milestone", "url":
		case "pr", "issue":
			repo, n, _ := strings.Cut(key, "#")
			if _, err := ghread.ValidRepo(repo); err != nil {
				return err
			}
			if number, err := strconv.Atoi(n); err != nil || number < 1 {
				return &store.ValidationError{Field: "ref", Message: "expected owner/repo#number"}
			}
		case "task", "batch":
			id, err := strconv.ParseInt(key, 10, 64)
			if err != nil || id < 1 || strings.Trim(key, "0123456789") != "" {
				return &store.ValidationError{Field: "ref", Message: "expected " + kind + ":positive number"}
			}
			if kind == "task" {
				_, err = a.st.Task(ctx, id)
			} else {
				_, _, err = a.st.Batch(ctx, id)
			}
			if errors.Is(err, store.ErrNotFound) {
				return &store.ValidationError{Field: "ref", Message: kind + " not found"}
			}
			if err != nil {
				return err
			}
			*ref = kind + ":" + strconv.FormatInt(id, 10)
		case "memory":
			id, err := strconv.ParseInt(key, 10, 64)
			if err != nil || id < 1 || strings.Trim(key, "0123456789") != "" {
				return &store.ValidationError{Field: "ref", Message: "expected memory:positive number"}
			}
			canonical := "memory:" + strconv.FormatInt(id, 10)
			if _, err = a.st.GetMemory(ctx, canonical); errors.Is(err, store.ErrNotFound) {
				return &store.ValidationError{Field: "ref", Message: "memory not found"}
			} else if err != nil {
				return err
			}
			*ref = canonical
		case "watch":
			repo, err := ghread.ValidRepo(key)
			if err != nil {
				return err
			}
			if _, err = a.st.GetMemory(ctx, "watch:"+repo); errors.Is(err, store.ErrNotFound) {
				return &store.ValidationError{Field: "ref", Message: "watch not found"}
			} else if err != nil {
				return err
			}
			*ref = "watch:" + repo
		default:
			return &store.ValidationError{Field: "ref", Message: "unknown kind"}
		}
	}
	return a.record(ctx, a.st.SaveLink(ctx, l), "Saved", "link", l.From+" to "+l.To)
}

// scrubMemoryInput scrubs the free text an agent sends, before it is
// stored. Types, scopes and keys are validated identifiers.
func scrubMemoryInput(in store.MemoryInput) store.MemoryInput {
	in.Title, in.Body, in.Rationale = redact.Scrub(in.Title), redact.Scrub(in.Body), redact.Scrub(in.Rationale)
	in.Source, in.RevisitWhen = redact.Scrub(in.Source), redact.Scrub(in.RevisitWhen)
	return in
}

// The memory writes record their events in the store, in the same
// transaction as the change.

func (a *API) SaveMemory(ctx context.Context, in store.MemoryInput) (store.Memory, error) {
	return a.st.SaveMemory(ctx, scrubMemoryInput(in))
}

func (a *API) SetMemoryScopes(ctx context.Context, id int64, scopes []store.MemoryScope) (store.Memory, error) {
	return a.st.SetMemoryScopes(ctx, id, scopes)
}

func (a *API) RetireMemory(ctx context.Context, id int64, reason string) (store.Memory, error) {
	return a.st.RetireMemory(ctx, id, redact.Scrub(reason))
}

// SupersedeMemory returns the replacement.
func (a *API) SupersedeMemory(ctx context.Context, id int64, in store.MemoryInput, reason string) (store.Memory, error) {
	return a.st.SupersedeMemory(ctx, id, scrubMemoryInput(in), redact.Scrub(reason))
}

func (a *API) PromoteMemory(ctx context.Context, id int64, initiative, reason string) (store.Memory, error) {
	// The key is a foreign key, so it can't be scrubbed: one that looks like
	// a credential is refused instead of stored.
	if redact.Scrub(initiative) != initiative {
		return store.Memory{}, &store.ValidationError{Field: "initiative", Message: "the key looks like a credential; rename the initiative first"}
	}
	return a.st.PromoteMemory(ctx, id, initiative, redact.Scrub(reason))
}

func (a *API) SaveWatch(ctx context.Context, in store.WatchInput) (store.Watch, error) {
	w, err := a.st.SaveWatch(ctx, in)
	err = a.record(ctx, err, "Saved", "watch", w.Repo)
	if err == nil && w.Enabled && a.col != nil {
		go func() {
			// The tool request ends before the first collection finishes.
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
			defer cancel()
			if _, err := a.col.Refresh(bg, w.Repo); err != nil && a.log != nil {
				a.log.Warn("initial watch refresh failed")
			}
		}()
	}
	return w, err
}

func (a *API) PauseWatch(ctx context.Context, repo string, paused bool) error {
	repo, err := ghread.ValidRepo(repo)
	if err != nil {
		return err
	}
	if _, err = a.st.GetMemory(ctx, "watch:"+repo); err != nil {
		return err
	}
	_, err = a.st.SaveWatch(ctx, store.WatchInput{Repo: repo, Enabled: new(!paused)})
	verb := "Resumed"
	if paused {
		verb = "Paused"
	}
	return a.record(ctx, err, verb, "watch", repo)
}

func (a *API) Findings(ctx context.Context, repo, status string) ([]store.Finding, error) {
	if repo != "" {
		var err error
		repo, err = ghread.ValidRepo(repo)
		if err != nil {
			return nil, err
		}
	}
	return a.st.Findings(ctx, repo, status)
}

func (a *API) Plans(ctx context.Context, status string) ([]store.Plan, error) {
	return a.st.Plans(ctx, status)
}

func (a *API) Watches(ctx context.Context) ([]store.Watch, error) { return a.st.Watches(ctx) }
func (a *API) LatestSnapshot(ctx context.Context, repo string) (store.Snapshot, []store.SnapshotItem, bool, error) {
	repo, err := ghread.ValidRepo(repo)
	if err != nil {
		return store.Snapshot{}, nil, false, err
	}
	return a.st.LatestSnapshot(ctx, repo)
}

func (a *API) SearchMemory(ctx context.Context, query string, limit int) ([]store.MemoryHit, error) {
	return a.st.SearchMemory(ctx, query, limit)
}

// Repository reads a registered repository's attributes and groups. Agents
// can read them; only the owner sets them, on the dashboard.
// SaveGroup creates or updates a group. The store records the event.
func (a *API) SaveGroup(ctx context.Context, in store.GroupInput) (store.Group, error) {
	in.Title, in.Purpose = redact.Scrub(in.Title), redact.Scrub(in.Purpose)
	return a.st.SaveGroup(ctx, in)
}

// Groups lists every group with its members.
func (a *API) Groups(ctx context.Context) ([]store.Group, error) { return a.st.Groups(ctx) }

// SetGroupMembers replaces a group's members. The store records the event.
func (a *API) SetGroupMembers(ctx context.Context, group string, repos []string) (store.Group, error) {
	return a.st.SetGroupMembers(ctx, group, repos)
}

// RepositoryView is a repository with the memories that apply to it.
type RepositoryView struct {
	store.Repository
	Applies []store.AppliedMemory `json:"applies"`
}

// Repository returns a registered repository's attributes and groups, and
// what applies to it: its own memories, its groups' and the org's, each
// with the routes by which it applies.
func (a *API) Repository(ctx context.Context, repo string) (RepositoryView, error) {
	r, applies, err := a.st.RepositoryWithMemories(ctx, repo)
	if err != nil {
		return RepositoryView{}, err
	}
	return RepositoryView{r, applies}, nil
}

func (a *API) GetMemory(ctx context.Context, ref string) (any, error) {
	rec, err := a.st.GetMemory(ctx, ref)
	if err != nil {
		return nil, err
	}
	return a.withLinks(ctx, rec)
}
