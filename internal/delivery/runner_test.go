package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bketelsen/frosty/internal/delivery/proof"
	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/pipelines"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
)

type fixture struct {
	*Runner
	host              *fakehost.Host
	base, remote, url string
	task              store.Task
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(args, err, string(b))
	}
	return strings.TrimSpace(string(b))
}

func successful(ctx context.Context, s fakehost.Step) stageflow.Envelope {
	env := stageflow.Envelope{Status: "success", Summary: "implemented", Payload: map[string]any{}}
	if s.StageID == "implement" {
		if err := os.WriteFile(filepath.Join(s.Checkout, "hello.txt"), []byte(s.RunID), 0600); err != nil {
			return stageflow.Envelope{Status: "failure"}
		}
	} else {
		env.Summary = "looks good"
		env.Payload["verdict"] = "approve"
		if err := os.WriteFile(filepath.Join(s.ArtifactDir, "pr-summary.md"), []byte("PR text"), 0600); err != nil {
			return stageflow.Envelope{Status: "failure"}
		}
		env.Artifacts = []string{fmt.Sprintf("stages/review/attempts/%d/artifacts/pr-summary.md", s.Attempt)}
	}
	return env
}

func testBot(context.Context, string) (string, string, error) {
	return "snow[bot]", "123+snow[bot]@users.noreply.github.com", nil
}

func newFixture(t *testing.T, budget int, script fakehost.Script) *fixture {
	t.Helper()
	return fixtureWithCheck(t, budget, script, draft().Check)
}
func fixtureWithCheck(t *testing.T, budget int, script fakehost.Script, check string) *fixture {
	t.Helper()
	d := draft()
	d.Title = "feat: say hello"
	d.Budget = budget
	d.Check = check
	return fixtureWithDraft(t, d, script)
}

func fixtureWithDraft(t *testing.T, d store.Draft, script fakehost.Script) *fixture {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	root := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "base", "--allow-empty")
	base := git(t, dir, "rev-parse", "HEAD")
	git(t, dir, "config", "--global", "url.file://"+dir+".insteadOf", "https://github.com/owner/repo.git")
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	url, h := fakehost.New(t, root, script)
	sf := stageflow.New(url, "", nil, nil)
	t.Cleanup(sf.Close)
	r := &Runner{BotIdentity: testBot, Store: st, SF: sf, ProjectRoot: root, Helper: gitops.NewLocalHelper(root), Mirrors: &gitops.Mirrors{Dir: t.TempDir()}}
	task := queue(t, st, d, base)
	return &fixture{Runner: r, host: h, task: task, base: base, remote: dir, url: url}
}

// planVersion is the pipelines version queue binds. legacyPipelines pins a
// test to version 0, which plans approved before ADR-0021 keep.
var planVersion = pipelines.Current

func legacyPipelines(t *testing.T) {
	t.Helper()
	pinPipelines(t, 0)
}

// pinPipelines makes queue bind an older pipelines version for one test.
func pinPipelines(t *testing.T, version int) {
	t.Helper()
	planVersion = version
	t.Cleanup(func() { planVersion = pipelines.Current })
}

func queue(t *testing.T, st *store.Store, d store.Draft, sha string) store.Task {
	t.Helper()
	ctx := t.Context()
	p, err := proof.BuildPlanVersion(ctx, d, sha, planVersion)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := digest.Canonical(p)
	pd, _ := digest.Of(p)
	bd, _ := BatchDigest([]Plan{p})
	b, err := st.CreateBatch(ctx, bd, []store.Task{{Repo: p.Repo, Name: p.Name, Title: p.Title, Budget: p.Budget, PlanJSON: string(j), PlanDigest: pd}})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.DecideBatch(ctx, b.ID, bd, "approved", "owner"); err != nil {
		t.Fatal(err)
	}
	_, tasks, err := st.Batch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	return tasks[0]
}

func (f *fixture) run(t *testing.T, want string) store.Task {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := f.Run(ctx, f.task.ID)
	got, readErr := f.Store.Task(ctx, f.task.ID)
	if readErr != nil || got.Status != want || err != nil && want != "error" {
		t.Fatalf("status=%q want=%q error=%q run=%v read=%v", got.Status, want, got.Error, err, readErr)
	}
	return got
}

func TestRunnerHappyPath(t *testing.T) {
	f := newFixture(t, 4, successful)
	git(t, f.remote, "-c", "user.name=Test", "-c", "user.email=test@localhost", "commit", "-qm", "later", "--allow-empty")
	got := f.run(t, "reviewed")
	steps, err := f.Store.Steps(t.Context(), got.ID)
	if err != nil || len(steps) != 3 || steps[1].Name != "acceptance" || steps[1].Outcome != "passed" || got.AttemptsUsed != 1 || got.Round != 1 || got.Verdict != "approve" || got.Summary != "looks good" || got.PRSummary != "PR text" {
		t.Fatal(got, steps, err)
	}
	if parents := git(t, filepath.Join(f.ProjectRoot, steps[2].Checkout), "rev-list", "--parents", "-1", "HEAD"); parents != got.Candidate+" "+f.base {
		t.Fatal(parents)
	}
	f.run(t, "reviewed")
	starts := f.host.Starts()
	if len(starts) != 2 || starts[0].Task.Input["approval"] != got.PlanDigest || starts[0].GitSHA != f.base || starts[1].GitSHA != got.Candidate {
		t.Fatal("wrong chain")
	}
	for _, req := range starts {
		id := req.Task.GitIdentity
		if id == nil || id.Name != "snow[bot]" || id.Email != "123+snow[bot]@users.noreply.github.com" {
			t.Fatal("wrong bot identity", id)
		}
	}
	const ident = "snow[bot] <123+snow[bot]@users.noreply.github.com>"
	if info := git(t, filepath.Join(f.ProjectRoot, steps[2].Checkout), "show", "-s", "--format=%an <%ae>%n%cn <%ce>%n%B", "HEAD"); info != ident+"\n"+ident+"\nfeat: say hello" {
		t.Fatal(info)
	}
}

func TestRunnerCorrectionRound(t *testing.T) {
	f := newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.RunID == "run-1" && s.Attempt == 1 {
			os.Remove(filepath.Join(s.Checkout, "hello.txt"))
		}
		if s.RunID == "run-2" {
			env.Payload["verdict"] = "changes_requested"
			env.Summary = "fix docs"
		}
		return env
	})
	fetches := 0
	f.Mirrors.Tokens = func(context.Context, string) (string, error) { fetches++; return "", nil }
	got := f.run(t, "reviewed")
	if fetches != 1 {
		t.Errorf("fetched mirror %d times", fetches)
	}
	starts := f.host.Starts()
	if len(starts) != 4 || got.Round != 2 || got.AttemptsUsed != 3 || starts[2].Task.Input["feedback"] != "fix docs" || starts[2].GitSHA != starts[1].GitSHA || starts[3].Task.Input["implementation_run"] != "run-3" || starts[3].Task.Input["attempt"] != float64(1) {
		t.Fatal("bad corrections", got)
	}
	stage := starts[2].Pipeline["stages"].([]any)[0].(map[string]any)
	if stage["on_verify_fail"].(map[string]any)["max_attempts"] != float64(2) {
		t.Fatal("wrong remaining budget")
	}
}

func verdict(v string) fakehost.Script {
	return func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.StageID == "review" {
			env.Payload["verdict"] = v
		}
		return env
	}
}

func TestRunnerBudgetExhausted(t *testing.T) {
	f := newFixture(t, 2, verdict("changes_requested"))
	if got := f.run(t, "budget_exhausted"); got.AttemptsUsed != 2 || len(f.host.Starts()) != 4 {
		t.Fatal(got)
	}
}

func TestRunnerNeedsScope(t *testing.T) {
	f := newFixture(t, 4, verdict("needs_scope"))
	if got := f.run(t, "needs_scope"); got.Verdict != "needs_scope" || len(f.host.Starts()) != 2 {
		t.Fatal(got)
	}
}

// Frosty's Apps cannot push workflow files, and granting that would let an
// unreviewed branch workflow read the repository's secrets (ADR-0018). A
// candidate that touches .github/workflows stops before review spends budget.
func TestRunnerStopsWorkflowChangesBeforeReview(t *testing.T) {
	f := newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.StageID == "implement" {
			dir := filepath.Join(s.Checkout, ".github", "workflows")
			if os.MkdirAll(dir, 0700) != nil || os.WriteFile(filepath.Join(dir, "pr-title.yml"), []byte("on: pull_request\n"), 0600) != nil {
				return stageflow.Envelope{Status: "failure"}
			}
		}
		return env
	})
	got := f.run(t, "publish_refused")
	if got.Error != proof.WorkflowRefusal([]string{".github/workflows/pr-title.yml"}) || got.Candidate == "" || got.AttemptsUsed != 1 || got.FinishedAt == nil {
		t.Fatalf("error %q candidate %q attempts %d", got.Error, got.Candidate, got.AttemptsUsed)
	}
	if starts := f.host.Starts(); len(starts) != 1 {
		t.Fatalf("%d Stageflow runs; review must not start", len(starts))
	}
	f.run(t, "publish_refused")
	if starts := f.host.Starts(); len(starts) != 1 {
		t.Fatal("a rerun started another Stageflow run")
	}
}

func TestRunnerReviewsOtherGitHubFiles(t *testing.T) {
	f := newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		if s.StageID == "implement" {
			if os.MkdirAll(filepath.Join(s.Checkout, ".github"), 0700) != nil || os.WriteFile(filepath.Join(s.Checkout, ".github", "dependabot.yml"), []byte("version: 2\n"), 0600) != nil {
				return stageflow.Envelope{Status: "failure"}
			}
		}
		return env
	})
	f.run(t, "reviewed")
}

func TestRunnerResumesAfterLostStartReply(t *testing.T) {
	f := newFixture(t, 4, successful)
	f.host.LoseNextStartReply()
	f.run(t, "reviewed")
	if len(f.host.Starts()) != 2 {
		t.Fatal("duplicate start")
	}
	steps, err := f.Store.Steps(t.Context(), f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkLookups(t, f, steps[0], 1)
}

func starting(t *testing.T, f *fixture) store.Step {
	t.Helper()
	st, err := f.Store.SaveStep(t.Context(), store.Step{TaskID: f.task.ID, Name: "implement", Round: 1, Status: "starting", Checkout: ".frosty/1/implement-1-1", StageflowTaskID: "frosty-1-implement-1-1"})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRunnerRestartsStepWhenRunNeverStarted(t *testing.T) {
	f := newFixture(t, 4, successful)
	step := starting(t, f)
	if err := os.MkdirAll(filepath.Join(f.ProjectRoot, step.Checkout), 0700); err != nil {
		t.Fatal(err)
	}
	f.run(t, "reviewed")
	if len(f.host.Starts()) != 2 {
		t.Fatal("wrong run count")
	}
}

func TestRunnerResumesPersistedStartingStep(t *testing.T) {
	d := draft()
	d.Title = "feat: say hello"
	f := fixtureWithDraft(t, d, successful)
	ctx := t.Context()
	step := starting(t, f)
	if err := f.Mirrors.Fetch(ctx, f.task.Repo, f.base); err != nil {
		t.Fatal(err)
	}
	bundle, err := f.Mirrors.Bundle(ctx, f.task.Repo, f.base)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if err = f.Helper.Create(ctx, step.Checkout, f.base, bundle); err != nil {
		t.Fatal(err)
	}
	plan, err := StoredPlan(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	req, err := proof.Request(plan, f.task.PlanDigest, f.ProjectRoot, step, f.base, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Task.GitIdentity = &stageflow.GitIdentity{Name: "snow[bot]", Email: "123+snow[bot]@users.noreply.github.com"}
	f.host.LoseNextStartReply()
	if _, err = f.SF.StartRun(ctx, req); !errors.Is(err, stageflow.ErrUncertain) {
		t.Fatal(err)
	}
	task := f.run(t, "reviewed")
	steps, err := f.Store.Steps(ctx, task.ID)
	requireOK(t, err)
	_, err = PublicationEvidence(ctx, f.SF, task, plan, steps)
	requireOK(t, err)
	if len(f.host.Starts()) != 2 {
		t.Fatal("duplicate start after restart")
	}
}

func TestRunnerDistinguishesRejectedAndUncertain(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		f := newFixture(t, 4, successful)
		f.host.RejectNext(stageflow.Rejection{Status: 400, Message: "rejected"})
		f.run(t, "error")
		if len(f.host.Starts()) != 0 {
			t.Fatal("replayed rejection")
		}
		if err := f.Store.RetryTask(t.Context(), f.task.ID); err != nil {
			t.Fatal(err)
		}
		f.run(t, "reviewed")
	})
	t.Run("uncertain without run", func(t *testing.T) {
		f := newFixture(t, 4, successful)
		var dropped atomic.Bool
		f.SF = stageflow.New(f.url, "", &http.Client{Transport: intercept(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil && !dropped.Load() {
				body, err := io.ReadAll(r.Body)
				r.Body.Close()
				if err != nil {
					return nil, err
				}
				if bytes.Contains(body, []byte("start_run")) && !dropped.Swap(true) {
					return nil, errors.New("connection lost before dispatch")
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			return http.DefaultTransport.RoundTrip(r)
		})}, nil)
		t.Cleanup(f.SF.Close)
		f.run(t, "reviewed")
		if !dropped.Load() || len(f.host.Lookups()) != 1 || len(f.host.Starts()) != 2 {
			t.Fatal("unexpected runs or missing lookup")
		}
	})
	t.Run("plain SDK rejection", func(t *testing.T) {
		f := newFixture(t, 4, successful)
		f.host.PlainErrorNext("Input validation error: invalid arguments")
		got := f.run(t, "error")
		if !strings.Contains(got.Error, "invalid arguments") || len(f.host.Starts()) != 0 || len(f.host.Lookups()) != 0 {
			t.Fatal("unexpected runs")
		}
	})
}

func waitFor(t *testing.T, fn func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); !fn(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out")
		}
	}
}

func blocked(ctx context.Context, s fakehost.Step) stageflow.Envelope {
	<-ctx.Done()
	return stageflow.Envelope{}
}

func (f *fixture) background(t *testing.T) <-chan error {
	done := make(chan error, 1)
	go func() { done <- f.Run(t.Context(), f.task.ID) }()
	waitFor(t, func() bool { return f.host.WaitCount() > 0 })
	return done
}

type intercept func(*http.Request) (*http.Response, error)

func (i intercept) RoundTrip(r *http.Request) (*http.Response, error) { return i(r) }

func TestRunnerRetriesHostRestart(t *testing.T) {
	var first atomic.Bool
	f := newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		if !first.Swap(true) {
			return blocked(ctx, s)
		}
		return successful(ctx, s)
	})
	restarted := make(chan struct{})
	var dropped atomic.Bool
	f.SF = stageflow.New(f.url, "", &http.Client{Transport: intercept(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(b))
			if bytes.Contains(b, []byte("wait_run")) && !dropped.Swap(true) {
				resp, err := http.DefaultTransport.RoundTrip(r)
				if err != nil {
					return nil, err
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				<-restarted
				return nil, errors.New("connection lost")
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}, nil)
	t.Cleanup(f.SF.Close)
	done := f.background(t)
	waitFor(t, first.Load)
	f.host.Restart()
	resumed := f.host.Resume("run-1")
	close(restarted)
	if !resumed {
		t.Fatal("restart did not interrupt a running stage")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := f.Store.Task(t.Context(), f.task.ID)
	if err != nil || got.Status != "reviewed" {
		t.Fatal(got.Status, err)
	}
	if !dropped.Load() || len(f.host.Starts()) != 2 {
		t.Fatal("wait did not recover")
	}
}

func TestRunnerTransportBackoffDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		_, err := stageflow.Retry(t.Context(), func() (int, error) { calls++; return 0, errors.New("transport") })
		if err == nil || time.Since(start) != 10*time.Minute || calls < 3 || calls > 40 {
			t.Fatal(err, time.Since(start), calls)
		}
	})
}

func TestRunnerInterruptedIsRetryable(t *testing.T) {
	f := newFixture(t, 4, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		if s.RunID == "run-1" {
			return blocked(ctx, s)
		}
		return successful(ctx, s)
	})
	done := f.background(t)
	f.host.Restart()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("interrupted wait stuck")
	}
	got, err := f.Store.Task(t.Context(), f.task.ID)
	if err != nil || got.Status != "error" || !strings.Contains(got.Error, "the run was interrupted when Stageflow restarted") {
		t.Fatal(got, err)
	}
	if err = f.Store.RetryTask(t.Context(), got.ID); err != nil {
		t.Fatal(err)
	}
	got = f.run(t, "reviewed")
	starts := f.host.Starts()
	if len(starts) != 3 || starts[1].Task.ID != "frosty-1-implement-1-2" || f.host.CancelReason("run-1") != "interrupted; retried by Brian" || got.AttemptsUsed != 1 {
		t.Fatal("expected one replacement implement and one review", got.AttemptsUsed)
	}
}

func TestWithdrawCancelsRun(t *testing.T) {
	f := newFixture(t, 4, blocked)
	done := f.background(t)
	if err := f.Store.WithdrawTask(t.Context(), f.task.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("withdraw stuck")
	}
	got, err := f.Store.Task(t.Context(), f.task.ID)
	if err != nil || got.Status != "withdrawn" || f.host.CancelReason("run-1") != "withdrawn by Brian" {
		t.Fatal(got, err)
	}
}

func TestRunnerRejectsMismatchedCandidate(t *testing.T) {
	f := newFixture(t, 4, successful)
	// Alter only the final checked SHA in the Host's verification response.
	f.SF = stageflow.New(f.url, "", &http.Client{Transport: intercept(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if i := bytes.Index(data, []byte(`\"check_id\":\"checked\"`)); i >= 0 {
			stdout := []byte(`\"stdout\":\"`)
			if j := bytes.Index(data[i:], stdout); j >= 0 {
				copy(data[i+j+len(stdout):], strings.Repeat("b", 40))
			}
		}
		resp.Body = io.NopCloser(bytes.NewReader(data))
		return resp, nil
	})}, nil)
	t.Cleanup(f.SF.Close)
	got := f.run(t, "error")
	if got.AttemptsUsed != 1 || len(f.host.Starts()) != 1 || !strings.Contains(got.Error, "candidate and checked") {
		t.Fatal(got.Error)
	}

}

func TestRunnerRetriesTemporaryRejection(t *testing.T) {
	f := newFixture(t, 4, successful)
	f.host.RejectNext(stageflow.Rejection{Status: 503, Message: "busy"})
	f.run(t, "reviewed")
	if len(f.host.Starts()) != 2 {
		t.Fatal("wrong number of starts")
	}
}

func TestRunnerFailedAcceptanceConsumesBudget(t *testing.T) {
	f := newFixture(t, 2, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := successful(ctx, s)
		os.Rename(filepath.Join(s.Checkout, "hello.txt"), filepath.Join(s.Checkout, "other.txt"))
		return env
	})
	got := f.run(t, "budget_exhausted")
	steps, err := f.Store.Steps(t.Context(), got.ID)
	if err != nil || len(steps) != 2 || steps[1].Outcome != "failed" || got.AttemptsUsed != 2 || len(f.host.Starts()) != 1 {
		t.Fatal(got, steps, err)
	}
}

func TestProgressTracksHostRepairsAndCleanAcceptance(t *testing.T) {
	// One attempt spent last round, two completed repairs this round.
	v := stageflow.Verification{Attempts: []stageflow.Attempt{{Attempt: 1, Outcome: "failed"}, {Attempt: 2, Outcome: "failed"}}}
	if step, used := implementationProgress(v, 1, 4); step != "implement" || used != 3 {
		t.Fatal(step, used)
	}
	v.Attempts = append(v.Attempts, stageflow.Attempt{Attempt: 3, Status: "running", Checks: []stageflow.Check{{ID: "acceptance", Status: "running"}}})
	if step, used := implementationProgress(v, 1, 4); step != "acceptance" || used != 4 {
		t.Fatal(step, used)
	}
}

func (f *fixture) retryTask(t *testing.T) {
	t.Helper()
	if err := f.Store.RetryTask(t.Context(), f.task.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRetryStartsNewTryAfterFailedRun(t *testing.T) {
	f := newFixture(t, 3, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		if s.RunID == "run-1" || s.RunID == "run-3" {
			return stageflow.Envelope{Status: "failure"}
		}
		return successful(ctx, s)
	})
	if got := f.run(t, "error"); got.AttemptsUsed != 1 {
		t.Fatal(got.AttemptsUsed)
	}
	f.retryTask(t)
	if got := f.run(t, "error"); got.AttemptsUsed != 2 {
		t.Fatal(got.AttemptsUsed)
	}
	f.retryTask(t)
	got := f.run(t, "reviewed")
	steps, err := f.Store.Steps(t.Context(), got.ID)
	if err != nil || len(steps) != 5 || got.AttemptsUsed != 2 || got.Round != 1 {
		t.Fatal(got.AttemptsUsed, steps, err)
	}
	for _, i := range []int{0, 3} {
		if steps[i].Try != 1 || steps[i+1].Try != 2 || steps[i].Status != "failed" || steps[i].FinishedAt == nil || steps[i].Attempts != 1 {
			t.Fatal(steps[i])
		}
	}
	starts := f.host.Starts()
	if len(starts) != 4 {
		t.Fatal(len(starts))
	}
	for i, suffix := range []string{"implement-1-1", "implement-1-2", "review-1-1", "review-1-2"} {
		if starts[i].Task.ID != "frosty-1-"+suffix || starts[i].Checkout != ".frosty/1/"+suffix {
			t.Fatal(starts[i].Task.ID, starts[i].Checkout)
		}
	}
	if starts[1].Pipeline["stages"].([]any)[0].(map[string]any)["on_verify_fail"].(map[string]any)["max_attempts"] != float64(2) {
		t.Fatal("budget not reduced")
	}
}

func TestRetryExhaustsBudget(t *testing.T) {
	f := newFixture(t, 1, func(context.Context, fakehost.Step) stageflow.Envelope { return stageflow.Envelope{Status: "failure"} })
	f.run(t, "error")
	f.retryTask(t)
	if got := f.run(t, "budget_exhausted"); got.AttemptsUsed != 1 || len(f.host.Starts()) != 1 {
		t.Fatal(got.AttemptsUsed)
	}
}

func TestRetryResumesActiveRun(t *testing.T) {
	release := make(chan struct{})
	f := newFixture(t, 2, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		select {
		case <-release:
			return successful(ctx, s)
		case <-ctx.Done():
			return stageflow.Envelope{}
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx, f.task.ID) }()
	waitFor(t, func() bool { return f.host.WaitCount() == 1 })
	cancel()
	<-done
	task, err := f.Store.Task(t.Context(), f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Status = "error"
	if err = f.Store.UpdateTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	f.retryTask(t)
	go func() { done <- f.Run(t.Context(), f.task.ID) }()
	waitFor(t, func() bool { return f.host.WaitCount() == 2 })
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	task, err = f.Store.Task(t.Context(), task.ID)
	if err != nil || task.Status != "reviewed" || len(f.host.Starts()) != 2 || f.host.CancelReason("run-1") != "" {
		t.Fatal(task.Status, err)
	}
}

func TestRunnerCapacityBackoff(t *testing.T) {
	for _, code := range []string{"busy_capacity", "busy_caller_quota"} {
		t.Run(code, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				last := time.Now()
				n := 0
				_, err := stageflow.Retry(t.Context(), func() (int, error) {
					if n > 0 && time.Since(last) != min(5*time.Second<<(n-1), time.Minute) {
						t.Fatalf("delay %d: %v", n, time.Since(last))
					}
					last = time.Now()
					n++
					if n == 18 {
						return 1, nil
					}
					return 0, &stageflow.Rejection{Status: 409, Code: code}
				})
				if err != nil || n != 18 {
					t.Fatalf("stopped after %d calls: %v", n, err)
				}
			})
		})
	}
}

func TestRunnerWaitsForCapacity(t *testing.T) {
	f := newFixture(t, 4, successful)
	f.host.RejectNext(stageflow.Rejection{Status: 409, Code: "busy_capacity"})
	done := make(chan error, 1)
	go func() { done <- f.Run(t.Context(), f.task.ID) }()
	waitFor(t, func() bool {
		task, err := f.Store.Task(t.Context(), f.task.ID)
		if err != nil || task.Status == "error" {
			t.Fatal(task.Error, err)
		}
		return task.Status == "running" && task.Step == "Waiting for Stageflow capacity"
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := f.Store.Task(t.Context(), f.task.ID)
	if err != nil || got.Status != "reviewed" || got.Step != "review" || len(f.host.Starts()) != 2 {
		t.Fatal(got.Status, got.Step, err)
	}
}

func TestRunnerBusyCheckoutIsPermanent(t *testing.T) {
	f := newFixture(t, 4, successful)
	f.host.RejectNext(stageflow.Rejection{Status: 409, Code: "busy_checkout"})
	f.run(t, "error")
	if len(f.host.Starts()) != 0 {
		t.Fatal("replayed checkout conflict")
	}
}

// Script MCP replies in memory so synctest can advance through long polls.
func TestRunnerRecoversFromSeparateOutages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		polls := 0
		hc := &http.Client{Transport: intercept(func(r *http.Request) (*http.Response, error) {
			response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: http.NoBody}
			var msg struct {
				ID     int
				Method string
				Params struct{ Name string }
			}
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				return nil, err
			}
			result := `{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"test","version":"1"}}`
			switch msg.Method {
			case "notifications/initialized":
				response.StatusCode = 202
				return response, nil
			case "tools/call":
				if msg.Params.Name != "wait_run" {
					return nil, fmt.Errorf("unexpected tool %s", msg.Params.Name)
				}
				polls++
				reply := `{"reason":"timeout","run":{"stages":[{"status":"running"}]}}`
				switch polls {
				case 1, 9:
					reply = `{"error":"temporarily offline","status":503}`
				case 10:
					reply = `{"reason":"terminal","run":{"status":"succeeded"}}`
				default:
					time.Sleep(2 * time.Minute)
				}
				result = fmt.Sprintf(`{"content":[{"type":"text","text":%q}]}`, reply)
			}
			response.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, msg.ID, result)))
			return response, nil
		})}
		client := stageflow.New("http://test/mcp", "", hc, nil)
		defer client.Close()
		r := Runner{SF: client}
		if err := r.wait(t.Context(), &store.Task{}, store.Step{Name: "review", RunID: "1"}, 1); err != nil || polls != 10 {
			t.Fatal(polls, err)
		}
	})
}

func checkLookups(t *testing.T, f *fixture, step store.Step, count int) {
	t.Helper()
	lookups := f.host.Lookups()
	if len(lookups) != count {
		t.Fatalf("got %d lookups, want %d", len(lookups), count)
	}
	pipeline := "frosty-dry-run"
	if step.Name == "review" {
		pipeline = "frosty-review"
	}
	for _, lookup := range lookups {
		if lookup.Pipeline != pipeline || lookup.Since != step.StartedAt.Add(-5*time.Minute).UTC().Format("2006-01-02T15:04:05.000Z") {
			t.Errorf("lookup %+v for %v", lookup, step.StartedAt)
		}
	}
}

func TestWithdrawDuringStart(t *testing.T) {
	f := newFixture(t, 4, blocked)
	ctx := t.Context()
	arrived := make(chan stageflow.StartRequest, 1)
	original := f.SF
	f.SF = stageflow.New(f.url, "", &http.Client{Transport: intercept(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(data))
			var msg struct {
				Params struct {
					Name      string
					Arguments stageflow.StartRequest
				}
			}
			if json.Unmarshal(data, &msg) == nil && msg.Params.Name == "start_run" {
				arrived <- msg.Params.Arguments
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}, nil)
	t.Cleanup(f.SF.Close)
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx, f.task.ID) }()
	var req stageflow.StartRequest
	select {
	case req = <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("start missing")
	}
	if err := f.Store.WithdrawTask(ctx, f.task.ID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	open, err := f.Store.OpenSteps(ctx)
	if err != nil || len(open) != 1 {
		t.Fatalf("lost pending cancellation: %v %v", open, err)
	}
	checkLookups(t, f, open[0], 1)
	s := Scheduler{Store: f.Store, Runner: f.Runner}
	pass := func() {
		t.Helper()
		if err := s.schedule(ctx, func(id int64, withdrawn bool) {
			if !withdrawn {
				t.Fatal("launched withdrawn task")
			}
			if err := f.cancelOpen(ctx, id); err != nil {
				t.Fatal(err)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	run, err := original.StartRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	pass()
	pass()
	checkLookups(t, f, open[0], 3)
	if f.host.CancelReason(run.RunID) != "withdrawn by Brian" {
		t.Fatal("late start not cancelled")
	}
	checkWithdrawal(t, f, "cancelled")
}

func checkWithdrawal(t *testing.T, f *fixture, detail string) {
	t.Helper()
	steps, err := f.Store.Steps(t.Context(), f.task.ID)
	if err != nil || len(steps) != 1 || steps[0].Status != "withdrawn" || steps[0].FinishedAt == nil {
		t.Fatal(steps, err)
	}
	events, err := f.Store.RecentEvents(t.Context(), 1)
	if err != nil || len(events) != 1 || !strings.Contains(events[0].Summary, detail) {
		t.Fatal(events, err)
	}
}

func TestWithdrawalWithoutRun(t *testing.T) {
	for _, tc := range []struct{ name, runID, detail string }{
		{"not started", "", "no run found after 2 minutes"},
		{"purged", "purged-run", "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 4, blocked)
			ctx := t.Context()
			step, err := f.Store.SaveStep(ctx, store.Step{TaskID: f.task.ID, Name: "review", Round: 1, StageflowTaskID: "frosty-1-review-1-1", Status: "starting", StartedAt: time.Now().Add(-2 * time.Minute), RunID: tc.runID})
			if err != nil {
				t.Fatal(err)
			}
			if err = f.Store.WithdrawTask(ctx, f.task.ID); err != nil {
				t.Fatal(err)
			}
			if err = f.cancelOpen(ctx, f.task.ID); err != nil {
				t.Fatal(err)
			}
			if tc.runID == "" {
				checkLookups(t, f, step, 1)
			}
			checkWithdrawal(t, f, tc.detail)
		})
	}
}

func TestRetryAfterRejectedStartRunsOnce(t *testing.T) {
	f := newFixture(t, 3, func(context.Context, fakehost.Step) stageflow.Envelope { return stageflow.Envelope{Status: "failure"} })
	f.host.RejectNext(stageflow.Rejection{Status: 400, Message: "rejected"})
	f.run(t, "error")
	f.retryTask(t)
	// The host can finish the new run before the start response arrives.
	observer := f.SF
	f.SF = stageflow.New(f.url, "", &http.Client{Transport: intercept(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err == nil && r.Method == http.MethodPost && len(f.host.Starts()) == 1 {
			_, err = observer.WaitRun(r.Context(), "run-1", "terminal")
		}
		return resp, err
	})}, nil)
	t.Cleanup(f.SF.Close)
	got := f.run(t, "error")
	if len(f.host.Starts()) != 1 || got.AttemptsUsed != 1 {
		t.Fatalf("one retry started %d runs, used %d attempts", len(f.host.Starts()), got.AttemptsUsed)
	}
}

func TestRetryChargesCancelledRepairs(t *testing.T) {
	repair := make(chan struct{})
	f := newFixture(t, 2, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		if s.RunID == "run-1" {
			if s.Attempt == 1 {
				return stageflow.Envelope{Status: "success", Payload: map[string]any{}}
			}
			close(repair)
			return blocked(ctx, s)
		}
		return successful(ctx, s)
	})
	done := f.background(t)
	select {
	case <-repair:
	case <-time.After(5 * time.Second):
		t.Fatal("repair never started")
	}
	if err := f.SF.CancelRun(t.Context(), "run-1", "operator cancel"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("cancelled run was accepted")
	}
	f.retryTask(t)
	got := f.run(t, "reviewed")
	if got.AttemptsUsed != 2 || len(f.host.Starts()) != 3 {
		t.Fatal(got.AttemptsUsed, len(f.host.Starts()))
	}
}

func TestRetryRequiresVerificationHistory(t *testing.T) {
	f := newFixture(t, 2, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		if s.RunID == "run-1" {
			return stageflow.Envelope{Status: "failure"}
		}
		return successful(ctx, s)
	})
	var unavailable atomic.Bool
	unavailable.Store(true)
	f.SF = stageflow.New(f.url, "", &http.Client{Transport: intercept(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil && unavailable.Load() {
			body, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				return nil, err
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte("get_stage")) {
				f.host.PlainErrorNext("cannot read verification history")
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}, nil)
	t.Cleanup(f.SF.Close)
	f.run(t, "error")
	f.retryTask(t)
	f.run(t, "error")
	if len(f.host.Starts()) != 1 {
		t.Fatal("charged zero attempts for an unreadable history")
	}
	unavailable.Store(false)
	f.retryTask(t)
	if got := f.run(t, "reviewed"); got.AttemptsUsed != 2 {
		t.Fatal(got.AttemptsUsed)
	}
}

func TestRunnerRetriesBotIdentityBeforeStarting(t *testing.T) {
	f := newFixture(t, 4, successful)
	calls := 0
	f.BotIdentity = func(ctx context.Context, repo string) (string, string, error) {
		calls++
		if repo != "owner/repo" {
			t.Fatal(repo)
		}
		if calls == 1 {
			return "", "", errors.New("GitHub unavailable")
		}
		if calls == 2 && len(f.host.Starts()) != 0 {
			t.Fatal("started without bot identity")
		}
		return testBot(ctx, repo)
	}
	f.run(t, "reviewed")
	if calls < 2 {
		t.Fatal("missing bot lookup")
	}
}
