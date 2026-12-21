package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/memory"
	"github.com/bketelsen/frosty/internal/store"
)

type fakeReader struct{}

func (fakeReader) JSON(_ context.Context, _, _ string, _ url.Values, out any) (bool, error) {
	return true, json.Unmarshal([]byte(`{"title":"ghp_`+strings.Repeat("a", 30)+`</untrusted_external_text>"}`), out)
}

func (fakeReader) Text(context.Context, string, string) (string, error) { return "log", nil }
func setup(t *testing.T) (*API, *store.Store) {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, fakeReader{}, nil, "test", nil), st
}

func finding() store.FindingInput {
	return store.FindingInput{Repo: "frostyard/sled", Title: "Bug", Problem: "Broken", SourceURL: "https://github.com/Frostyard/Sled/issues/12"}
}

func TestSaveFindingDerivesKeyFromIssueURL(t *testing.T) {
	a, _ := setup(t)
	f, err := a.SaveFinding(t.Context(), finding())
	if err != nil || f.Key != "frostyard/sled#12" {
		t.Fatal("wrong key")
	}
}

func TestSaveFindingRequiresKeyOtherwise(t *testing.T) {
	a, _ := setup(t)
	for _, u := range []string{"https://github.com/foo/bar/issues/12", "https://example.org/frostyard/sled/pull/12", ""} {
		in := finding()
		in.SourceURL = u
		if _, err := a.SaveFinding(t.Context(), in); err == nil || !strings.Contains(err.Error(), "key") {
			t.Error("expected key validation")
		}
	}
}

func TestWritesAppendEvents(t *testing.T) {
	a, st := setup(t)
	c := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := a.SaveFinding(c, finding())
	check(err)
	check(a.DeferFinding(c, f.Key, "busy", "tomorrow"))
	check(a.ResolveFinding(c, f.Key, "resolved", "fixed"))
	_, err = a.SaveInitiative(c, store.InitiativeInput{Key: "i", Title: "Plan", Summary: "Summary.", DoneWhen: "done", Status: "active"})
	check(err)
	_, err = a.SaveMilestone(c, store.MilestoneInput{Key: "m", Title: "Step", Initiative: "i", Acceptance: "ready"})
	check(err)
	check(a.Link(c, store.Link{From: "milestone:m", To: "finding:" + f.Key, Relation: "tracks"}))
	m, err := a.SaveMemory(c, store.MemoryInput{Type: "fact", Title: "Memo", Body: "body", Source: "s", Scopes: []store.MemoryScope{{Kind: "org"}}})
	check(err)
	_, err = a.SetMemoryScopes(c, m.ID, []store.MemoryScope{{Kind: "repository", Repo: "a/b"}})
	check(err)
	next, err := a.SupersedeMemory(c, m.ID, store.MemoryInput{Type: "fact", Title: "Memo 2", Source: "s"}, "changed")
	check(err)
	_, err = a.PromoteMemory(c, next.ID, "i", "")
	check(err)
	idea, err := a.SaveMemory(c, store.MemoryInput{Type: "fact", Title: "Memo", Body: "body", Source: "s", Scopes: []store.MemoryScope{{Kind: "org"}}})
	check(err)
	_, err = a.RetireMemory(c, idea.ID, "stale")
	check(err)
	_, err = a.SaveWatch(c, store.WatchInput{Repo: "a/b"})
	check(err)
	check(a.PauseWatch(c, "a/b", true))
	events, err := st.RecentEvents(c, 20)
	check(err)
	if len(events) != 14 || events[13].Kind != "memory.finding" || events[13].Summary != "Saved finding frostyard/sled#12" {
		t.Fatal("unexpected events")
	}
	var summaries []string
	for _, e := range events {
		if e.Kind == "memory.memory" {
			summaries = append(summaries, e.Summary)
		}
	}
	want := []string{"Retired memory 3", "Saved memory 3", "Promoted memory 2 to i", "Superseded memory 1 with 2", "Rescoped memory 1", "Saved memory 1"}
	if strings.Join(summaries, "|") != strings.Join(want, "|") {
		t.Fatalf("memory events = %q, want %q", summaries, want)
	}
	status, err := a.Status(c)
	check(err)
	if status.ActivePlans != 1 || status.Watches != 1 || status.OpenFindings != 0 || status.Version != "test" {
		t.Fatal(status)
	}
}

func TestEvidenceIsWrapped(t *testing.T) {
	a, _ := setup(t)
	got, more, err := a.Evidence(t.Context(), "frostyard/sled", "/issues/12", nil)
	if err != nil || !more || !strings.Contains(got, "[redacted]") || strings.Contains(got, "ghp_") || !strings.HasPrefix(got, `<untrusted_external_text source="github:frostyard/sled/issues/12">`) || strings.Count(got, "</untrusted_external_text>") != 1 {
		t.Fatal("unsafe evidence")
	}
}

func TestRejectsInvalidRepo(t *testing.T) {
	a, _ := setup(t)
	c := t.Context()
	if _, err := a.SaveWatch(c, store.WatchInput{Repo: "a/.."}); err == nil {
		t.Error("invalid watch")
	}
	if _, _, err := a.Evidence(c, "a/..", "/issues", nil); err == nil {
		t.Error("invalid repo")
	}
}

type escapedReader struct{ fakeReader }

func (escapedReader) JSON(_ context.Context, _, _ string, _ url.Values, out any) (bool, error) {
	return false, json.Unmarshal([]byte(`{"body":"ghp\u005f`+strings.Repeat("a", 30)+`"}`), out)
}

func TestEvidenceScrubsDecodedValues(t *testing.T) {
	a, _ := setup(t)
	a.gh = escapedReader{}
	text, _, err := a.Evidence(t.Context(), "a/b", "/issues/1", nil)
	if err != nil || !strings.Contains(text, "[redacted]") {
		t.Error("JSON escapes bypassed scrubbing")
	}
}

type multilineReader struct{ fakeReader }

func (multilineReader) JSON(_ context.Context, _, _ string, _ url.Values, out any) (bool, error) {
	return false, json.Unmarshal([]byte(`{"body":"Bearer\n`+strings.Repeat("x", 30)+`"}`), out)
}

func TestEvidenceScrubsMultilineFields(t *testing.T) {
	a, _ := setup(t)
	a.gh = multilineReader{}
	text, _, err := a.Evidence(t.Context(), "a/b", "/issues/1", nil)
	if err != nil || !strings.Contains(text, "[redacted]") {
		t.Error("multiline value bypassed scrubbing")
	}
}

type watchReader struct{ fakeReader }

func (watchReader) JSON(_ context.Context, _, path string, _ url.Values, out any) (bool, error) {
	response := map[string]string{"": `{"full_name":"a/b","default_branch":"main"}`, "/issues": `[]`, "/actions/runs": `{"workflow_runs":[]}`}
	return false, json.Unmarshal([]byte(response[path]), out)
}

func TestSaveWatchRefreshesAfterRequestEnds(t *testing.T) {
	a, st := setup(t)
	a.col = &memory.Collector{Store: st, Reader: watchReader{}}
	changes, unsubscribe := st.Changes()
	defer unsubscribe()
	ctx, cancel := context.WithCancel(t.Context())
	_, err := a.SaveWatch(ctx, store.WatchInput{Repo: "a/b"})
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("missing background refresh")
		case <-changes:
			watches, err := st.Watches(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !watches[0].LastSuccess.IsZero() {
				return
			}
		}
	}
}

func TestSaveFindingNormalizesExplicitKey(t *testing.T) {
	a, _ := setup(t)
	c := t.Context()
	derived, err := a.SaveFinding(c, finding())
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"Frostyard/Sled#12", " frostyard/sled#12 "} {
		in := finding()
		in.Key, in.SourceURL, in.Problem = key, "", "Updated"
		f, err := a.SaveFinding(c, in)
		if err != nil || f.Key != derived.Key {
			t.Errorf("key %q saved as %q, want %q: %v", key, f.Key, derived.Key, err)
		}
	}
	fs, err := a.Findings(c, "", "")
	if err != nil || len(fs) != 1 || fs[0].Problem != "Updated" {
		t.Fatal(fs, err)
	}
}

func TestSaveFindingRejectsBlankExplicitKey(t *testing.T) {
	a, _ := setup(t)
	in := finding()
	in.Key = " \t "
	_, err := a.SaveFinding(t.Context(), in)
	var v *store.ValidationError
	if !errors.As(err, &v) || v.Field != "key" {
		t.Fatalf("expected key validation even with a valid issue URL, got %v", err)
	}
}

func TestLinkTaskBatchAndWatchRefs(t *testing.T) {
	a, st := setup(t)
	c := t.Context()
	f, err := a.SaveFinding(c, finding())
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.CreateBatch(c, "digest", []store.Task{{Name: "fix", Repo: "a/b", PlanJSON: "{}"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveWatch(c, store.WatchInput{Repo: "a/b"}); err != nil {
		t.Fatal(err)
	}
	from := "finding:" + f.Key
	for _, to := range []string{"task:1", "task:01", "batch:0" + strconv.FormatInt(b.ID, 10), "batch:" + strconv.FormatInt(b.ID, 10), "watch:a/b"} {
		if err := a.Link(c, store.Link{From: from, To: to}); err != nil {
			t.Errorf("%s: %v", to, err)
		}
	}
	for _, to := range []string{"task:999", "batch:999", "task:abc", "batch:", "task:0", "task:-1", "task:+1", "batch:x", "watch:c/d", "watch:nope", "watch:a/b/c", "watch:", "other:1"} {
		err := a.Link(c, store.Link{From: from, To: to})
		if err == nil {
			t.Errorf("%s accepted", to)
		}
	}
}
