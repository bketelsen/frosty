package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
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
	Ref string `json:"ref" jsonschema:"finding:key, initiative:key, milestone:key, memory:id or watch:owner/repo"`
}

type repositoryInput struct {
	paging
	Repo string `json:"repo" jsonschema:"owner/repo"`
}

type groupMembersInput struct {
	Group string   `json:"group" jsonschema:"Group key"`
	Repos []string `json:"repos" jsonschema:"Every member, as owner/name; send [] to empty the group"`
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
	Key        string   `json:"key" jsonschema:"Finding key"`
	Status     string   `json:"status" jsonschema:"resolved or dismissed"`
	Resolution string   `json:"resolution" jsonschema:"What happened"`
	FixedBy    []string `json:"fixed_by,omitempty" jsonschema:"The PRs that fixed it, as owner/repo#N, including PRs Frosty didn't open. Adds to those already recorded"`
}

type findingScopesInput struct {
	Key    string              `json:"key" jsonschema:"Finding key"`
	Scopes []store.MemoryScope `json:"scopes" jsonschema:"Where it applies: one org scope, or groups and repositories"`
}

type retireInput struct {
	ID     int64  `json:"id" jsonschema:"Memory ID"`
	Reason string `json:"reason" jsonschema:"Why it no longer holds"`
}

type supersedeInput struct {
	ID     int64             `json:"id" jsonschema:"ID of the memory to replace"`
	Memory store.MemoryInput `json:"memory" jsonschema:"The replacement. Omit scopes to keep the old memory's."`
	Reason string            `json:"reason,omitempty" jsonschema:"Why it changed"`
}

type promoteInput struct {
	ID         int64  `json:"id" jsonschema:"Memory ID"`
	Initiative string `json:"initiative" jsonschema:"Key of the initiative that carries it out"`
	Reason     string `json:"reason,omitempty" jsonschema:"Why"`
}

type scopesInput struct {
	ID     int64               `json:"id" jsonschema:"Memory ID"`
	Scopes []store.MemoryScope `json:"scopes" jsonschema:"Where it applies: one org scope, or groups and repositories"`
}

type pauseInput struct {
	Repo   string `json:"repo" jsonschema:"Watched owner/repo"`
	Paused bool   `json:"paused" jsonschema:"True to pause, false to resume"`
}

// cleanJSON marshals one of Frosty's records and scrubs each string value.
func cleanJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return redact.ScrubValues(data)
}

func jsonResult(page int) func(any, error) (string, error) {
	return func(v any, err error) (string, error) {
		if err != nil {
			return "", err
		}
		clean, err := cleanJSON(v)
		if err != nil {
			return "", err
		}
		text, more := chunk(clean, page, 59000, false)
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
		clean, err := cleanJSON(v)
		if err != nil {
			return "", err
		}
		if len(clean) > 59000 {
			return "Saved. Use get_memory or list_watches to read the record.", nil
		}
		return clean, nil
	})
}

// memoryResult returns a written memory. The write has committed, so a
// result too large for one page is acknowledged rather than failed: a retry
// would repeat the write.
func memoryResult(m store.Memory, err error) (string, error) {
	if err != nil {
		return "", err
	}
	clean, err := cleanJSON(m)
	if err != nil {
		return "", err
	}
	if len(clean) > 59000 {
		return fmt.Sprintf("Recorded memory %d. Read it with get_memory memory:%d.", m.ID, m.ID), nil
	}
	return clean, nil
}

// groupResult returns a written group, or, when it is too large for one
// page, an acknowledgement: the write has committed, and a retry would
// repeat it.
func groupResult(g store.Group, err error) (string, error) {
	if err != nil {
		return "", err
	}
	clean, err := cleanJSON(g)
	if err != nil {
		return "", err
	}
	if len(clean) > 59000 {
		return fmt.Sprintf("Saved group %s with %d members. Read it with list_groups.", redact.Scrub(g.Key), len(g.Members)), nil
	}
	return clean, nil
}

func memoryTools(s *mcp.Server, a *agentapi.API) {
	add(s, "status", "Show service version and memory counts.", func(ctx context.Context, _ struct{}) (string, error) { return jsonResult(1)(a.Status(ctx)) })
	add(s, "search_memory", "Search findings, initiatives, milestones and memories.", func(ctx context.Context, in searchInput) (string, error) {
		return jsonResult(in.Page)(a.SearchMemory(ctx, in.Query, in.Limit))
	})
	add(s, "get_memory", "Read a memory record by reference.", func(ctx context.Context, in refInput) (string, error) {
		return jsonResult(in.Page)(a.GetMemory(ctx, in.Ref))
	})
	add(s, "get_repository", "Read a repository's purpose, criticality, lifecycle, priority and groups, and the memories that apply to it: its own, its groups' and the org's, each with how it applies. Call it first when triaging, planning or specifying anything for a repository. Only Brian sets the attributes, on the dashboard; agents manage groups with save_group and set_group_members.", func(ctx context.Context, in repositoryInput) (string, error) {
		return jsonResult(in.Page)(a.Repository(ctx, in.Repo))
	})
	add(s, "list_findings", "List findings, newest first.", func(ctx context.Context, in findingFilter) (string, error) {
		return jsonResult(in.Page)(a.Findings(ctx, in.Repo, in.Status))
	})
	add(s, "list_plans", "List initiatives with their scopes and blocking findings, and their milestones with prerequisites.", func(ctx context.Context, in planFilter) (string, error) {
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
	save(s, "save_finding", "Create or update a finding, scoped like a memory; repo is shorthand for one repository scope. Use defer_finding to defer.", a.SaveFinding)
	add(s, "defer_finding", "Defer a finding with a reason and revisit condition.", func(ctx context.Context, in deferInput) (string, error) {
		return "Deferred.", a.DeferFinding(ctx, in.Key, in.Reason, in.RevisitWhen)
	})
	add(s, "resolve_finding", "Resolve or dismiss a finding, with the PRs that fixed it.", func(ctx context.Context, in resolveInput) (string, error) {
		return "Recorded.", a.ResolveFinding(ctx, in.Key, in.Status, in.Resolution, in.FixedBy)
	})
	save(s, "set_finding_scopes", "Correct where a finding applies.", func(ctx context.Context, in findingScopesInput) (store.Finding, error) {
		return a.SetFindingScopes(ctx, in.Key, in.Scopes)
	})
	save(s, "save_initiative", "Record an outcome with a summary and done-when condition, optionally scoped, with the findings that block it.", a.SaveInitiative)
	save(s, "save_milestone", "Record an initiative milestone, its acceptance criteria and the milestones it needs first.", a.SaveMilestone)
	add(s, "save_memory", "Record a memory. Decisions, principles and goals come only from Brian's explicit words, and source says when and where he said them; anyone may record questions, aspirations and facts. Scope it to the org, or to groups and repositories.", func(ctx context.Context, in store.MemoryInput) (string, error) {
		return memoryResult(a.SaveMemory(ctx, in))
	})
	add(s, "supersede_memory", "Replace a memory with a new one when what it says has changed. The old one stays as history, pointing to the new one.", func(ctx context.Context, in supersedeInput) (string, error) {
		return memoryResult(a.SupersedeMemory(ctx, in.ID, in.Memory, in.Reason))
	})
	add(s, "retire_memory", "End a memory that no longer holds, with a reason.", func(ctx context.Context, in retireInput) (string, error) {
		return memoryResult(a.RetireMemory(ctx, in.ID, in.Reason))
	})
	add(s, "promote_memory", "End a memory by pointing it at the initiative that carries it out.", func(ctx context.Context, in promoteInput) (string, error) {
		return memoryResult(a.PromoteMemory(ctx, in.ID, in.Initiative, in.Reason))
	})
	add(s, "set_memory_scopes", "Correct where a memory applies without changing what it says.", func(ctx context.Context, in scopesInput) (string, error) {
		return memoryResult(a.SetMemoryScopes(ctx, in.ID, in.Scopes))
	})
	add(s, "list_groups", "List groups of repositories with their members.", func(ctx context.Context, in paging) (string, error) {
		return jsonResult(in.Page)(a.Groups(ctx))
	})
	add(s, "save_group", "Create a group of repositories, such as GUI apps or Go apps, or change its title and purpose. Check list_groups first.", func(ctx context.Context, in store.GroupInput) (string, error) {
		return groupResult(a.SaveGroup(ctx, in))
	})
	add(s, "set_group_members", "Set every member of a group. A repository Frosty hasn't seen is registered with unset attributes.", func(ctx context.Context, in groupMembersInput) (string, error) {
		if in.Repos == nil {
			return "", &store.ValidationError{Field: "repos", Message: "expected a list; send [] to empty the group"}
		}
		return groupResult(a.SetGroupMembers(ctx, in.Group, in.Repos))
	})
	save(s, "save_watch", "Save a repository watch and refresh it when enabled.", a.SaveWatch)
	add(s, "pause_watch", "Pause or resume a watch.", func(ctx context.Context, in pauseInput) (string, error) {
		return "Updated.", a.PauseWatch(ctx, in.Repo, in.Paused)
	})
}
