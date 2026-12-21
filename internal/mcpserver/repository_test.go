package mcpserver

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/store"
)

func TestGetRepositoryReadsAttributesAndGroups(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, _, err := st.AddRepository(ctx, "frostyard/chairlift"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRepositoryAttributes(ctx, "frostyard/chairlift", store.RepositoryAttributes{Purpose: "Desktop app", Criticality: "high", Lifecycle: "growing", Priority: "invest"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveGroup(ctx, store.GroupInput{Key: "gui-apps", Title: "GUI apps"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRepositoryGroups(ctx, "frostyard/chairlift", []string{"gui-apps"}); err != nil {
		t.Fatal(err)
	}
	cs := connectTo(t, New(agentapi.New(st, reader{}, nil, "test", nil), "test", nil))
	var got store.Repository
	if err := json.Unmarshal([]byte(call(t, cs, "get_repository", map[string]any{"repo": "Frostyard/Chairlift"}, false)), &got); err != nil {
		t.Fatal(err)
	}
	if got.FullName != "frostyard/chairlift" || got.Purpose != "Desktop app" || got.Criticality != "high" || got.Lifecycle != "growing" || got.Priority != "invest" || !slices.Equal(got.Groups, []string{"gui-apps"}) {
		t.Fatalf("get_repository = %+v", got)
	}
	// Scrubbing a value must not cut the JSON short: the cookie pattern runs
	// to the end of its line, and serialized JSON is one line.
	if err := st.SetRepositoryAttributes(ctx, "frostyard/chairlift", store.RepositoryAttributes{Purpose: "Parse Cookie: headers", Criticality: "high", Lifecycle: "growing", Priority: "invest"}); err != nil {
		t.Fatal(err)
	}
	got = store.Repository{}
	if err := json.Unmarshal([]byte(call(t, cs, "get_repository", map[string]any{"repo": "frostyard/chairlift"}, false)), &got); err != nil {
		t.Fatalf("get_repository returned invalid JSON: %v", err)
	}
	if strings.Contains(got.Purpose, "headers") || got.Priority != "invest" || !slices.Equal(got.Groups, []string{"gui-apps"}) {
		t.Fatalf("scrubbed get_repository = %+v", got)
	}
	// Nor may a pass over the serialized text eat the backslash of an
	// escaped quote.
	if err := st.SetRepositoryAttributes(ctx, "frostyard/chairlift", store.RepositoryAttributes{Purpose: `Handle password=""`, Criticality: "high", Lifecycle: "growing", Priority: "invest"}); err != nil {
		t.Fatal(err)
	}
	got = store.Repository{}
	if err := json.Unmarshal([]byte(call(t, cs, "get_repository", map[string]any{"repo": "frostyard/chairlift"}, false)), &got); err != nil {
		t.Fatalf("get_repository returned invalid JSON for an escaped quote: %v", err)
	}
	if got.Priority != "invest" || !slices.Equal(got.Groups, []string{"gui-apps"}) {
		t.Fatalf("get_repository with an escaped quote = %+v", got)
	}
	if !strings.Contains(call(t, cs, "get_repository", map[string]any{"repo": "frostyard/missing"}, true), "not found") {
		t.Error("unregistered repository is not reported as not found")
	}
}

// Only Brian sets repository attributes, on the dashboard.
func TestNoToolSetsRepositoryAttributes(t *testing.T) {
	cs := connect(t)
	result, err := cs.ListTools(t.Context(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range result.Tools {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var s struct {
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(schema, &s); err != nil {
			t.Fatal(err)
		}
		// Brian sets these on the dashboard. Agents may manage groups
		// (ADR-0028), but not a repository's attributes.
		for _, p := range []string{"criticality", "lifecycle", "priority"} {
			if _, ok := s.Properties[p]; ok {
				t.Errorf("%s takes %s", tool.Name, p)
			}
		}
	}
}
