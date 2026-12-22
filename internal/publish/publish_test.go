package publish_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bketelsen/frosty/internal/delivery"
	"github.com/bketelsen/frosty/internal/digest"
	"github.com/bketelsen/frosty/internal/github"
	"github.com/bketelsen/frosty/internal/gitops"
	"github.com/bketelsen/frosty/internal/publish"
	"github.com/bketelsen/frosty/internal/stageflow"
	"github.com/bketelsen/frosty/internal/stageflow/fakehost"
	"github.com/bketelsen/frosty/internal/store"
)

const credential = "fixture-credential"
const workflow = ".github/workflows/ci.yml"

type check struct {
	Name, Status, Conclusion string
	SHA                      string `json:"head_sha"`
	Details                  string `json:"details_url"`
	Output                   struct{ Summary, Text string }
}

type fixture struct {
	*publish.Publisher
	update               *updateAPI
	task                 store.Task
	remote, branch, base string
	db                   string // path of the Store's database file
	mu                   sync.Mutex
	pulls                int
	pull                 struct {
		Title, Head, Base, Body string
		Draft                   bool
	}
	checks         []check
	interrupt      func()
	interruptCheck func()
	foreignCheck   bool
	rejectPath     string
}

func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	send := func(v any) { json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case "/users/frosty-app[bot]":
		send(map[string]any{"id": 123})
		return
	case "/repos/o/r/installation":
		send(map[string]any{"id": 1, "app_slug": "frosty-app"})
		return
	case "/app/installations/1/access_tokens":
		send(map[string]any{"token": credential, "expires_at": time.Now().Add(time.Hour)})
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+credential {
		w.WriteHeader(401)
		return
	}
	if f.update != nil && f.update.handle(w, r) {
		return
	}
	if r.Method == "POST" && r.URL.Path == f.rejectPath {
		w.WriteHeader(422)
		send(map[string]string{"message": "Validation failed " + credential + " password=private " + strings.Repeat("é", 400)})
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /repos/o/r/pulls", "POST /repos/o/r/pulls":
		pr := map[string]any{"number": 7, "draft": true, "state": "open", "html_url": "https://example.org/o/r/pull/7",
			"head": map[string]any{"sha": f.task.Candidate, "ref": f.branch, "repo": map[string]string{"full_name": "o/r"}},
			"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": "o/r"}}}
		if r.Method == "GET" {
			if r.URL.Query().Get("head") != "o:"+f.branch || r.URL.Query().Get("state") != "open" {
				w.WriteHeader(400)
				return
			}
			if f.pulls == 0 {
				send([]any{})
			} else {
				send([]any{pr})
			}
			return
		}
		f.pulls++
		json.NewDecoder(r.Body).Decode(&f.pull)
		if f.interrupt != nil {
			f.interrupt()
			f.interrupt = nil
			return
		}
		send(pr)
	case "GET /repos/o/r/commits/" + f.task.Candidate + "/check-runs":
		runs := []any{}
		if f.foreignCheck {
			runs = append(runs, map[string]any{"name": "Frosty review", "details_url": "https://dashboard.test/tasks/1", "status": "completed", "conclusion": "success", "app": map[string]any{"slug": "other", "id": 99}})
		}
		for _, c := range f.checks {
			runs = append(runs, map[string]any{"name": c.Name, "details_url": c.Details, "app": map[string]any{"slug": "frosty", "id": 1}, "status": c.Status, "conclusion": c.Conclusion})
		}
		send(map[string]any{"check_runs": runs, "total_count": len(runs)})
	case "POST /repos/o/r/check-runs":
		var c check
		json.NewDecoder(r.Body).Decode(&c)
		f.checks = append(f.checks, c)
		if f.interruptCheck != nil {
			f.interruptCheck()
			f.interruptCheck = nil
			return
		}
		send(map[string]int{"id": len(f.checks)})
	default:
		http.NotFound(w, r)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	b, err := cmd.Output()
	must(t, err)
	return strings.TrimSpace(string(b))
}

func setup(t *testing.T, file string) *fixture {
	return setupSummary(t, file, "PR <em>text</em>\n```\n# escape\n<img src='x'>")
}

func setupSummary(t *testing.T, file, summary string) *fixture {
	t.Helper()
	f, runner := newFixture(t, file, summary)
	must(t, runner.Run(t.Context(), f.task.ID))
	f.task = f.status(t, "reviewed")
	return f
}

func newFixture(t *testing.T, file, summary string) (*fixture, *delivery.Runner) {
	t.Helper()
	return fixtureWithTitle(t, file, summary, "")
}

func fixtureWithTitle(t *testing.T, file, summary, title string) (*fixture, *delivery.Runner) {
	t.Helper()
	ctx := t.Context()
	dir, root := t.TempDir(), t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "config"))
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "-c", "user.email=test@localhost", "-c", "user.name=test", "commit", "--allow-empty", "-qm", "base")
	remote := filepath.Join(t.TempDir(), "o/r.git")
	git(t, dir, "clone", "--bare", "-q", dir, remote)
	web := "file://" + filepath.Dir(filepath.Dir(remote))
	base := git(t, dir, "rev-parse", "HEAD")
	url, _ := fakehost.New(t, root, func(ctx context.Context, s fakehost.Step) stageflow.Envelope {
		env := stageflow.Envelope{Status: "success", Summary: "implemented"}
		if s.StageID == "implement" {
			path := filepath.Join(s.Checkout, file)
			if os.MkdirAll(filepath.Dir(path), 0700) != nil || os.WriteFile(path, []byte("value"), 0600) != nil {
				return stageflow.Envelope{Status: "failure"}
			}
		} else {
			env.Summary = "looks <b>good</b>\n~~~\n<script>evil</script>"
			env.Payload = map[string]any{"verdict": "approve"}
			env.Artifacts = []string{fmt.Sprintf("stages/review/attempts/%d/artifacts/pr-summary.md", s.Attempt)}
			if os.WriteFile(filepath.Join(s.ArtifactDir, "pr-summary.md"), []byte(summary), 0600) != nil {
				return stageflow.Envelope{Status: "failure"}
			}
		}
		return env
	})
	sf := stageflow.New(url, "", nil, nil)
	t.Cleanup(sf.Close)
	db := filepath.Join(t.TempDir(), "db")
	st, err := store.Open(ctx, db)
	must(t, err)
	t.Cleanup(func() { st.Close() })
	p, err := delivery.BuildPlan(ctx, store.Draft{Name: "hello", Title: title, Repo: "o/r", BaseBranch: "main", Spec: "first paragraph\n\nsecond paragraph", Coder: "a/c", Reviewer: "a/r", Check: "test -f " + file}, base)
	must(t, err)
	j, err := digest.Canonical(p)
	must(t, err)
	pd, err := digest.Of(p)
	must(t, err)
	bd, err := delivery.BatchDigest([]delivery.Plan{p})
	must(t, err)
	b, err := st.CreateBatch(ctx, bd, []store.Task{{Repo: p.Repo, Name: p.Name, Title: p.Title, Budget: p.Budget, PlanJSON: string(j), PlanDigest: pd}})
	must(t, err)
	must(t, st.DecideBatch(ctx, b.ID, bd, "approved", "owner"))
	task, ok, err := st.NextQueued(ctx, 1, 1)
	must(t, err)
	if !ok {
		t.Fatal("not queued")
	}
	runner := delivery.Runner{Store: st, SF: sf, Helper: gitops.NewLocalHelper(root), Mirrors: &gitops.Mirrors{Dir: t.TempDir(), WebURL: web}, ProjectRoot: root}
	f := &fixture{db: db, task: task, remote: remote, base: base, branch: "frosty/" + pd[:16]}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	client := github.NewClient([]*github.App{github.NewApp("frosty", "o", "client", 1, key, "")}, github.Options{APIURL: srv.URL, WebURL: web})
	runner.BotIdentity = client.BotIdentity
	f.Publisher = &publish.Publisher{Store: st, GitHub: client, Mirrors: runner.Mirrors, Helper: runner.Helper, SF: sf, DashboardURL: "https://dashboard.test/"}
	return f, &runner
}

func (f *fixture) status(t *testing.T, want string) store.Task {
	t.Helper()
	task, err := f.Store.Task(t.Context(), f.task.ID)
	must(t, err)
	if task.Status != want {
		t.Fatalf("got %s, want %s", task.Status, want)
	}
	return task
}

func (f *fixture) tip(t *testing.T) string {
	t.Helper()
	return git(t, f.remote, "for-each-ref", "--format=%(objectname)", "refs/heads/"+f.branch)
}

func TestPublishHappyPath(t *testing.T) {
	f := setup(t, "hello")
	ctx := t.Context()
	must(t, f.Publish(ctx, f.task.ID))
	must(t, f.Publish(ctx, f.task.ID))
	f.status(t, "ci")
	if f.tip(t) != f.task.Candidate {
		t.Fatal("wrong remote tip")
	}
	pr, ok, err := f.Store.PRByTask(ctx, f.task.ID)
	must(t, err)
	if !ok || pr.Number != 7 || !pr.Draft || pr.State != "open" || pr.HeadSHA != f.task.Candidate || pr.CIState != "pending" {
		t.Fatal(pr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pulls != 1 || !f.pull.Draft || f.pull.Head != f.branch || f.pull.Base != "main" || f.pull.Title != "Frosty: hello" {
		t.Fatal("wrong PR")
	}
	link := "https://dashboard.test/tasks/1"
	for _, v := range []string{"first paragraph", "PR <em>text</em>", "looks <b>good</b>", "1/4", "1 review round", f.task.PlanDigest, link} {
		if !strings.Contains(f.pull.Body, v) {
			t.Errorf("PR missing %s", v)
		}
	}
	if strings.Contains(f.pull.Body, "second paragraph") {
		t.Error("included more than the first spec paragraph")
	}
	if !strings.Contains(f.pull.Body, "\n> # escape") && !strings.Contains(f.pull.Body, "````") {
		t.Error("model could close block")
	}
	if len(f.checks) != 2 {
		t.Fatal("expected two checks")
	}
	for _, c := range f.checks {
		if c.SHA != f.task.Candidate || c.Status != "completed" || c.Conclusion != "success" || c.Details != link {
			t.Error("incorrect check")
		}
	}
	a, r := f.checks[0], f.checks[1]
	if a.Name != "Frosty acceptance" || !strings.Contains(a.Output.Summary, "test -f hello") || !strings.Contains(a.Output.Summary, "passed") || r.Name != "Frosty review" || !strings.Contains(r.Output.Summary, "approve") || !strings.Contains(r.Output.Summary, "looks <b>good</b>") || !strings.Contains(r.Output.Text, "PR <em>text</em>") {
		t.Error("incorrect check summaries")
	}
}

func TestPublishResumesAfterPush(t *testing.T) {
	f := setup(t, "hello")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.interrupt = cancel
	if f.Publish(ctx, f.task.ID) == nil || f.tip(t) != f.task.Candidate {
		t.Fatal("want interrupted publication after push")
	}
	f.status(t, "publishing")
	if _, ok, err := f.Store.PRByTask(t.Context(), f.task.ID); ok || err != nil {
		t.Fatal("PR already recorded")
	}
	must(t, f.Publish(t.Context(), f.task.ID))
	f.status(t, "ci")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pulls != 1 || len(f.checks) != 2 {
		t.Fatal("duplicated or lost publication")
	}
}

func TestPublishRefusesExistingBranchWithOtherTip(t *testing.T) {
	f := setup(t, "hello")
	git(t, f.remote, "update-ref", "refs/heads/"+f.branch, f.base)
	if f.Publish(t.Context(), f.task.ID) == nil || f.tip(t) != f.base {
		t.Fatal("overwrote existing branch")
	}
	f.status(t, "error")
	if f.pulls != 0 {
		t.Fatal("unexpected PR")
	}
}

// The runner stops a candidate that touches a workflow before review
// (ADR-0018), so this one changes an ordinary file and the remote refuses as
// GitHub would. GitHub's refusal stays the backstop, for example for a
// receipt saved before that check existed.
func TestPublishWorkflowRefusal(t *testing.T) {
	f := setup(t, "hello")
	hook := "#!/bin/sh\necho 'refusing to allow a GitHub App to create or update workflow `.github/workflows/ci.yml` without `workflows` permission' >&2\nexit 1\n"
	must(t, os.WriteFile(filepath.Join(f.remote, "hooks/pre-receive"), []byte(hook), 0700))
	if err := f.Publish(t.Context(), f.task.ID); !errors.Is(err, publish.ErrPushRefused) {
		t.Fatal("expected workflow refusal")
	}
	task := f.status(t, "publish_refused")
	if !strings.Contains(task.Error, workflow) || f.tip(t) != "" || f.pulls != 0 {
		t.Fatal("workflow refusal not recorded correctly")
	}
}

func TestPublishRejectsEvidenceMismatch(t *testing.T) {
	f := setup(t, "hello")
	ctx := t.Context()
	steps, err := f.Store.Steps(ctx, f.task.ID)
	must(t, err)
	steps[0].Outcome = strings.ReplaceAll(steps[0].Outcome, f.task.Candidate, f.base)
	_, err = f.Store.SaveStep(ctx, steps[0])
	must(t, err)
	if f.Publish(ctx, f.task.ID) == nil || f.tip(t) != "" || f.pulls != 0 {
		t.Fatal("published mismatched evidence")
	}
	f.status(t, "error")
}

func TestPublishTokenNotInArgs(t *testing.T) {
	f := setup(t, "hello")
	real, err := exec.LookPath("git")
	must(t, err)
	dir := t.TempDir()
	t.Setenv("REAL_GIT", real)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("MARKER", filepath.Join(dir, "marker"))
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + credential))
	script := `#!/bin/bash
expected='` + basic + `'
for arg in "$@"; do
 if [[ "$arg" == *fixture-credential* || "$arg" == *"$expected"* ]]; then touch "$MARKER.leak"; exit 1; fi
done
if [[ "$1" == push || "$1" == ls-remote ]]; then
 [[ "$GIT_CONFIG_COUNT" == 1 && "$GIT_CONFIG_KEY_0" == http.extraHeader && "$GIT_CONFIG_VALUE_0" == "Authorization: Basic $expected" ]] || exit 2
 echo "$1" >> "$MARKER"
fi
exec "$REAL_GIT" "$@"
`
	must(t, os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700))
	if err = f.Publish(t.Context(), f.task.ID); err != nil {
		t.Fatal("publish failed")
	}
	marker := os.Getenv("MARKER")
	if _, err = os.Stat(marker + ".leak"); !os.IsNotExist(err) {
		t.Fatal("credential in arguments")
	}
	data, err := os.ReadFile(marker)
	must(t, err)
	if !strings.Contains(string(data), "push\nls-remote") {
		t.Fatal("missing authenticated push and verification")
	}
	data, err = os.ReadFile(filepath.Join(f.Mirrors.Dir, "o/r.git/config"))
	must(t, err)
	if strings.Contains(string(data), credential) || strings.Contains(string(data), basic) {
		t.Fatal("credential in git config")
	}
}

func TestPublishUsesRetainedEvidenceOnlyForMissingRuns(t *testing.T) {
	for _, code := range []int{404, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := setup(t, "hello")
			url, _ := fakehost.New(t, t.TempDir(), nil)
			if code == 503 {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
				t.Cleanup(srv.Close)
				url = srv.URL + "/mcp"
			}
			sf := stageflow.New(url, "", nil, nil)
			t.Cleanup(sf.Close)
			f.SF = sf
			ctx := t.Context()
			if code == 503 {
				// Bound the persistent outage without waiting out the ten-minute retry budget.
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 1500*time.Millisecond)
				defer cancel()
			}
			err := f.Publish(ctx, f.task.ID)
			if code == 404 {
				must(t, err)
				f.status(t, "ci")
			} else if err == nil || f.tip(t) != "" {
				t.Fatal("published on inconclusive evidence")
			}
		})
	}
}

func TestBodyCannotEscapeFences(t *testing.T) {
	const text = "Use Vec<String> and if a <b then x"
	if got := publish.Fenced(text); got != "```\n"+text+"\n```" {
		t.Errorf("changed literal text %q", got)
	}
	const hostile = "<textarea><img src=x>hi</textarea>\r\n````\r\n# untrusted"
	if got := publish.Fenced(hostile); got != "`````\n"+hostile+"\n`````" {
		t.Fatalf("unsafe fence %q", got)
	}
}

func TestPublishReconcilesOnlyItsOwnChecks(t *testing.T) {
	f := setup(t, "hello")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.interruptCheck = cancel
	f.foreignCheck = true
	if f.Publish(ctx, f.task.ID) == nil {
		t.Fatal("expected interruption after acceptance")
	}
	f.status(t, "publishing")
	// The review checkout may have been cleaned since importing the candidate.
	must(t, f.Helper.Remove(t.Context(), ".frosty/1/review-1-1"))
	must(t, f.Publish(t.Context(), f.task.ID))
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pulls != 1 || len(f.checks) != 2 || f.checks[0].Name != "Frosty acceptance" || f.checks[1].Name != "Frosty review" {
		t.Fatal("misattributed or repeated checks")
	}
}

func TestPublishDoesNotAdoptAnotherTasksPR(t *testing.T) {
	f := setup(t, "hello")
	ctx := t.Context()
	b, err := f.Store.CreateBatch(ctx, "other", []store.Task{{Repo: "o/r", Name: "other"}})
	must(t, err)
	_, tasks, err := f.Store.Batch(ctx, b.ID)
	must(t, err)
	must(t, f.Store.SavePR(ctx, store.PR{TaskID: tasks[0].ID, Repo: "o/r", Number: 7, State: "open", Draft: true, HeadSHA: f.task.Candidate, Branch: f.branch, CIState: "pending"}))
	f.pulls = 1
	if f.Publish(ctx, f.task.ID) == nil {
		t.Fatal("adopted another task's PR")
	}
	f.status(t, "error")
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.checks) != 0 {
		t.Fatal("posted checks on another task's PR")
	}
}

func TestPublishDiscardsAuthenticatedGitDiagnostics(t *testing.T) {
	f := setup(t, "hello")
	hook := "#!/bin/sh\necho \"$GIT_CONFIG_VALUE_0\" >&2\necho 'fixture-credential' >&2\nexit 1\n"
	must(t, os.WriteFile(filepath.Join(f.remote, "hooks/pre-receive"), []byte(hook), 0700))
	err := f.Publish(t.Context(), f.task.ID)
	if err == nil {
		t.Fatal("expected refusal")
	}
	task := f.status(t, "error")
	steps, readErr := f.Store.Steps(t.Context(), task.ID)
	must(t, readErr)
	text := err.Error() + task.Error + steps[len(steps)-1].Outcome
	if strings.Contains(text, credential) || strings.Contains(text, base64.StdEncoding.EncodeToString([]byte("x-access-token:"+credential))) {
		t.Fatal("exposed git credential")
	}
}

func TestPublishRequiresVerifiedRemoteTip(t *testing.T) {
	f := setup(t, "hello")
	hook := "#!/bin/sh\ngit update-ref refs/heads/" + f.branch + " " + f.base + "\n"
	must(t, os.WriteFile(filepath.Join(f.remote, "hooks/post-receive"), []byte(hook), 0700))
	if err := f.Publish(t.Context(), f.task.ID); err == nil || f.tip(t) != f.base || f.pulls != 0 {
		t.Fatal("accepted changed remote tip")
	}
	f.status(t, "error")
}

const truncationLine = "… truncated; the full text is on the Frosty task page: https://dashboard.test/tasks/1"

func checkTruncated(t *testing.T, text string) {
	t.Helper()
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > 60000 || !strings.Contains("\n"+text+"\n", "\n"+truncationLine+"\n") {
		t.Errorf("invalid truncated output (%d runes)", utf8.RuneCountInString(text))
	}
	var fence string
	for _, line := range strings.Split(text, "\n") {
		if fence != "" {
			if line == fence {
				fence = ""
			}
		} else if strings.HasPrefix(line, "```") {
			fence = line
		}
	}
	if fence != "" {
		t.Error("unclosed fence")
	}
}

func TestPublishLongPRSummary(t *testing.T) {
	f := setupSummary(t, "hello", "start\n````\n"+strings.Repeat("a", 70<<10))
	must(t, f.Publish(t.Context(), f.task.ID))
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, text := range []string{f.pull.Body, f.checks[1].Output.Text} {
		checkTruncated(t, text)
		if !strings.Contains(text, "`````\nstart") {
			t.Error("lost summary or dynamic fence")
		}
	}
	for _, want := range []string{"first paragraph", f.task.Summary, f.task.PlanDigest, "1/4", "[Frosty task #1]"} {
		if !strings.Contains(f.pull.Body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestOutputBudgets(t *testing.T) {
	link := "https://dashboard.test/tasks/1"
	long := strings.Repeat("é", 70000)
	task := store.Task{Summary: "review " + long, PRSummary: "artifact " + long}
	plan := delivery.Plan{Check: long, Spec: "spec"}
	for _, c := range append(publish.Checks(task, plan, link, ""), publish.Checks(task, plan, link, "0123456789abcdef")...) {
		checkTruncated(t, c.Summary)
	}
	got := publish.Body(task, plan, link)
	checkTruncated(t, got)
	if !strings.Contains(got, "spec") || !strings.Contains(got, "review é") || strings.Contains(got, "artifact") {
		t.Error("wrong truncation priority")
	}
	plan.Spec = long
	got = publish.Body(task, plan, link)
	checkTruncated(t, got)
	if strings.Contains(got, "review é") || !strings.Contains(got, strings.Repeat("é", 59000)) {
		t.Error("did not reserve space for spec")
	}
	task.PRSummary = strings.Repeat("`", 70000)
	checkTruncated(t, publish.Checks(task, plan, link, "")[1].Text)
}

// A same-patch replay published without a replay review says so on its
// head instead of claiming acceptance ran there (ADR-0026).
func TestChecksForUnreviewedSamePatchReplay(t *testing.T) {
	link := "https://dashboard.test/tasks/1"
	task := store.Task{Candidate: "b", Summary: "looks good"}
	plan := delivery.Plan{Check: "make verify"}
	got := publish.Checks(task, plan, link, "0123456789abcdef")
	if len(got) != 2 || strings.Contains(got[0].Summary, "Acceptance passed") ||
		!strings.Contains(got[0].Summary, "Same patch as 0123456, replayed onto the new base. Frosty did not run acceptance on this head; CI checks it.") ||
		!strings.Contains(got[0].Summary, "make verify") ||
		!strings.Contains(got[1].Summary, "Verdict: approve (same patch as 0123456, not reviewed again)") || !strings.Contains(got[1].Summary, "looks good") {
		t.Fatal(got)
	}
	plain := publish.Checks(task, plan, link, "")
	if !strings.Contains(plain[0].Summary, "Acceptance passed") || !strings.Contains(plain[1].Summary, "Verdict: approve") || strings.Contains(plain[1].Summary, "same patch") {
		t.Fatal(plain)
	}
}

func TestPublishValidationMessage(t *testing.T) {
	for _, path := range []string{"/repos/o/r/pulls", "/repos/o/r/check-runs"} {
		t.Run(path, func(t *testing.T) {
			f := setup(t, "hello")
			f.rejectPath = path
			if f.Publish(t.Context(), f.task.ID) == nil {
				t.Fatal("expected 422")
			}
			msg := f.status(t, "error").Error
			if !strings.Contains(msg, "Validation failed") || strings.Contains(msg, credential) || strings.Contains(msg, "private") || utf8.RuneCountInString(msg) > 300 || !utf8.ValidString(msg) {
				t.Errorf("missing or unsafe validation error %q", msg)
			}
		})
	}
}

func TestPublishUsesApprovedTitle(t *testing.T) {
	const title = "feat(cli): say hello"
	f, r := fixtureWithTitle(t, "hello", "", title)
	must(t, r.Run(t.Context(), f.task.ID))
	f.task = f.status(t, "reviewed")
	must(t, f.Publish(t.Context(), f.task.ID))
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pull.Title != title {
		t.Fatal(f.pull.Title)
	}
}
