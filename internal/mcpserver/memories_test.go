package mcpserver

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/store"
)

func memoryServer(t *testing.T) (*store.Store, *mcp.ClientSession) {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, connectTo(t, New(agentapi.New(st, reader{}, nil, "test", nil), "test", nil))
}

func decodeMemory(t *testing.T, text string) store.Memory {
	t.Helper()
	var m store.Memory
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		t.Fatalf("invalid memory JSON %q: %v", text, err)
	}
	return m
}

var orgOnly = []any{map[string]any{"kind": "org"}}

func TestMemoryToolsLifecycle(t *testing.T) {
	st, cs := memoryServer(t)
	if _, err := st.SaveInitiative(t.Context(), store.InitiativeInput{Key: "dash", Title: "Dashboard", Summary: "See it all.", DoneWhen: "Used daily."}); err != nil {
		t.Fatal(err)
	}
	saved := decodeMemory(t, call(t, cs, "save_memory", map[string]any{
		"type": "fact", "title": "Go 1.24", "body": "go.mod says so", "source": "go.mod", "scopes": []any{map[string]any{"kind": "repository", "repo": "O/App"}},
	}, false))
	if saved.ID != 1 || saved.Status != "active" || len(saved.Scopes) != 1 || saved.Scopes[0].Repo != "o/app" {
		t.Fatalf("save_memory = %+v", saved)
	}
	call(t, cs, "save_memory", map[string]any{"type": "rumour", "title": "t", "source": "s", "scopes": orgOnly}, true)
	call(t, cs, "save_memory", map[string]any{"type": "fact", "title": "t", "source": "s"}, true)

	rescoped := decodeMemory(t, call(t, cs, "set_memory_scopes", map[string]any{"id": 1, "scopes": orgOnly}, false))
	if len(rescoped.Scopes) != 1 || rescoped.Scopes[0].Kind != "org" {
		t.Fatalf("set_memory_scopes = %+v", rescoped)
	}
	call(t, cs, "set_memory_scopes", map[string]any{"id": 1, "scopes": []any{}}, true)

	repl := decodeMemory(t, call(t, cs, "supersede_memory", map[string]any{
		"id": 1, "memory": map[string]any{"type": "fact", "title": "Go 1.25", "source": "go.mod"}, "reason": "upgraded",
	}, false))
	if repl.ID != 2 || repl.Title != "Go 1.25" || len(repl.Scopes) != 1 || repl.Scopes[0].Kind != "org" {
		t.Fatalf("supersede_memory = %+v", repl)
	}
	old, err := st.Memory(t.Context(), 1)
	if err != nil || old.Status != "superseded" || old.SupersededBy != 2 {
		t.Fatalf("superseded memory = %+v, %v", old, err)
	}
	call(t, cs, "supersede_memory", map[string]any{"id": 1, "memory": map[string]any{"type": "fact", "title": "x", "source": "s"}}, true)

	promoted := decodeMemory(t, call(t, cs, "promote_memory", map[string]any{"id": 2, "initiative": "dash"}, false))
	if promoted.Status != "promoted" || promoted.PromotedTo != "dash" {
		t.Fatalf("promote_memory = %+v", promoted)
	}
	call(t, cs, "promote_memory", map[string]any{"id": 2, "initiative": "dash"}, true)

	third := decodeMemory(t, call(t, cs, "save_memory", map[string]any{"type": "question", "title": "Why?", "source": "s", "scopes": orgOnly}, false))
	call(t, cs, "retire_memory", map[string]any{"id": third.ID, "reason": ""}, true)
	retired := decodeMemory(t, call(t, cs, "retire_memory", map[string]any{"id": third.ID, "reason": "answered"}, false))
	if retired.Status != "retired" || retired.EndedReason != "answered" {
		t.Fatalf("retire_memory = %+v", retired)
	}

	var hits []store.MemoryHit
	if err := json.Unmarshal([]byte(call(t, cs, "search_memory", map[string]any{"query": "go.mod"}, false)), &hits); err != nil || len(hits) != 2 {
		t.Fatalf("search_memory = %+v, %v", hits, err)
	}
}

func TestMemoryResultsStayValidJSONWhenScrubbed(t *testing.T) {
	st, cs := memoryServer(t)
	for _, body := range []string{"Parse Cookie: headers", `Handle password=""`} {
		m := decodeMemory(t, call(t, cs, "save_memory", map[string]any{"type": "fact", "title": "Scrub", "body": body, "source": "s", "scopes": orgOnly}, false))
		if m.Title != "Scrub" || m.Status != "active" {
			t.Fatalf("save_memory with %q = %+v", body, m)
		}
	}
	if _, _, err := st.AddRepository(t.Context(), "o/app"); err != nil {
		t.Fatal(err)
	}
	var view agentapi.RepositoryView
	if err := json.Unmarshal([]byte(call(t, cs, "get_repository", map[string]any{"repo": "o/app"}, false)), &view); err != nil {
		t.Fatalf("get_repository returned invalid JSON: %v", err)
	}
	if len(view.Applies) != 2 {
		t.Fatalf("applies = %+v", view.Applies)
	}
}

func TestGetRepositoryReturnsWhatApplies(t *testing.T) {
	st, cs := memoryServer(t)
	ctx := t.Context()
	if _, _, err := st.AddRepository(ctx, "o/app"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveGroup(ctx, store.GroupInput{Key: "go-apps", Title: "Go apps"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRepositoryGroups(ctx, "o/app", []string{"go-apps"}); err != nil {
		t.Fatal(err)
	}
	for _, in := range []store.MemoryInput{
		{Type: "fact", Title: "org fact", Source: "s", Scopes: []store.MemoryScope{{Kind: "org"}}},
		{Type: "decision", Title: "group decision", Source: "Brian", Scopes: []store.MemoryScope{{Kind: "group", Group: "go-apps"}}},
		{Type: "fact", Title: "elsewhere", Source: "s", Scopes: []store.MemoryScope{{Kind: "repository", Repo: "o/other"}}},
	} {
		if _, err := st.SaveMemory(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	var view agentapi.RepositoryView
	if err := json.Unmarshal([]byte(call(t, cs, "get_repository", map[string]any{"repo": "o/app"}, false)), &view); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range view.Applies {
		var via []string
		for _, v := range a.Via {
			via = append(via, v.Kind+":"+v.Group+v.Repo)
		}
		got = append(got, a.Title+" via "+strings.Join(via, ","))
	}
	want := "group decision via group:go-apps|org fact via org:"
	if strings.Join(got, "|") != want || view.FullName != "o/app" || len(view.Groups) != 1 {
		t.Fatalf("get_repository applies = %q, want %q (view %+v)", got, want, view)
	}
}
