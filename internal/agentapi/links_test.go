package agentapi

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/store"
)

func TestLinksMemoryCanonicalAndRefusals(t *testing.T) {
	a, st := setup(t)
	c := t.Context()
	n, err := a.SaveMemory(c, store.MemoryInput{Type: "fact", Title: "Memo", Body: "body", Source: "s", Scopes: []store.MemoryScope{{Kind: "org"}}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := a.SaveFinding(c, finding())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Link(c, store.Link{From: "finding:" + f.Key, To: "memory:0" + "1", Relation: "see"}); err != nil {
		t.Fatal(err)
	}
	links, _ := st.LinksFor(c, "memory:1")
	if len(links) != 1 || links[0].To != "memory:1" || n.ID != 1 {
		t.Fatalf("not canonical: %+v", links)
	}
	for _, ref := range []string{"memory:999", "memory:abc", "memory:-1", "memory:0", "note:1"} {
		err := a.Link(c, store.Link{From: "finding:" + f.Key, To: ref})
		var ve *store.ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("%s: want ValidationError, got %v", ref, err)
		}
	}
	if links, _ := st.LinksFor(c, "finding:"+f.Key); len(links) != 1 {
		t.Fatal("refused link was stored")
	}
}

func TestLinksGetMemoryAllKinds(t *testing.T) {
	a, _ := setup(t)
	c := t.Context()
	f, _ := a.SaveFinding(c, finding())
	if _, err := a.SaveInitiative(c, store.InitiativeInput{Key: "i", Title: "P", Summary: "S", DoneWhen: "d", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveMilestone(c, store.MilestoneInput{Key: "m", Title: "Step", Initiative: "i", Acceptance: "ok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveWatch(c, store.WatchInput{Repo: "a/b"}); err != nil {
		t.Fatal(err)
	}
	pr := "pr:a/b#1"
	for _, from := range []string{"finding:" + f.Key, "milestone:m", "watch:a/b"} {
		if err := a.Link(c, store.Link{From: from, To: pr, Relation: "fixed-by"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, ref := range []string{"finding:" + f.Key, "milestone:m", "watch:a/b"} {
		rec, err := a.GetMemory(c, ref)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		data, _ := json.Marshal(rec)
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		links, _ := m["links"].([]any)
		if len(links) != 1 || m["title"] == nil && m["repo"] == nil && m["key"] == nil {
			t.Errorf("%s: %s", ref, data)
		}
	}
	// Record without links encodes [] and initiatives are unchanged.
	n, _ := a.SaveMemory(c, store.MemoryInput{Type: "fact", Title: "Memo", Body: "body", Source: "s", Scopes: []store.MemoryScope{{Kind: "org"}}})
	rec, _ := a.GetMemory(c, "memory:1")
	data, _ := json.Marshal(rec)
	if !strings.Contains(string(data), `"links":[]`) || n.ID != 1 {
		t.Errorf("want empty links: %s", data)
	}
	rec, _ = a.GetMemory(c, "initiative:i")
	if _, ok := rec.(store.Plan); !ok {
		t.Errorf("initiative changed: %T", rec)
	}
	if _, err := a.GetMemory(c, "memory:42"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("want not found, got %v", err)
	}
}

func TestLinksFindingsWithLinks(t *testing.T) {
	a, _ := setup(t)
	c := t.Context()
	got, err := a.FindingsWithLinks(c, "", "")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("want empty non-nil, got %v %v", got, err)
	}
	f, _ := a.SaveFinding(c, finding())
	in := finding()
	in.SourceURL = "https://github.com/Frostyard/Sled/issues/13"
	if _, err := a.SaveFinding(c, in); err != nil {
		t.Fatal(err)
	}
	if err := a.Link(c, store.Link{From: "finding:" + f.Key, To: "pr:a/b#1"}); err != nil {
		t.Fatal(err)
	}
	got, err = a.FindingsWithLinks(c, "", "")
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	for _, g := range got {
		want := 0
		if g.Key == f.Key {
			want = 1
		}
		if g.Links == nil || len(g.Links) != want {
			t.Errorf("%s: %v", g.Key, g.Links)
		}
	}
}
