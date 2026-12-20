package memory

import (
	"context"
	"encoding/json"
	"net/url"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/store"
)

type fakeReader struct {
	ghread.Reader
	t       *testing.T
	renamed bool
}

func (f *fakeReader) JSON(_ context.Context, repo, path string, q url.Values, out any) (bool, error) {
	if repo == "a/bad" {
		return false, &ghread.HTTPError{Status: 404}
	}
	switch path {
	case "":
		if f.renamed {
			return false, json.Unmarshal([]byte(`{"full_name":"a/new"}`), out)
		}
		return false, json.Unmarshal([]byte(`{"full_name":"A/Good","default_branch":"main","html_url":"https://example.org"}`), out)
	case "/issues":
		if q.Encode() != "direction=desc&per_page=100&sort=updated&state=open" {
			f.t.Error(q)
		}
		return true, json.Unmarshal([]byte(`[{"number":1,"title":"Bug"},{"number":2,"pull_request":{},"title":"Fix"}]`), out)
	case "/actions/runs":
		if q.Encode() != "branch=main&per_page=10" {
			f.t.Error(q)
		}
		return true, json.Unmarshal([]byte(`{"workflow_runs":[
 {"workflow_id":1,"run_number":3,"status":"in_progress"},
 {"workflow_id":1,"run_number":2,"status":"completed","conclusion":"success"},
 {"workflow_id":1,"run_number":1,"status":"completed","conclusion":"failure"},
 {"workflow_id":2,"run_number":3,"status":"completed","conclusion":"failure"},
 {"workflow_id":2,"run_number":1,"status":"completed","conclusion":"failure"}]}`), out)
	}
	f.t.Fatal("unexpected route")
	return false, nil
}

func setup(t *testing.T) *Collector {
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	_, err = st.SaveWatch(t.Context(), store.WatchInput{Repo: "a/good"})
	if err != nil {
		t.Fatal(err)
	}
	return &Collector{Store: st, Reader: &fakeReader{t: t}, Now: func() time.Time { return time.Date(2026, 1, 2, 3, 30, 0, 0, time.UTC) }}
}

func refresh(t *testing.T, c *Collector) store.Snapshot {
	t.Helper()
	snap, err := c.Refresh(t.Context(), "a/good")
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestRefreshBuildsSnapshot(t *testing.T) {
	c := setup(t)
	got := refresh(t, c)
	snap, items, ok, err := c.Store.LatestSnapshot(t.Context(), "a/good")
	if err != nil || !ok || got != snap || snap.ID == "" || snap.Issues != 1 || snap.PullRequests != 1 || snap.Runs != 5 || snap.FailedWorkflows != 1 || !snap.MoreRuns || !snap.MoreOpen || len(items) != 7 || items[1].Kind != "pull_request" {
		t.Fatal("incorrect snapshot")
	}
}

func TestAttentionFlags(t *testing.T) {
	c := setup(t)
	refresh(t, c)
	ws, err := c.Store.Watches(t.Context())
	if err != nil || ws[0].Attention != "Open PRs: 1, Failing workflows: 1" || !ws[0].NextDue.Equal(c.Now().Add(30*time.Minute)) {
		t.Fatal(ws, err)
	}
	_, err = c.Store.SaveWatch(t.Context(), store.WatchInput{Repo: "a/good", MinPRs: new(0), MinFailures: new(2)})
	if err != nil {
		t.Fatal(err)
	}
	refresh(t, c)
	ws, err = c.Store.Watches(t.Context())
	if err != nil || ws[0].Attention != "" {
		t.Fatal(ws, err)
	}
}

func TestRenamedRepoRecordsError(t *testing.T) {
	c := setup(t)
	first := refresh(t, c)
	c.Reader.(*fakeReader).renamed = true
	if _, err := c.Refresh(t.Context(), "a/good"); err == nil {
		t.Fatal("refresh succeeded")
	}
	ws, err := c.Store.Watches(t.Context())
	next := c.Now().Add(15 * time.Minute)
	want := "Collection failed: repository renamed or moved. Retrying at " + next.Local().Format("15:04") + "."
	if err != nil || ws[0].Error != want || !ws[0].NextDue.Equal(next) || ws[0].LastSuccess != first.ObservedAt {
		t.Fatal(ws, err)
	}
	snap, _, ok, err := c.Store.LatestSnapshot(t.Context(), "a/good")
	if err != nil || !ok || snap != first {
		t.Fatal("lost snapshot")
	}
}

func TestRunDueContinuesAfterFailure(t *testing.T) {
	c := setup(t)
	_, err := c.Store.SaveWatch(t.Context(), store.WatchInput{Repo: "a/bad"})
	if err != nil {
		t.Fatal(err)
	}
	if c.RunDue(t.Context()) == nil {
		t.Fatal("missing error")
	}
	ws, err := c.Store.Watches(t.Context())
	if err != nil || ws[0].Error == "" || ws[1].LastSuccess.IsZero() {
		t.Fatal(ws, err)
	}
	if err := c.RunDue(t.Context()); err != nil {
		t.Fatal("retried immediately")
	}
}

func TestEventOnlyOnChange(t *testing.T) {
	c := setup(t)
	refresh(t, c)
	refresh(t, c)
	es, err := c.Store.RecentEvents(t.Context(), 10)
	if err != nil || len(es) != 1 || es[0].Kind != "memory.watch" {
		t.Fatal(es, err)
	}
}

func TestRepeatedFailureAddsOneEvent(t *testing.T) {
	c := setup(t)
	c.Reader.(*fakeReader).renamed = true
	now := c.Now()
	c.Now = func() time.Time { return now }
	for range 8 {
		if _, err := c.Refresh(t.Context(), "a/good"); err == nil {
			t.Fatal("refresh succeeded")
		}
		now = now.Add(15 * time.Minute)
	}
	events, err := c.Store.RecentEvents(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Kind != "memory.watch" {
		t.Fatalf("got %d events, want one memory.watch", len(events))
	}
	ws, err := c.Store.Watches(t.Context())
	want := "Collection failed: repository renamed or moved. Retrying at " + now.Local().Format("15:04") + "."
	if err != nil || ws[0].Error != want || !ws[0].NextDue.Equal(now) {
		t.Fatal(ws, err)
	}
}

type conclusionReader struct {
	*fakeReader
	runs     string
	archived bool
}

func (f conclusionReader) JSON(ctx context.Context, repo, path string, q url.Values, out any) (bool, error) {
	switch path {
	case "":
		return false, json.Unmarshal([]byte(`{"full_name":"A/Good","default_branch":"main","html_url":"https://example.org","archived":`+strconv.FormatBool(f.archived)+`}`), out)
	case "/actions/runs":
		return false, json.Unmarshal([]byte(`{"workflow_runs":[`+f.runs+`]}`), out)
	}
	return f.fakeReader.JSON(ctx, repo, path, q, out)
}

func runOf(workflow, number int, conclusion string) string {
	return `{"workflow_id":` + strconv.Itoa(workflow) + `,"run_number":` + strconv.Itoa(number) + `,"status":"completed","conclusion":"` + conclusion + `"}`
}

func TestFailingConclusions(t *testing.T) {
	for conclusion, want := range map[string]int{"failure": 1, "startup_failure": 1, "timed_out": 1, "cancelled": 0, "success": 0, "skipped": 0, "neutral": 0} {
		c := setup(t)
		c.Reader = conclusionReader{fakeReader: &fakeReader{t: t}, runs: runOf(1, 1, conclusion)}
		if got := refresh(t, c).FailedWorkflows; got != want {
			t.Errorf("%s: got %d failing, want %d", conclusion, got, want)
		}
	}
}

func TestOlderFailureAfterNewerSuccessDoesNotCount(t *testing.T) {
	c := setup(t)
	c.Reader = conclusionReader{fakeReader: &fakeReader{t: t}, runs: runOf(1, 2, "success") + "," + runOf(1, 1, "startup_failure")}
	if got := refresh(t, c).FailedWorkflows; got != 0 {
		t.Fatal(got)
	}
}

func TestArchivedRepositoryRaisesFlag(t *testing.T) {
	c := setup(t)
	if _, err := c.Store.SaveWatch(t.Context(), store.WatchInput{Repo: "a/good", MinPRs: new(0), MinFailures: new(0)}); err != nil {
		t.Fatal(err)
	}
	c.Reader = conclusionReader{fakeReader: &fakeReader{t: t}, runs: runOf(1, 1, "success"), archived: true}
	refresh(t, c)
	ws, err := c.Store.Watches(t.Context())
	if err != nil || ws[0].Attention != "Archived" {
		t.Fatal(ws, err)
	}
}
