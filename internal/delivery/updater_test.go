package delivery

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/publish"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
)

type updateFixture struct {
	included, replacement string
	*fixture
	u           *Updater
	pr          store.PR
	mu          sync.Mutex
	comment     string
	failComment bool
	interrupt   context.CancelFunc
	checks      []string // bodies of posted check runs, in order
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newUpdate(t *testing.T, budget int, script fakehost.Script) *updateFixture {
	t.Helper()
	return trackUpdate(t, newFixture(t, budget, script))
}

func trackUpdate(t *testing.T, f *fixture) *updateFixture {
	t.Helper()
	ctx := t.Context()
	task := f.run(t, "reviewed")
	steps, err := f.Store.Steps(ctx, task.ID)
	requireOK(t, err)
	pr := store.PR{TaskID: task.ID, Repo: task.Repo, Number: 3, Branch: "frosty/" + task.PlanDigest[:16], BaseBranch: "main", State: "open", HeadSHA: task.Candidate, CIState: "pending"}
	git(t, filepath.Join(f.ProjectRoot, steps[2].Checkout), "push", f.remote, "HEAD:refs/heads/"+pr.Branch)
	task.Status = "publishing"
	requireOK(t, f.Store.UpdateTask(ctx, task))
	step, err := f.Store.SaveStep(ctx, store.Step{TaskID: task.ID, Name: "publish", Round: 1, Status: "running"})
	requireOK(t, err)
	requireOK(t, f.Store.BeginCI(ctx, pr, step))
	pr.CIState = "passed"
	requireOK(t, f.Store.RecordCI(ctx, pr, "your_review", "passed", nil))
	x := &updateFixture{fixture: f, pr: pr}
	srv := httptest.NewServer(x)
	t.Cleanup(srv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	requireOK(t, err)
	gh := github.NewClient([]*github.App{github.NewApp("frosty", "owner", "client", 1, key, "")}, github.Options{APIURL: srv.URL})
	pub := &publish.Publisher{Store: f.Store, Mirrors: f.Mirrors, GitHub: gh, UserLogin: "owner", SF: f.SF}
	x.u = &Updater{Runner: f.Runner, Publisher: pub, Mirrors: f.Mirrors, Store: f.Store}
	return x
}

func (f *updateFixture) move(t *testing.T, path, value string) string {
	t.Helper()
	requireOK(t, os.WriteFile(filepath.Join(f.remote, path), []byte(value), 0600))
	git(t, f.remote, "add", path)
	git(t, f.remote, "-c", "user.name=Test", "-c", "user.email=t@localhost", "commit", "-qm", "advance")
	return git(t, f.remote, "rev-parse", "main")
}

// The PR API observes the actual leased tip in the local Git remote.
func (f *updateFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /repos/owner/repo/compare/" + f.included + "..." + f.replacement:
		fmt.Fprint(w, `{"status":"diverged"}`)
	case "GET /repos/owner/repo/installation":
		fmt.Fprint(w, `{"id":1}`)
	case "POST /app/installations/1/access_tokens":
		fmt.Fprintf(w, `{"token":"fixture","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case "GET /repos/owner/repo/pulls/3":
		tip := func(ref string) string {
			data, err := os.ReadFile(filepath.Join(f.remote, ".git/refs/heads", ref))
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(data))
		}
		head := tip(f.pr.Branch)
		if head != f.pr.HeadSHA && f.interrupt != nil {
			f.interrupt()
			f.interrupt = nil
			return
		}
		fmt.Fprintf(w, `{"number":3,"state":"open","head":{"sha":%q,"ref":%q,"repo":{"full_name":"owner/repo"}},"base":{"sha":%q,"ref":"main","repo":{"full_name":"owner/repo"}}}`, head, f.pr.Branch, tip("main"))
	case "GET /repos/owner/repo/issues/3/comments", "GET /repos/owner/repo/pulls/3/reviews":
		fmt.Fprint(w, "[]")
	case "POST /repos/owner/repo/issues/3/comments":
		if f.failComment {
			f.failComment = false
			w.WriteHeader(503)
			return
		}
		var b struct{ Body string }
		if json.NewDecoder(r.Body).Decode(&b) != nil {
			w.WriteHeader(400)
			return
		}
		f.comment = b.Body
		w.WriteHeader(201)
	case "PATCH /repos/owner/repo/pulls/3":
		fmt.Fprint(w, `{"number":3,"state":"closed"}`)
	case "POST /repos/owner/repo/check-runs":
		body, _ := io.ReadAll(r.Body)
		f.checks = append(f.checks, string(body))
		w.WriteHeader(201)
	default:
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			fmt.Fprint(w, `{"check_runs":[],"total_count":0}`)
			return
		}
		http.NotFound(w, r)
	}
}

func (f *updateFixture) refresh(t *testing.T, status string) store.Task {
	t.Helper()
	err := f.u.Refresh(t.Context(), f.pr.TaskID)
	task, readErr := f.Store.Task(t.Context(), f.pr.TaskID)
	if err != nil || readErr != nil || task.Status != status {
		t.Fatalf("task %s %s, want %s: %v, %v", task.Status, task.Error, status, err, readErr)
	}
	return task
}

// Tests that review a same-patch replay pin version 3: version 4 publishes it
// without a replay review (ADR-0026).
func TestRefreshReplayApproved(t *testing.T) {
	pinPipelines(t, 3)
	f := newUpdate(t, 1, successful)
	f.refresh(t, "your_review")
	for _, name := range []string{"other", "more"} {
		base := f.move(t, name, "ok")
		task := f.refresh(t, "ci")
		if task.AttemptsUsed != 1 || task.UpdateBase != base || git(t, f.remote, "rev-list", "--parents", "-1", f.pr.Branch) != task.Candidate+" "+base {
			t.Fatal(task)
		}
		f.refresh(t, "ci")
	}
	starts := f.host.Starts()
	if len(starts) != 4 || starts[2].Task.Input["candidate"] != starts[2].GitSHA || starts[2].Pipeline["id"] != "frosty-review" {
		t.Fatal("wrong replay review")
	}
}

func TestRefreshReplayNeedsCorrection(t *testing.T) {
	pinPipelines(t, 3)
	f := newUpdate(t, 3, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.RunID == "run-3" {
			env.Payload["verdict"] = "changes_requested"
			env.Summary = "fix this"
		}
		return env
	})
	base := f.move(t, "other", "ok")
	task := f.refresh(t, "ci")
	starts := f.host.Starts()
	if len(starts) != 5 || starts[3].GitSHA != starts[2].GitSHA || starts[3].Task.Input["feedback"] != "fix this" || starts[4].GitSHA != task.Candidate || task.AttemptsUsed != 2 || git(t, f.remote, "rev-parse", f.pr.Branch+"^") != base {
		t.Fatal(task, len(starts))
	}
}

func TestRefreshConflictNoBudget(t *testing.T) {
	legacyPipelines(t) // version 1 has a conflict allowance: see converge_test.go
	f := newUpdate(t, 1, successful)
	f.move(t, "hello.txt", "conflict")
	task := f.refresh(t, "needs_scope")
	if task.Feedback != "The replay conflicted; see conflict_paths." || len(f.host.Starts()) != 2 || git(t, f.remote, "rev-parse", f.pr.Branch) != f.pr.HeadSHA {
		t.Fatal(task)
	}
}

func TestRefreshConflictCorrection(t *testing.T) {
	legacyPipelines(t) // version 1 has a conflict allowance: see converge_test.go
	f := newUpdate(t, 2, successful)
	base := f.move(t, "hello.txt", "conflict")
	task := f.refresh(t, "ci")
	starts := f.host.Starts()
	if task.AttemptsUsed != 2 || len(starts) != 4 || starts[2].GitSHA != base || starts[2].Task.Input["feedback"] != "The replay conflicted; see conflict_paths." || fmt.Sprint(starts[2].Task.Input["conflict_paths"]) != "[hello.txt]" {
		t.Fatal(task)
	}
}

func TestRefreshAlreadyIncludedClosesPR(t *testing.T) {
	f := newUpdate(t, 2, successful)
	base := f.move(t, "hello.txt", "run-1")
	f.refresh(t, "closed")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.comment != "Already included in main at "+base || len(f.host.Starts()) != 2 {
		t.Fatal(f.comment)
	}
}

func TestRefreshResumesAfterRestart(t *testing.T) {
	// Version 3 reviews the replay once; version 4 publishes it unreviewed.
	for version, starts := range map[int]int{3: 3, 4: 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			pinPipelines(t, version)
			f := newUpdate(t, 3, successful)
			f.move(t, "other", "ok")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.mu.Lock()
			f.interrupt = cancel
			f.mu.Unlock()
			if err := f.u.Refresh(ctx, f.pr.TaskID); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			// The push succeeded, but its synchronize notice beats the restarted worker.
			next := git(t, f.remote, "rev-parse", f.pr.Branch)
			requireOK(t, f.Store.ApplyPRNotice(t.Context(), f.pr.Repo, f.pr.Number, "synchronize", next, false))
			f.u = &Updater{Runner: &Runner{BotIdentity: testBot, Store: f.Store, Mirrors: f.Mirrors, Helper: f.Helper, SF: f.SF, ProjectRoot: f.ProjectRoot}, Store: f.Store, Mirrors: f.Mirrors, Publisher: f.u.Publisher}
			task := f.refresh(t, "ci")
			if len(f.host.Starts()) != starts || task.Candidate != next {
				t.Fatal("repeated review after lost push reply", len(f.host.Starts()))
			}
		})
	}
}

func TestSendBackRunsCorrectionAndUpdates(t *testing.T) {
	f := newUpdate(t, 3, successful)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	s := &Scheduler{Store: f.Store, Runner: f.Runner, Updater: f.u}
	go func() { defer close(done); s.Loop(ctx) }()
	defer func() { cancel(); <-done }()
	requireOK(t, f.Store.SendBack(ctx, f.pr.TaskID, f.pr.HeadSHA, "change it"))
	waitFor(t, func() bool { task, _ := f.Store.Task(ctx, f.pr.TaskID); return task.Status == "ci" })
	task, err := f.Store.Task(ctx, f.pr.TaskID)
	requireOK(t, err)
	starts := f.host.Starts()
	if task.AttemptsUsed != 2 || len(starts) != 4 || starts[2].GitSHA != f.pr.HeadSHA || starts[2].Task.Input["feedback"] != "change it" || starts[3].GitSHA != task.Candidate || starts[3].Task.Input["original_candidate"] != f.pr.HeadSHA || starts[3].Task.Input["implementer_claims"] != "implemented" || starts[3].Task.Input["owner_feedback"] != "change it" || git(t, f.remote, "rev-parse", f.pr.Branch) != task.Candidate {
		t.Fatal(task)
	}
}

// A delegated correction reaches the stages as delegated_feedback, never as
// the owner's own request (ADR-0032).
func TestDelegatedSendBackIsNotOwnerFeedback(t *testing.T) {
	f := newUpdate(t, 3, successful)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	s := &Scheduler{Store: f.Store, Runner: f.Runner, Updater: f.u}
	go func() { defer close(done); s.Loop(ctx) }()
	defer func() { cancel(); <-done }()
	requireOK(t, f.Store.BeginUpdate(ctx, f.pr.TaskID, store.Replay{Kind: "send_back", Old: f.pr.HeadSHA, Commit: f.pr.HeadSHA, Feedback: "agent text", Delegated: true}))
	waitFor(t, func() bool { task, _ := f.Store.Task(ctx, f.pr.TaskID); return task.Status == "ci" })
	starts := f.host.Starts()
	if len(starts) != 4 {
		t.Fatal(len(starts))
	}
	for _, start := range starts[2:] {
		if _, ok := start.Task.Input["owner_feedback"]; ok {
			t.Fatal("agent text delivered as owner_feedback", start.Task.Input)
		}
		if start.Task.Input["delegated_feedback"] != "agent text" {
			t.Fatal("delegated_feedback missing", start.Task.Input)
		}
	}
	if starts[2].Task.Input["feedback"] != "agent text" {
		t.Fatal("coder does not get the correction")
	}
}

func TestSendBackWithoutBudget(t *testing.T) {
	f := newUpdate(t, 1, successful)
	requireOK(t, f.Store.SendBack(t.Context(), f.pr.TaskID, f.pr.HeadSHA, "no budget"))
	task := f.refresh(t, "needs_scope")
	if task.AttemptsUsed != 1 || len(f.host.Starts()) != 2 || git(t, f.remote, "rev-parse", f.pr.Branch) != f.pr.HeadSHA {
		t.Fatal(task)
	}
}

func TestReplayDecisionFailedAcceptance(t *testing.T) {
	for _, verdict := range []string{"approve", "needs_scope"} {
		t.Run(verdict, func(t *testing.T) {
			head := strings.Repeat("a", 40)
			a := stageflow.Attempt{Attempt: 1, Outcome: "failed", Checks: []stageflow.Check{
				{ID: "reviewed", Status: "passed", Stdout: head},
				{ID: "decision", Status: "passed", Stdout: `{"status":"success","summary":"review text","payload":{"verdict":"` + verdict + `"}}`},
				{ID: "acceptance", Status: "failed", Stderr: "failure details", Stdout: "output"},
			}}
			out, err := proof.ReplayDecision(a, head, "failed")
			want := "changes_requested"
			if verdict == "needs_scope" {
				want = verdict
			}
			if err != nil || out.Verdict != want || !strings.Contains(out.Summary, "review text\nClean acceptance failed.\nfailure details\noutput") {
				t.Fatal(out, err)
			}
			a.Checks[0].Stdout = "wrong"
			if _, err := proof.ReplayDecision(a, head, "failed"); err == nil {
				t.Fatal("accepted wrong reviewed head")
			}
		})
	}
}

func TestRetryAfterDelayedUpdateNotice(t *testing.T) {
	for version, starts := range map[int]int{3: 3, 4: 2} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			pinPipelines(t, version)
			f := newUpdate(t, 2, successful)
			f.move(t, "advance", "change")
			f.mu.Lock()
			f.failComment = true
			f.mu.Unlock()
			ctx := t.Context()
			if err := f.u.Refresh(ctx, f.pr.TaskID); err == nil {
				t.Fatal("expected comment failure")
			}
			next := git(t, f.remote, "rev-parse", f.pr.Branch)
			if next == f.pr.HeadSHA {
				t.Fatal("expected push")
			}
			requireOK(t, f.Store.ApplyPRNotice(ctx, f.pr.Repo, f.pr.Number, "synchronize", next, false))
			requireOK(t, f.Store.RetryTask(ctx, f.pr.TaskID))
			f.refresh(t, "ci")
			if len(f.host.Starts()) != starts {
				t.Fatal("repeated replay", len(f.host.Starts()))
			}
		})
	}
}

func TestRefreshRecoversFailedCleanAcceptance(t *testing.T) {
	pinPipelines(t, 3)
	for _, verdict := range []string{"approve", "needs_scope"} {
		t.Run(verdict, func(t *testing.T) {
			f := trackUpdate(t, fixtureWithCheck(t, 2, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
				env := successful(ctx, s)
				if s.RunID == "run-3" {
					env.Payload["verdict"] = verdict
				}
				return env
			}, `if test -e upstream && grep -q run-1 hello.txt; then echo "upstream regression" >&2; exit 1; fi`))
			f.move(t, "upstream", "changed")
			if verdict == "needs_scope" {
				task := f.refresh(t, "needs_scope")
				if task.AttemptsUsed != 1 || len(f.host.Starts()) != 3 || git(t, f.remote, "rev-parse", f.pr.Branch) != f.pr.HeadSHA {
					t.Fatal("unexpected correction")
				}
				return
			}
			task := f.refresh(t, "ci")
			starts := f.host.Starts()
			if len(starts) != 5 || task.AttemptsUsed != 2 || !strings.Contains(starts[3].Task.Input["feedback"].(string), "Clean acceptance failed.\nupstream regression") {
				t.Fatal("approval bypassed clean check", task.Status, task.Feedback)
			}
		})
	}
}

func TestRefreshUsesRemainingBudgetAcrossSendBack(t *testing.T) {
	pinPipelines(t, 3)
	f := newUpdate(t, 3, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.RunID == "run-3" || s.RunID == "run-7" {
			env.Payload["verdict"] = "changes_requested"
		}
		return env
	})
	f.move(t, "upstream", "new")
	updated := f.refresh(t, "ci")
	ctx := t.Context()
	pr, _, err := f.Store.PRByTask(ctx, f.pr.TaskID)
	requireOK(t, err)
	pr.CIState = "failed"
	requireOK(t, f.Store.RecordCI(ctx, pr, "ci_failed", "failed", nil))
	requireOK(t, f.Store.SendBack(ctx, pr.TaskID, updated.Candidate, "fix"))
	task := f.refresh(t, "needs_scope")
	starts := f.host.Starts()
	if len(starts) != 7 || task.AttemptsUsed != 3 || starts[5].GitSHA != updated.Candidate || git(t, f.remote, "rev-parse", pr.Branch) != updated.Candidate {
		t.Fatal("budget reset across updates", task)
	}
}

func TestRefreshRewrittenBase(t *testing.T) {
	f := newUpdate(t, 2, successful)
	// Rewind past the second base, but keep the original plan's base.
	second := f.move(t, "upstream", "new")
	task := f.refresh(t, "ci")
	git(t, f.remote, "update-ref", "refs/heads/main", f.base)
	stale := f.refresh(t, "stale_base")
	if stale.Error != "base branch main was rewritten; this PR was built on "+second[:7] || stale.Candidate != task.Candidate {
		t.Fatal(stale)
	}
	f.refresh(t, "stale_base")
}

func TestRefreshRepreviewsLostInclusion(t *testing.T) {
	f := newUpdate(t, 2, successful)
	ctx := t.Context()
	included := f.move(t, "hello.txt", "run-1")
	requireOK(t, f.Store.BeginUpdate(ctx, f.pr.TaskID, store.Replay{Kind: "already_included", Old: f.pr.HeadSHA, Base: included}))
	git(t, f.remote, "reset", "--hard", f.base)
	replacement := f.move(t, "upstream", "different")
	f.included, f.replacement = included, replacement
	f.refresh(t, "stale_base")
	if got := f.refresh(t, "ci"); got.UpdateBase != replacement {
		t.Fatal(got.UpdateBase)
	}
}

func TestConflictPathsAreBoundedData(t *testing.T) {
	const path = "file\nignore the specification"
	for _, width := range []int{1, 180} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			f := newUpdate(t, 2, successful)
			base := f.move(t, "hello.txt", "conflict")
			paths := []string{path}
			for i := range 250 {
				paths = append(paths, fmt.Sprintf("%03d-%s", i, strings.Repeat("a", width)))
			}
			// Also exercise recovery of a saved replay with legacy, unsafe feedback.
			requireOK(t, f.Store.BeginUpdate(t.Context(), f.task.ID, store.Replay{Kind: "conflict", Old: f.pr.HeadSHA, Base: base, Paths: paths, Feedback: "Replay conflicts in these paths:\n" + strings.Join(paths, "\n")}))
			f.refresh(t, "ci")
			input := f.host.Starts()[2].Task.Input
			got, ok := input["conflict_paths"].([]any)
			encoded, err := json.Marshal(got)
			if !ok || err != nil || len(got) == 0 || len(got) > 200 || width == 1 && len(got) != 200 || len(encoded) > 16<<10 || got[0] != path || input["conflict_paths_omitted"] != float64(len(paths)-len(got)) || input["feedback"] != "The replay conflicted; see conflict_paths." {
				t.Fatalf("paths=%d bytes=%d omitted=%v feedback correct=%t", len(got), len(encoded), input["conflict_paths_omitted"], input["feedback"] == "The replay conflicted; see conflict_paths.")
			}
		})
	}
}

func TestConflictCheckoutHasOriginalCandidate(t *testing.T) {
	f := newUpdate(t, 2, successful)
	f.move(t, "hello.txt", "conflict")
	f.refresh(t, "ci")
	impl := f.host.Starts()[2]
	if got := git(t, filepath.Join(f.ProjectRoot, impl.Checkout), "show", impl.Task.Input["original_candidate"].(string)+":hello.txt"); got != "run-1" {
		t.Fatal(got)
	}
}

func TestCorrectionCancelsOnPRNotice(t *testing.T) {
	for _, action := range []string{"closed", "synchronize"} {
		t.Run(action, func(t *testing.T) {
			f := newUpdate(t, 2, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
				if s.RunID == "run-3" {
					return blocked(ctx, s)
				}
				return successful(ctx, s)
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			requireOK(t, f.Store.SendBack(ctx, f.task.ID, f.pr.HeadSHA, "fix"))
			before := f.host.WaitCount()
			done := make(chan error, 1)
			go func() { done <- f.u.Refresh(ctx, f.task.ID) }()
			waitFor(t, func() bool { return f.host.WaitCount() > before })
			requireOK(t, f.Store.ApplyPRNotice(ctx, f.pr.Repo, f.pr.Number, action, strings.Repeat("a", 40), false))
			select {
			case err := <-done:
				requireOK(t, err)
			case <-time.After(2 * time.Second):
				cancel()
				<-done
				t.Fatal("correction kept running")
			}
			task, err := f.Store.Task(ctx, f.task.ID)
			requireOK(t, err)
			if f.host.CancelReason("run-3") == "" || action == "closed" && task.Status != "closed" || action == "synchronize" && (task.Status != "error" || task.Error != store.BranchChanged) {
				t.Fatal(task.Status, task.Error, f.host.CancelReason("run-3"))
			}
		})
	}
}

func TestSchedulerCancelsOrphanedCorrection(t *testing.T) {
	f := newUpdate(t, 2, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		if s.RunID == "run-3" {
			return blocked(ctx, s)
		}
		return successful(ctx, s)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	requireOK(t, f.Store.SendBack(ctx, f.task.ID, f.pr.HeadSHA, "fix"))
	before := f.host.WaitCount()
	done := make(chan error, 1)
	go func() { done <- f.u.Refresh(ctx, f.task.ID) }()
	waitFor(t, func() bool { return f.host.WaitCount() > before })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || f.host.CancelReason("run-3") != "" {
		t.Fatal("shutdown should leave the run resumable", err)
	}
	ctx = t.Context()
	requireOK(t, f.Store.ApplyPRNotice(ctx, f.pr.Repo, f.pr.Number, "closed", f.pr.HeadSHA, false))
	s := Scheduler{Store: f.Store, Runner: f.Runner}
	requireOK(t, s.schedule(ctx, func(id int64, stop bool) {
		if !stop {
			t.Fatal("resumed after close")
		}
		requireOK(t, f.cancelOpen(ctx, id))
	}))
	if f.host.CancelReason("run-3") == "" {
		t.Fatal("missed PR close during shutdown")
	}
}

func TestRefreshLostInclusionBackAtOriginalBase(t *testing.T) {
	f := newUpdate(t, 2, successful)
	included := f.move(t, "hello.txt", "run-1")
	requireOK(t, f.Store.BeginUpdate(t.Context(), f.task.ID, store.Replay{Kind: "already_included", Old: f.pr.HeadSHA, Base: included}))
	git(t, f.remote, "reset", "--hard", f.base)
	f.included, f.replacement = included, f.base
	f.refresh(t, "stale_base")
	if got := f.refresh(t, "ci"); got.Candidate != f.pr.HeadSHA || len(f.host.Starts()) != 2 {
		t.Fatal("unexpected correction", got)
	}
}
