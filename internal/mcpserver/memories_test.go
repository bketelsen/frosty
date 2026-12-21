package mcpserver

import (
	"encoding/json"
	"fmt"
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

func TestGroupTools(t *testing.T) {
	st, cs := memoryServer(t)
	var g store.Group
	if err := json.Unmarshal([]byte(call(t, cs, "save_group", map[string]any{"key": "gui-apps", "title": "GUI apps", "purpose": "Desktop apps"}, false)), &g); err != nil || g.Key != "gui-apps" || g.Title != "GUI apps" {
		t.Fatalf("save_group = %+v, %v", g, err)
	}
	call(t, cs, "save_group", map[string]any{"key": "Not A Key", "title": "x", "purpose": ""}, true)
	// Saving replaces the purpose, so leaving it out is refused rather than
	// clearing it.
	call(t, cs, "save_group", map[string]any{"key": "gui-apps", "title": "Desktop apps"}, true)
	if err := json.Unmarshal([]byte(call(t, cs, "list_groups", nil, false)), &[]store.Group{}); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(call(t, cs, "set_group_members", map[string]any{"group": "gui-apps", "repos": []any{"Frostyard/Chairlift", "frostyard/lodge"}}, false)), &g); err != nil {
		t.Fatal(err)
	}
	if strings.Join(g.Members, ",") != "frostyard/chairlift,frostyard/lodge" {
		t.Fatalf("set_group_members = %+v", g)
	}
	call(t, cs, "set_group_members", map[string]any{"group": "missing", "repos": []any{"o/r"}}, true)
	call(t, cs, "set_group_members", map[string]any{"group": "gui-apps", "repos": nil}, true)
	repo, err := st.Repository(t.Context(), "frostyard/lodge")
	if err != nil || strings.Join(repo.Groups, ",") != "gui-apps" {
		t.Fatalf("frostyard/lodge after set_group_members = %+v, %v", repo, err)
	}
	if err := json.Unmarshal([]byte(call(t, cs, "set_group_members", map[string]any{"group": "gui-apps", "repos": []any{}}, false)), &g); err != nil || len(g.Members) != 0 {
		t.Fatalf("emptying the group = %+v, %v", g, err)
	}
}

func TestMemoryReadsStayValidJSONWhenScrubbed(t *testing.T) {
	st, cs := memoryServer(t)
	// Stored text can hold what an agent's write would scrub: a migrated note,
	// or the owner's own words.
	if _, err := st.SaveMemory(t.Context(), store.MemoryInput{Type: "fact", Title: "Headers", Rationale: "Parse Cookie: headers", Source: "s", Scopes: []store.MemoryScope{{Kind: "org"}}}); err != nil {
		t.Fatal(err)
	}
	call(t, cs, "save_finding", map[string]any{"repo": "a/b", "key": "f1", "title": "Bug", "problem": "Parse Cookie: headers"}, false)
	for _, ref := range []string{"memory:1", "finding:f1"} {
		var v map[string]any
		if err := json.Unmarshal([]byte(call(t, cs, "get_memory", map[string]any{"ref": ref}, false)), &v); err != nil {
			t.Fatalf("get_memory %s returned invalid JSON: %v", ref, err)
		}
		if v["title"] == nil || v["scopes"] == nil {
			t.Fatalf("get_memory %s lost fields: %v", ref, v)
		}
	}
	var hits []store.MemoryHit
	if err := json.Unmarshal([]byte(call(t, cs, "search_memory", map[string]any{"query": "Cookie"}, false)), &hits); err != nil || len(hits) != 2 {
		t.Fatalf("search_memory = %+v, %v", hits, err)
	}
}

func TestMemoryWriteScrubsBeforeStoring(t *testing.T) {
	st, cs := memoryServer(t)
	call(t, cs, "save_memory", map[string]any{"type": "fact", "title": "Auth", "body": "send password=hunter2 to log in", "source": "s", "scopes": orgOnly}, false)
	m, err := st.Memory(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(m.Body, "hunter2") {
		t.Fatalf("stored body = %q", m.Body)
	}
}

func TestLargeMemoryWriteIsAcknowledged(t *testing.T) {
	st, cs := memoryServer(t)
	got := call(t, cs, "save_memory", map[string]any{"type": "fact", "title": "Big", "body": strings.Repeat("word ", 13000), "source": "s", "scopes": orgOnly}, false)
	if got != "Recorded memory 1. Read it with get_memory memory:1." {
		t.Fatalf("save_memory of a large body = %.200q", got)
	}
	if m, err := st.Memory(t.Context(), 1); err != nil || m.Title != "Big" {
		t.Fatalf("the large memory wasn't stored: %v", err)
	}
}

func TestGetRepositoryPages(t *testing.T) {
	st, cs := memoryServer(t)
	ctx := t.Context()
	if _, _, err := st.AddRepository(ctx, "o/app"); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := st.SaveMemory(ctx, store.MemoryInput{Type: "fact", Title: "big " + string(rune('a'+i)), Body: strings.Repeat("word ", 6000), Source: "s", Scopes: []store.MemoryScope{{Kind: "org"}}}); err != nil {
			t.Fatal(err)
		}
	}
	first := call(t, cs, "get_repository", map[string]any{"repo": "o/app"}, false)
	if !strings.Contains(first, "call again with page=2") || !strings.Contains(first, `"full_name":"o/app"`) {
		t.Fatalf("page 1 = %.300q", first)
	}
	second := call(t, cs, "get_repository", map[string]any{"repo": "o/app", "page": 2}, false)
	if second == "" || second == first {
		t.Fatal("page 2 is empty or repeats page 1")
	}
}

func TestListGroupsAndLargeGroupAck(t *testing.T) {
	_, cs := memoryServer(t)
	call(t, cs, "save_group", map[string]any{"key": "gui-apps", "title": "GUI apps", "purpose": ""}, false)
	call(t, cs, "set_group_members", map[string]any{"group": "gui-apps", "repos": []any{"o/a", "o/b"}}, false)
	var groups []store.Group
	if err := json.Unmarshal([]byte(call(t, cs, "list_groups", nil, false)), &groups); err != nil || len(groups) != 1 || len(groups[0].Members) != 2 {
		t.Fatalf("list_groups = %+v, %v", groups, err)
	}
	big := store.Group{Key: "big", Members: make([]string, 3000)}
	for i := range big.Members {
		big.Members[i] = fmt.Sprintf("owner/repository-%04d", i)
	}
	got, err := groupResult(big, nil)
	if err != nil || got != "Saved group big with 3000 members. Read it with list_groups." {
		t.Fatalf("groupResult(large) = %.120q, %v", got, err)
	}
}

func TestPromoteRefusesACredentialShapedInitiativeKey(t *testing.T) {
	st, cs := memoryServer(t)
	ctx := t.Context()
	if _, err := st.SaveInitiative(ctx, store.InitiativeInput{Key: "password=example", Title: "T", Summary: "S.", DoneWhen: "D."}); err != nil {
		t.Fatal(err)
	}
	call(t, cs, "save_memory", map[string]any{"type": "question", "title": "Q", "source": "s", "scopes": orgOnly}, false)
	call(t, cs, "promote_memory", map[string]any{"id": 1, "initiative": "password=example"}, true)
	if m, err := st.Memory(ctx, 1); err != nil || m.Status != "active" {
		t.Fatalf("memory after a refused promotion = %+v, %v", m, err)
	}
}
