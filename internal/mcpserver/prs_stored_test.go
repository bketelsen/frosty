package mcpserver

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/agentapi"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/testutil/prtest"
)

type listPRsStoredCounter struct {
	prReader
	mu sync.Mutex
	n  int
}

func (c *listPRsStoredCounter) JSON(ctx context.Context, repo, path string, q url.Values, out any) (bool, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.prReader.JSON(ctx, repo, path, q, out)
}

func (c *listPRsStoredCounter) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func TestListPRsStoredSettledPRsMakeNoGitHubCalls(t *testing.T) {
	ctx := t.Context()
	f := prtest.New(t, "frostyard", true)
	c := &listPRsStoredCounter{}
	api := agentapi.New(f.Store, c, nil, "test", nil)
	api.WithGitHubLogin("bketelsen")
	cs := connectTo(t, New(api, "test", nil))

	out := html.UnescapeString(call(t, cs, "list_prs", nil, false))
	first := c.count()
	if first == 0 || !strings.Contains(out, "APPROVED") {
		t.Fatalf("open PR not read live: calls=%d out=%s", first, out)
	}

	const repo = "frostyard/old"
	wants := map[int]string{}
	for i := 1; i <= 4; i++ {
		task := store.Task{Name: fmt.Sprintf("stored-%d", i), Repo: repo, Title: "t", PlanJSON: `{}`}
		b, err := f.CreateBatch(ctx, fmt.Sprintf("stored-digest-%d", i), []store.Task{task})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
			t.Fatal(err)
		}
		tasks, err := f.TasksByStatus(ctx, "queued")
		if err != nil {
			t.Fatal(err)
		}
		var id int64
		for _, k := range tasks {
			if k.Name == task.Name {
				id = k.ID
			}
		}
		state, ci := "merged", "passed"
		if i == 4 {
			state = "closed"
		}
		if i%2 == 0 {
			ci = "failed"
		}
		head := fmt.Sprintf("%040d", i)
		if err := f.SavePR(ctx, store.PR{TaskID: id, Repo: repo, Number: 99 + i, URL: "https://github.com/" + repo, Branch: fmt.Sprintf("b%d", i), HeadSHA: head, BaseBranch: "main", State: state, CIState: ci, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		wants[99+i] = fmt.Sprintf(`"number":%d,"task_id":%d,"state":"%s","head_sha":"%s","ci_state":"%s","owner_review":"unknown"`, 99+i, id, state, head, ci)
	}

	out = html.UnescapeString(call(t, cs, "list_prs", nil, false))
	if got := c.count(); got != 2*first {
		t.Fatalf("JSON calls = %d, want %d", got, 2*first)
	}
	// Each PR is checked on its own object, so values cannot be swapped between PRs.
	if i := strings.Index(out, `"number":42,`); i < 0 || !strings.Contains(out[i:i+strings.Index(out[i:], `"url"`)], `"owner_review":"APPROVED"`) {
		t.Errorf("#42 lost owner_review APPROVED: %s", out)
	}
	for n, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("settled PR #%d missing %s in %s", n, w, out)
		}
	}
	if n := strings.Count(out, `"owner_review":"unknown"`); n != len(wants) {
		t.Errorf("unknown reviews = %d, want %d", n, len(wants))
	}
}
