package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/redact"
	"github.com/bketelsen/frosty/internal/store"
)

type searchInput struct {
	paging
	Query string `json:"query" jsonschema:"Text to find in memory"`
	Limit int    `json:"limit,omitempty" jsonschema:"Maximum hits, default 30"`
}

type refInput struct {
	paging
	Ref string `json:"ref" jsonschema:"finding:key, initiative:key, milestone:key, note:id or watch:owner/repo"`
}

type repositoryInput struct {
	Repo string `json:"repo" jsonschema:"owner/repo"`
}

type findingFilter struct {
	paging
	Repo   string `json:"repo,omitempty" jsonschema:"Filter by owner/repo"`
	Status string `json:"status,omitempty" jsonschema:"Filter by finding status"`
}

type planFilter struct {
	paging
	Status string `json:"status,omitempty" jsonschema:"Filter by initiative status"`
}

type snapshotInput struct {
	paging
	Repo string `json:"repo" jsonschema:"Watched owner/repo"`
}

type deferInput struct {
	Key         string `json:"key" jsonschema:"Finding key"`
	Reason      string `json:"reason" jsonschema:"Why this should wait"`
	RevisitWhen string `json:"revisit_when" jsonschema:"Concrete condition for reconsideration"`
}

type resolveInput struct {
	Key        string `json:"key" jsonschema:"Finding key"`
	Status     string `json:"status" jsonschema:"resolved or dismissed"`
	Resolution string `json:"resolution" jsonschema:"What happened"`
}

type linkInput struct {
	From     string `json:"from" jsonschema:"Source reference, kind:value"`
	To       string `json:"to" jsonschema:"Target reference, kind:value"`
	Relation string `json:"relation,omitempty" jsonschema:"How they are related"`
	URL      string `json:"url,omitempty" jsonschema:"Supporting URL"`
}

type pauseInput struct {
	Repo   string `json:"repo" jsonschema:"Watched owner/repo"`
	Paused bool   `json:"paused" jsonschema:"True to pause, false to resume"`
}

func jsonResult(page int) func(any, error) (string, error) {
	return func(v any, err error) (string, error) {
		if err != nil {
			return "", err
		}
		data, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		text, more := chunk(redact.Scrub(string(data)), page, 59000, false)
		if more {
			text += nextPage(max(1, page))
		}
		return text, nil
	}
}

func save[I, O any](srv *mcp.Server, name, desc string, fn func(context.Context, I) (O, error)) {
	add(srv, name, desc, func(ctx context.Context, in I) (string, error) {
		v, err := fn(ctx, in)
		if err != nil {
			return "", err
		}
		// A write must never need to be repeated to retrieve another page.
		data, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		if len(data) > 59000 {
			return "Saved. Use get_memory or list_watches to read the record.", nil
		}
		return redact.Scrub(string(data)), nil
	})
}

func memoryTools(s *mcp.Server, a *agentapi.API) {
	add(s, "status", "Show service version and memory counts.", func(ctx context.Context, _ struct{}) (string, error) { return jsonResult(1)(a.Status(ctx)) })
	add(s, "search_memory", "Search findings, initiatives, milestones and notes.", func(ctx context.Context, in searchInput) (string, error) {
		return jsonResult(in.Page)(a.SearchMemory(ctx, in.Query, in.Limit))
	})
	add(s, "get_memory", "Read a memory record by reference.", func(ctx context.Context, in refInput) (string, error) {
		return jsonResult(in.Page)(a.GetMemory(ctx, in.Ref))
	})
	add(s, "get_repository", "Read a repository's purpose, criticality, lifecycle, priority and groups. Brian sets these on the dashboard; agents cannot.", func(ctx context.Context, in repositoryInput) (string, error) {
		repo, err := a.Repository(ctx, in.Repo)
		if err != nil {
			return "", err
		}
		// Scrub each value and then marshal. A pass over the serialized text
		// can cut a line short or eat the backslash of an escaped quote.
		repo.FullName, repo.Purpose = redact.Scrub(repo.FullName), redact.Scrub(repo.Purpose)
		repo.Criticality, repo.Lifecycle, repo.Priority = redact.Scrub(repo.Criticality), redact.Scrub(repo.Lifecycle), redact.Scrub(repo.Priority)
		for i, g := range repo.Groups {
			repo.Groups[i] = redact.Scrub(g)
		}
		data, err := json.Marshal(repo)
		return string(data), err
	})
	add(s, "list_findings", "List findings, newest first.", func(ctx context.Context, in findingFilter) (string, error) {
		return jsonResult(in.Page)(a.FindingsWithLinks(ctx, in.Repo, in.Status))
	})
	add(s, "list_plans", "List initiatives with milestones and linked work.", func(ctx context.Context, in planFilter) (string, error) {
		return jsonResult(in.Page)(a.Plans(ctx, in.Status))
	})
	add(s, "list_watches", "Show watches, collection errors and attention.", func(ctx context.Context, in paging) (string, error) { return jsonResult(in.Page)(a.Watches(ctx)) })
	add(s, "get_snapshot", "Inspect the latest watch snapshot.", func(ctx context.Context, in snapshotInput) (string, error) {
		snap, items, ok, err := a.LatestSnapshot(ctx, in.Repo)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", store.ErrNotFound
		}
		data, err := json.Marshal(map[string]any{"snapshot": snap, "items": items})
		if err != nil {
			return "", err
		}
		clean, _, err := redact.ScrubJSON(data)
		if err != nil {
			return "", err
		}
		wrapped := redact.Untrusted("github:"+strings.ToLower(in.Repo)+"/snapshot", clean)
		text, more, err := evidencePage(wrapped, in.Page, nil)
		if more {
			text += nextPage(max(1, in.Page))
		}
		return text, err
	})
	save(s, "save_finding", "Create or update a finding. Use defer_finding to defer.", a.SaveFinding)
	add(s, "defer_finding", "Defer a finding with a reason and revisit condition.", func(ctx context.Context, in deferInput) (string, error) {
		return "Deferred.", a.DeferFinding(ctx, in.Key, in.Reason, in.RevisitWhen)
	})
	add(s, "resolve_finding", "Resolve or dismiss a finding.", func(ctx context.Context, in resolveInput) (string, error) {
		return "Recorded.", a.ResolveFinding(ctx, in.Key, in.Status, in.Resolution)
	})
	save(s, "save_initiative", "Record an outcome with a summary and done-when condition.", a.SaveInitiative)
	save(s, "save_milestone", "Record an initiative milestone and its acceptance criteria.", a.SaveMilestone)
	add(s, "link", "Link two references. Kinds: finding:<key>, initiative:<key>, milestone:<key>, note:<id>, url:<url>, pr:owner/repo#n, issue:owner/repo#n, task:<id>, batch:<id> (task and batch must exist) and watch:owner/repo (must be watched).", func(ctx context.Context, in linkInput) (string, error) {
		return "Linked.", a.Link(ctx, store.Link{From: in.From, To: in.To, Relation: in.Relation, URL: in.URL})
	})
	save(s, "save_note", "Create or update a note with provenance.", a.SaveNote)
	save(s, "save_watch", "Save a repository watch and refresh it when enabled.", a.SaveWatch)
	add(s, "pause_watch", "Pause or resume a watch.", func(ctx context.Context, in pauseInput) (string, error) {
		return "Updated.", a.PauseWatch(ctx, in.Repo, in.Paused)
	})
}
