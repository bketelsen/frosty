package memory

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/bketelsen/frosty/internal/extprs"
	"github.com/bketelsen/frosty/internal/ghread"
	"github.com/bketelsen/frosty/internal/store"
)

// pullReader adds the pull request list to the watch fake.
type pullReader struct {
	ghread.Reader
	fail  bool
	calls []string
}

func (p *pullReader) JSON(ctx context.Context, repo, path string, q url.Values, out any) (bool, error) {
	if strings.HasPrefix(path, "/pulls") {
		p.calls = append(p.calls, path)
		if p.fail {
			return false, &ghread.HTTPError{Status: 500, Path: path}
		}
		return false, jsonInto(`[{"number":5,"state":"open","title":"Fix","html_url":"https://github.com/a/good/pull/5",
 "user":{"login":"alice","type":"User","id":3},"head":{"sha":"`+strings.Repeat("a", 40)+`","ref":"x","repo":{"full_name":"a/good"}},"base":{"sha":"`+strings.Repeat("b", 40)+`"}}]`, out)
	}
	return p.Reader.JSON(ctx, repo, path, q, out)
}

func TestWatchLoopReadsOutsidePullRequests(t *testing.T) {
	c := setup(t)
	reader := &pullReader{Reader: c.Reader}
	c.Reader = reader
	c.External = &extprs.Scanner{Store: c.Store, Reader: reader, Now: c.Now}
	snap := refresh(t, c)
	if snap.PullRequests != 1 {
		t.Fatal("snapshot unchanged expected")
	}
	w, err := c.Store.GetMemory(t.Context(), "watch:a/good")
	if err != nil || !strings.Contains(w.(store.Watch).Attention, "Outside PRs: 1") {
		t.Fatalf("%+v %v", w, err)
	}
	views, err := c.Store.ExternalPRs(t.Context())
	if err != nil || len(views) != 1 || views[0].Class != store.ClassContributor || views[0].Stale {
		t.Fatalf("%+v %v", views, err)
	}
	// A later failing watch read keeps the row and marks it stale; it does not clear attention by guessing.
	reader.fail = true
	c.Reader = &fakeReader{t: t, renamed: true}
	if _, err = c.Refresh(t.Context(), "a/good"); err == nil {
		t.Fatal("want failure")
	}
	views, err = c.Store.ExternalPRs(t.Context())
	if err != nil || len(views) != 1 || !views[0].Stale {
		t.Fatalf("%+v %v", views, err)
	}
}

func jsonInto(data string, out any) error { return json.Unmarshal([]byte(data), out) }

// Pull discovery does not wait for the legacy snapshot endpoints.
func TestOutsideReadSurvivesSnapshotFailure(t *testing.T) {
	c := setup(t)
	reader := &pullReader{Reader: &fakeReader{t: t, renamed: true}}
	c.Reader = reader
	c.External = &extprs.Scanner{Store: c.Store, Reader: reader, Now: c.Now}
	if _, err := c.Refresh(t.Context(), "a/good"); err == nil {
		t.Fatal("want snapshot failure")
	}
	views, err := c.Store.ExternalPRs(t.Context())
	if err != nil || len(views) != 1 || views[0].Stale {
		t.Fatalf("%+v %v", views, err)
	}
}
