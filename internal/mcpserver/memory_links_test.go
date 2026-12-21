package mcpserver

import (
	"encoding/json"
	"testing"
)

func TestMemoryLinksOverMCP(t *testing.T) {
	c := connect(t)
	call(t, c, "save_finding", map[string]any{"repo": "a/b", "key": "f1", "title": "Bug", "problem": "Broken"}, false)
	call(t, c, "save_memory", map[string]any{"type": "fact", "title": "Memo", "body": "b", "source": "s", "scopes": []any{map[string]any{"kind": "org"}}}, false)
	if got := call(t, c, "list_findings", nil, false); got == "[]" {
		t.Fatal("expected a finding")
	}
	call(t, c, "link", map[string]any{"from": "finding:f1", "to": "pr:a/b#1", "relation": "fixed-by"}, false)
	call(t, c, "link", map[string]any{"from": "finding:f1", "to": "memory:01"}, false)
	call(t, c, "link", map[string]any{"from": "finding:f1", "to": "memory:999"}, true)
	call(t, c, "link", map[string]any{"from": "finding:f1", "to": "memory:abc"}, true)

	type rec struct {
		Key   string           `json:"key"`
		Title string           `json:"title"`
		Links []map[string]any `json:"links"`
	}
	var f rec
	if err := json.Unmarshal([]byte(call(t, c, "get_memory", map[string]any{"ref": "finding:f1"}, false)), &f); err != nil {
		t.Fatal(err)
	}
	if f.Key != "f1" || f.Title != "Bug" || len(f.Links) != 2 {
		t.Fatalf("finding: %+v", f)
	}
	var list []rec
	if err := json.Unmarshal([]byte(call(t, c, "list_findings", nil, false)), &list); err != nil || len(list) != 1 || len(list[0].Links) != 2 {
		t.Fatalf("list: %+v %v", list, err)
	}
	for _, ref := range []string{"memory:1", "memory:01"} {
		var n rec
		if err := json.Unmarshal([]byte(call(t, c, "get_memory", map[string]any{"ref": ref}, false)), &n); err != nil || len(n.Links) != 1 || n.Links[0]["from"] != "finding:f1" || n.Links[0]["to"] != "memory:1" {
			t.Fatalf("%s: %+v %v", ref, n, err)
		}
	}
}

func TestMemoryLinksEmptyAndInitiative(t *testing.T) {
	c := connect(t)
	if got := call(t, c, "list_findings", nil, false); got != "[]" {
		t.Fatal(got)
	}
	call(t, c, "save_memory", map[string]any{"type": "fact", "title": "Memo", "body": "b", "source": "s", "scopes": []any{map[string]any{"kind": "org"}}}, false)
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call(t, c, "get_memory", map[string]any{"ref": "memory:1"}, false)), &m); err != nil || string(m["links"]) != "[]" {
		t.Fatalf("%v %s", err, m["links"])
	}
	call(t, c, "save_initiative", map[string]any{"key": "i", "title": "P", "summary": "S", "done_when": "d"}, false)
	m = nil
	if err := json.Unmarshal([]byte(call(t, c, "get_memory", map[string]any{"ref": "initiative:i"}, false)), &m); err != nil || m["initiative"] == nil {
		t.Fatalf("%v %v", err, m)
	}
}
