package mcpserver

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type scopeRec struct {
	Kind  string `json:"kind"`
	Group string `json:"group,omitempty"`
	Repo  string `json:"repo,omitempty"`
}

type findingRec struct {
	Key     string     `json:"key"`
	Status  string     `json:"status"`
	Scopes  []scopeRec `json:"scopes"`
	FixedBy []string   `json:"fixed_by"`
}

func decode[T any](t *testing.T, text string) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	return v
}

func TestFindingScopeTools(t *testing.T) {
	c := connect(t)
	f := decode[findingRec](t, call(t, c, "save_finding", map[string]any{"repo": "a/b", "key": "f1", "title": "Bug", "problem": "Broken"}, false))
	if !reflect.DeepEqual(f.Scopes, []scopeRec{{Kind: "repository", Repo: "a/b"}}) {
		t.Fatalf("save_finding with repo: %+v", f)
	}
	call(t, c, "save_group", map[string]any{"key": "gui-apps", "title": "GUI apps", "purpose": ""}, false)
	g := decode[findingRec](t, call(t, c, "save_finding", map[string]any{"key": "f2", "title": "Bug", "problem": "Broken",
		"scopes": []any{map[string]any{"kind": "group", "group": "gui-apps"}}}, false))
	if !reflect.DeepEqual(g.Scopes, []scopeRec{{Kind: "group", Group: "gui-apps"}}) {
		t.Fatalf("save_finding with scopes: %+v", g)
	}
	call(t, c, "save_finding", map[string]any{"key": "f3", "title": "Bug", "problem": "Broken"}, true)
	f = decode[findingRec](t, call(t, c, "set_finding_scopes", map[string]any{"key": "f1", "scopes": []any{map[string]any{"kind": "repository", "repo": "C/D"}}}, false))
	if !reflect.DeepEqual(f.Scopes, []scopeRec{{Kind: "repository", Repo: "c/d"}}) {
		t.Fatalf("set_finding_scopes: %+v", f)
	}
	call(t, c, "set_finding_scopes", map[string]any{"key": "f1", "scopes": []any{}}, true)
	list := decode[[]findingRec](t, call(t, c, "list_findings", map[string]any{"repo": "C/D"}, false))
	if len(list) != 1 || list[0].Key != "f1" {
		t.Fatalf("list_findings(C/D): %+v", list)
	}
}

func TestRelationTools(t *testing.T) {
	c := connect(t)
	call(t, c, "save_finding", map[string]any{"repo": "a/b", "key": "f1", "title": "Bug", "problem": "Broken"}, false)
	call(t, c, "resolve_finding", map[string]any{"key": "f1", "status": "resolved", "resolution": "fixed", "fixed_by": []any{"nsl#142"}}, true)
	if f := decode[findingRec](t, call(t, c, "get_memory", map[string]any{"ref": "finding:f1"}, false)); f.Status != "open" || len(f.FixedBy) != 0 {
		t.Fatalf("a refused resolve changed the finding: %+v", f)
	}
	call(t, c, "resolve_finding", map[string]any{"key": "f1", "status": "resolved", "resolution": "fixed", "fixed_by": []any{"Frostyard/NSL#142"}}, false)
	if f := decode[findingRec](t, call(t, c, "get_memory", map[string]any{"ref": "finding:f1"}, false)); f.Status != "resolved" || !reflect.DeepEqual(f.FixedBy, []string{"frostyard/nsl#142"}) {
		t.Fatalf("get_memory finding: %+v", f)
	}

	call(t, c, "save_initiative", map[string]any{"key": "i", "title": "P", "summary": "S", "done_when": "d",
		"blocked_by": []any{"f1"}, "scopes": []any{map[string]any{"kind": "repository", "repo": "a/b"}}}, false)
	call(t, c, "save_initiative", map[string]any{"key": "i", "title": "P", "summary": "S", "done_when": "d", "blocked_by": []any{"nope"}}, true)
	call(t, c, "save_milestone", map[string]any{"key": "m1", "initiative": "i", "title": "One", "acceptance": "a"}, false)
	call(t, c, "save_milestone", map[string]any{"key": "m2", "initiative": "i", "title": "Two", "acceptance": "a", "prerequisites": []any{"m1"}}, false)
	call(t, c, "save_milestone", map[string]any{"key": "m3", "initiative": "i", "title": "Three", "acceptance": "a", "prerequisites": []any{"nope"}}, true)
	call(t, c, "save_milestone", map[string]any{"key": "m1", "initiative": "i", "title": "One", "acceptance": "a", "prerequisites": []any{"m2"}}, true)

	type plan struct {
		Initiative struct {
			Key       string     `json:"key"`
			BlockedBy []string   `json:"blocked_by"`
			Scopes    []scopeRec `json:"scopes"`
		} `json:"initiative"`
		Milestones []struct {
			Key           string   `json:"key"`
			Prerequisites []string `json:"prerequisites"`
		} `json:"milestones"`
	}
	text := call(t, c, "list_plans", nil, false)
	if strings.Contains(text, `"links"`) {
		t.Fatalf("list_plans still returns links: %s", text)
	}
	plans := decode[[]plan](t, text)
	if len(plans) != 1 || !reflect.DeepEqual(plans[0].Initiative.BlockedBy, []string{"f1"}) ||
		!reflect.DeepEqual(plans[0].Initiative.Scopes, []scopeRec{{Kind: "repository", Repo: "a/b"}}) ||
		len(plans[0].Milestones) != 2 || !reflect.DeepEqual(plans[0].Milestones[1].Prerequisites, []string{"m1"}) {
		t.Fatalf("list_plans: %s", text)
	}
	if text := call(t, c, "get_memory", map[string]any{"ref": "milestone:m2"}, false); !strings.Contains(text, `"prerequisites":["m1"]`) {
		t.Fatalf("get_memory milestone: %s", text)
	}
}
