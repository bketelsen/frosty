package agentapi

import (
	"context"
	"strconv"

	"github.com/bketelsen/frosty/internal/store"
)

// Records returned over MCP carry the links that start or end at them.
type FindingWithLinks struct {
	store.Finding
	Links []store.Link `json:"links"`
}

type MilestoneWithLinks struct {
	store.Milestone
	Links []store.Link `json:"links"`
}

type MemoryWithLinks struct {
	store.Memory
	Links []store.Link `json:"links"`
}

type WatchWithLinks struct {
	store.Watch
	Links []store.Link `json:"links"`
}

// memoryRef builds the canonical ref of a record returned by store.GetMemory.
func memoryRef(rec any) (string, bool) {
	switch r := rec.(type) {
	case store.Finding:
		return "finding:" + r.Key, true
	case store.Milestone:
		return "milestone:" + r.Key, true
	case store.Memory:
		return "memory:" + strconv.FormatInt(r.ID, 10), true
	case store.Watch:
		return "watch:" + r.Repo, true
	}
	return "", false
}

func (a *API) linksFor(ctx context.Context, ref string) ([]store.Link, error) {
	links, err := a.st.LinksFor(ctx, ref)
	if links == nil {
		links = []store.Link{}
	}
	return links, err
}

func (a *API) withLinks(ctx context.Context, rec any) (any, error) {
	ref, ok := memoryRef(rec)
	if !ok {
		return rec, nil
	}
	links, err := a.linksFor(ctx, ref)
	if err != nil {
		return nil, err
	}
	switch r := rec.(type) {
	case store.Finding:
		return FindingWithLinks{r, links}, nil
	case store.Milestone:
		return MilestoneWithLinks{r, links}, nil
	case store.Memory:
		return MemoryWithLinks{r, links}, nil
	default:
		return WatchWithLinks{rec.(store.Watch), links}, nil
	}
}

// FindingsWithLinks lists findings, each with its own links.
func (a *API) FindingsWithLinks(ctx context.Context, repo, status string) ([]FindingWithLinks, error) {
	fs, err := a.Findings(ctx, repo, status)
	if err != nil {
		return nil, err
	}
	out := make([]FindingWithLinks, 0, len(fs))
	for _, f := range fs {
		links, err := a.linksFor(ctx, "finding:"+f.Key)
		if err != nil {
			return nil, err
		}
		out = append(out, FindingWithLinks{f, links})
	}
	return out, nil
}
