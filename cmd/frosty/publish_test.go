package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bketelsen/frosty/internal/ci"
	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/store"
	"github.com/bketelsen/frosty/internal/webhook"
)

func trackedPR(t *testing.T) (*store.Store, store.PR) {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, trackPR(t, st, "o/r")
}

func trackPR(t *testing.T, st *store.Store, repo string) store.PR {
	t.Helper()
	ctx := t.Context()
	b, err := st.CreateBatch(ctx, repo, []store.Task{{Repo: repo, Name: "one"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.DecideBatch(ctx, b.ID, b.Digest, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	task, ok, err := st.NextQueued(ctx, 1, 1)
	if !ok || err != nil {
		t.Fatal(err)
	}
	task.Status, task.Step, task.Candidate = "ci", "ci", strings.Repeat("a", 40)
	if err = st.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	p := store.PR{TaskID: task.ID, Number: 7, Repo: task.Repo, State: "open", HeadSHA: task.Candidate, BaseBranch: "main", CIState: "pending", Draft: true}
	if err = st.SavePR(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err = st.SaveStep(ctx, store.Step{TaskID: task.ID, Name: "ci", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	return p
}

func prNotice(t *testing.T, action string, merged bool, want string) {
	t.Helper()
	st, p := trackedPR(t)
	ctx := t.Context()
	head := p.HeadSHA
	if action == "synchronize" {
		head = strings.Repeat("b", 40)
	}
	payload := fmt.Sprintf(`{"action":%q,"number":7,"repository":{"full_name":"O/R"},"pull_request":{"merged":%t,"head":{"sha":%q}}}`, action, merged, head)
	n, err := webhook.ParseNotice(1, "pull_request", "d", []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	h := noticeHandler{st: st}
	h.HandleNotice(ctx, n)
	h.wg.Wait()
	// Simulate the result of a check already in flight when the notice arrived.
	p.CIState = "passed"
	_ = st.RecordCI(ctx, p, "your_review", "passed", nil)
	task, err := st.Task(ctx, p.TaskID)
	if err != nil || task.Status != want || task.FinishedAt == nil {
		t.Fatalf("status %q, want %q: %v", task.Status, want, err)
	}
	got, ok, err := st.PRByTask(ctx, p.TaskID)
	if !ok || err != nil || got.CIState != "pending" || got.HeadSHA != head {
		t.Fatal(got, err)
	}
	if want == "error" {
		if got.State != "open" || task.Error != "PR head changed outside Frosty" || st.RetryTask(ctx, p.TaskID) == nil {
			t.Fatal(task, got)
		}
	} else if got.State != want {
		t.Fatal(got)
	}
	if open, err := st.OpenSteps(ctx); err != nil || len(open) != 0 {
		t.Fatal(open, err)
	}
}

func TestPRClosedStopsCI(t *testing.T) { prNotice(t, "closed", false, "closed") }

func TestPRMergedOnGitHub(t *testing.T) { prNotice(t, "closed", true, "merged") }

func TestHeadChangedOutsideFrosty(t *testing.T) { prNotice(t, "synchronize", false, "error") }

func TestNoticeTriggersCICheck(t *testing.T) {
	st, p := trackedPR(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/installation":
			fmt.Fprint(w, `{"id":7}`)
		case "/app/installations/7/access_tokens":
			fmt.Fprintf(w, `{"token":"fixture","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "/repos/o/r/pulls/7":
			fmt.Fprintf(w, `{"number":7,"state":"open","draft":true,"head":{"sha":%q},"base":{"ref":"main"}}`, p.HeadSHA)
		case "/repos/o/r/actions/runs":
			fmt.Fprint(w, `{"workflow_runs":[]}`)
		case "/repos/o/r/commits/" + p.HeadSHA + "/check-runs":
			fmt.Fprint(w, `{"check_runs":[]}`)
		case "/repos/o/r/commits/" + p.HeadSHA + "/status":
			if fail.Load() {
				fmt.Fprint(w, `{"statuses":[{"context":"lint","state":"failure"}]}`)
			} else {
				fmt.Fprint(w, `{"statuses":[]}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := github.NewClient([]*github.App{github.NewApp("app", "o", "client", 1, key, "")}, github.Options{APIURL: srv.URL})
	watcher := &ci.Watcher{Store: st, GitHub: client}
	s := delivery.Scheduler{Store: st, CI: watcher}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.Loop(ctx) }()
	defer func() { cancel(); <-done }()
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			pr, _, err := st.PRByTask(ctx, p.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if pr.CISummary != "" && pr.CIState == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no CI result for " + want)
	}
	wait("pending")
	fail.Store(true)
	h := noticeHandler{st: st, ci: watcher}
	h.HandleNotice(ctx, webhook.Notice{Event: "status", Repo: p.Repo, HeadSHA: p.HeadSHA})
	wait("failed")
}

type pollTransport func(*http.Request) (*http.Response, error)

func (f pollTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCIWebhookDebounce(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		st, p := trackedPR(t)
		var polls atomic.Int32
		// One failed installation lookup per poll keeps the task pending.
		httpClient := &http.Client{Transport: pollTransport(func(r *http.Request) (*http.Response, error) {
			polls.Add(1)
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})}
		client := github.NewClient([]*github.App{github.NewApp("app", "o", "client", 1, key, "")}, github.Options{HTTP: httpClient})
		watcher := &ci.Watcher{Store: st, GitHub: client}
		s := delivery.Scheduler{Store: st, CI: watcher}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.Loop(ctx) }()
		defer func() { cancel(); <-done }()
		want := func(n int32) {
			t.Helper()
			synctest.Wait()
			if got := polls.Load(); got != n {
				t.Errorf("got %d polls, want %d", got, n)
			}
		}
		notice := webhook.Notice{Event: "status", Repo: p.Repo, HeadSHA: p.HeadSHA}
		want(1)
		watcher.Notice(notice)
		want(2)
		for range 3 {
			time.Sleep(3 * time.Second)
			watcher.Notice(notice)
			want(2)
		}
		time.Sleep(time.Second)
		want(3)
		time.Sleep(10 * time.Second)
		want(3)
	})
}

type refreshRecorder chan int64

func (r refreshRecorder) Refresh(ctx context.Context, id int64) error { r <- id; return nil }
func TestPushNoticeSchedulesRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, p := trackedPR(t)
		calls := make(refreshRecorder, 4)
		scheduler := &delivery.Scheduler{Store: st, Updater: calls}
		h := noticeHandler{st: st, scheduler: scheduler}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); scheduler.Loop(ctx) }()
		// Wait for the loop and its refreshes, so none is left blocked in the
		// bubble (for example in SQLite's busy handler) when the test returns.
		defer func() { cancel(); <-done }()
		synctest.Wait()
		// Due refreshes live only in memory, so the scheduler sweeps open PRs
		// once at start.
		if len(calls) != 1 || <-calls != p.TaskID {
			t.Fatal("missing startup refresh")
		}
		n := webhook.Notice{Event: "push", Repo: p.Repo, Ref: "refs/heads/other"}
		h.HandleNotice(ctx, n)
		time.Sleep(time.Minute)
		n.Ref = "refs/heads/" + p.BaseBranch
		h.HandleNotice(ctx, n)
		time.Sleep(20 * time.Second)
		h.HandleNotice(ctx, n)
		time.Sleep(29 * time.Second)
		synctest.Wait()
		if len(calls) != 0 {
			t.Fatal("unrelated or premature refresh")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if len(calls) != 1 || <-calls != p.TaskID {
			t.Fatal("missing or duplicate refresh")
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(calls) != 1 || <-calls != p.TaskID {
			t.Fatal("missing hourly refresh")
		}
		p.CIState = "failed"
		if err := st.RecordCI(ctx, p, "stale_base", "moved", nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(calls) != 1 || <-calls != p.TaskID {
			t.Fatal("missing stale base refresh")
		}
		cancel()
		h.wg.Wait()
	})
}
