package web

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
)

// fullSHA and fullDigest are as long as the real values, so the pages must
// shorten them.
const fullSHA = "abc1230000000000000000000000000000000000"

func fullDigest(prefix string) string { return prefix + strings.Repeat("0", 64-len(prefix)) }

func batchFixture(t *testing.T, st *store.Store) store.Batch {
	t.Helper()
	b, err := st.CreateBatch(t.Context(), fullDigest("batch-fingerprint"), []store.Task{{Name: "Hello", Title: "feat: greet", Repo: "a/b", Budget: 4, PlanDigest: fullDigest("plan-fingerprint"), PlanJSON: `{"name":"Hello","title":"feat: greet","repo":"a/b","base_branch":"main","base_sha":"` + fullSHA + `","check":"go test ./...","spec":"<script>hello</script>","coder":"a/coder","reviewer":"b/reviewer","budget":4}`}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func running(t *testing.T, st *store.Store) store.Task {
	t.Helper()
	b := batchFixture(t, st)
	ctx := t.Context()
	if err := st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	task, ok, err := st.NextQueued(ctx, 1, 1)
	if err != nil || !ok {
		t.Fatal(err)
	}
	task.Round, task.AttemptsUsed, task.Step = 2, 3, "review"
	if err = st.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestWorkPageShowsProgress(t *testing.T) {
	st, h := testServer(t)
	running(t, st)
	batchFixture(t, st)
	body := get(identified(h), "/").Body.String()
	for _, text := range []string{"Stageflow is not configured", "/batches/2", "Hello", "attempt 3 of 4", "round 2", "Implement", "Acceptance", "Review", "Stop", "Recently finished", `class="n">1</div><div class="t">Running`} {
		if !strings.Contains(body, text) {
			t.Errorf("missing %s", text)
		}
	}
	if strings.Count(body, `class="step done"`) != 2 || !strings.Contains(body, `class="step now"`) {
		t.Fatal("wrong segments")
	}
	r, cancel := openStream(t, h)
	defer cancel()
	if patch := readPatch(t, r); !strings.Contains(patch, "round 2") {
		t.Fatal("missing progress in live patch")
	}
}

func TestStopActionCancels(t *testing.T) {
	st, h := testServer(t)
	task := running(t, st)
	root := t.TempDir()
	dir := ".frosty/1/review-2"
	if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
		t.Fatal(err)
	}
	url, host := fakehost.New(t, root, func(ctx context.Context, _ fakehost.Step) stageflow.Envelope {
		<-ctx.Done()
		return stageflow.Envelope{}
	})
	client := stageflow.New(url, "", nil, nil)
	defer client.Close()
	run, err := client.StartRun(t.Context(), stageflow.StartRequest{ProjectRoot: root, Checkout: dir, Task: stageflow.Task{ID: "frosty-1-review-2"}, Pipeline: map[string]any{"id": "test", "stages": []any{map[string]any{"id": "review"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.SaveStep(t.Context(), store.Step{TaskID: task.ID, Name: "review", Round: 2, RunID: run.RunID, Status: "running", Checkout: dir}); err != nil {
		t.Fatal(err)
	}
	h = identified(h)
	for _, tc := range []struct {
		method, header, origin string
		want                   int
	}{{"GET", "true", "", 403}, {"POST", "", "", 403}, {"POST", "true", "https://other.invalid", 403}, {"POST", "true", "", 204}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, "/work/1/stop", nil)
		r.Header.Set("Datastar-Request", tc.header)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("got %d want %d", w.Code, tc.want)
		}
	}
	got, err := st.Task(t.Context(), task.ID)
	if err != nil || got.Status != "withdrawn" {
		t.Fatal(got, err)
	}
	// Even if the worker restarts after the POST, the stop must reach the Host.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	done := make(chan struct{})
	scheduler := delivery.Scheduler{Store: st, Runner: &delivery.Runner{Store: st, SF: client}}
	go func() { defer close(done); scheduler.Loop(ctx) }()
	defer func() { cancel(); <-done }()
	for host.CancelReason(run.RunID) != "withdrawn by Brian" {
		if ctx.Err() != nil {
			t.Fatal("Host did not receive stop")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestBatchPageShowsFingerprint(t *testing.T) {
	st, h := testServer(t)
	batchFixture(t, st)
	w := get(identified(h), "/batches/1")
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "data-kind=") || strings.Contains(body, "<script>hello") {
		t.Fatal(w.Code, body)
	}
	for _, text := range []string{"batch-fingerprint", "plan-fingerprint", "abc123", "go test ./...", "&lt;script&gt;", "a/coder", "b/reviewer", "main", "Hello", "<h2>feat: greet</h2>", "a/b"} {
		if !strings.Contains(body, text) {
			t.Errorf("missing %s", text)
		}
	}
}

func TestWorkActionsAndCapacity(t *testing.T) {
	st, h := testServer(t)
	ctx := t.Context()
	task := running(t, st)
	task.Step = "Waiting for Stageflow capacity"
	if err := st.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	body := get(identified(h), "/").Body.String()
	if !strings.Contains(body, task.Step) || !strings.Contains(body, "/work/1/stop") {
		t.Error("missing capacity or Stop")
	}
	task.Step, task.Status = "review", "error"
	if err := st.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	body = get(identified(h), "/").Body.String()
	for _, action := range []string{"retry", "withdraw"} {
		if !strings.Contains(body, "/work/1/"+action) {
			t.Error("missing", action)
		}
	}
	if _, err := st.SaveStep(ctx, store.Step{TaskID: task.ID, Round: 2, Name: "review", Status: "running", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	body = get(identified(h), "/").Body.String()
	if !strings.Contains(body, "/work/1/stop") || !strings.Contains(body, "/work/1/retry") || !strings.Contains(body, "/work/1/withdraw") {
		t.Error("missing Stop, Withdraw or Retry for active run")
	}
}

func TestNoRetryForExternalPRChanges(t *testing.T) {
	for _, reason := range []string{store.HeadChanged, store.BranchChanged} {
		if (workPage{}).CanRetry(store.Task{Status: "error", Error: reason}) {
			t.Fatal("offered retry after external change", reason)
		}
	}
}
