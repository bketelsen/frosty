# Frosty slice 5: publish and CI — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A task the reviewer approved is published without a human: Frosty re-verifies the evidence, pushes the exact reviewed commit to `frosty/<approval>`, opens a **draft** PR as the App, posts the two Frosty check runs, waits for the required checks on that exact head, and lands in Needs you as "Your review" (or `ci_failed`, with the failing checks). Approving and merging are slice 6.

**Architecture:** `internal/publish` turns a `reviewed` task into a draft PR (evidence check, bundle from the review checkout into Frosty's mirror, create-only push with a narrowed publish token, idempotent PR and check runs). `internal/ci` ports `ci.mjs`: required check names from branch protection and rulesets, then readiness of the exact head from check runs and commit statuses, driven by webhook notices with a polling fallback. The scheduler hands `reviewed` tasks to publish and `ci` tasks to the CI watcher; both persist every step so a restart resumes.

**Tech Stack:** slices 1–4; git CLI; GitHub REST.

**Spec:** design §7.4 (permissions, check runs, no `workflows`), §9.1 steps 7–9, §9.3, §11.1, §11.2 (PR state shown on the Work page only; the PR page is slice 6). **Reference:** `docs/specs/stageflow-integration.md` §4 (publish create path) and §6 (ci.mjs readiness rules).

## Global Constraints

- Everything in slices 1–4's Global Constraints. Migration number `0005`.
- The pushed commit is the reviewed commit object itself (same SHA); Frosty never re-creates or rebases it in this slice.
- Branch `refs/heads/frosty/<approval>` where `<approval>` is the first 16 hex characters of the task's plan digest. The push is create-only: `git push --force-with-lease=refs/heads/frosty/<approval>: <remote> <candidate>:refs/heads/frosty/<approval>`; a branch that already exists with a different tip is an error, never overwritten. After pushing, `git ls-remote` must show the candidate.
- Publish token: `github.Client.RepoToken(ctx, repo, github.PublishPermissions)` where `PublishPermissions` is `contents: write, pull_requests: write, checks: write` on that one repository; reads for CI use `github.ReadPermissions`. Git receives the token only through `GIT_CONFIG_*` environment variables as `Authorization: Basic base64("x-access-token:"+token)` (same as slice 4 mirrors).
- The git remote base comes from `github.web_url` (default `https://github.com`), so tests can point it at a local server.
- PR title `Frosty: <name>`; body: the spec's first paragraph, the reviewer's `pr-summary.md` (if any), attempts used and review rounds, the plan fingerprint, and a link to `/tasks/<id>` on the dashboard. All model-written text in the body is plain Markdown inside a fenced or quoted block, never raw HTML.
- Check runs on the candidate SHA: `Frosty acceptance` (summary: the acceptance check command and its result) and `Frosty review` (summary: verdict and the review summary; text: `pr-summary.md`), both `status: completed`, `conclusion: success`, `details_url: <dashboard>/tasks/<id>`.
- CI timing (ported from ci.mjs): registration wait 60 s; "no active checks" after 120 s; overall timeout `limits.ci_timeout` (default 45 min); polling every 60 s as a fallback to webhook notices. Frosty's own two check runs never count toward readiness.
- New task statuses: `publishing`, `ci`, `your_review`, `ci_failed`, `publish_refused` (GitHub refused the push, e.g. workflow files without the `workflows` permission), `merged`, `closed`. Step names: `publish`, `ci`.

## Review Focus

1. Frosty restarts after the push but before the PR is recorded: on resume it finds the branch at the candidate and adopts an existing open PR for `frosty/<approval>` instead of opening a second. (Test in Task 2.)
2. The candidate touches `.github/workflows/*`: GitHub refuses the push with `refusing to allow a GitHub App to create or update workflow … without \`workflows\` permission`; the task becomes `publish_refused` with that file named, and no PR is opened. (Test in Task 2 with a local pre-receive hook printing that message.)
3. Required checks never register (repository has no CI): after 120 s with no active checks and an empty required set, the task goes to `ci_failed` with "No checks reported", not stuck in `ci`. (Test in Task 3.)
4. A required check is named in branch protection but only reports as a commit status (not a check run): readiness waits for the status. (Test in Task 3.)
5. Someone closes or merges the PR on GitHub while CI is running: the `pull_request` notice moves the task to `closed` or `merged` and the CI watcher stops. (Test in Task 4.)

---

### Task 1: Storage and GitHub write helpers

**Files:** Create `internal/store/migrations/0005_publish.sql`, `internal/store/publish.go` (+ test); modify `internal/github` (add `PublishPermissions`, `CreatePull`, `FindOpenPull`, `CreateCheckRun`, `RequiredChecks`, `CheckRuns`, `CombinedStatus`, `Compare`), `internal/config` (`limits.ci_timeout` exists: validate ≥ 5 min).

**Interfaces:**
```go
type store.PR struct{ TaskID int64; Repo string; Number int; URL, Branch, HeadSHA, BaseBranch, State string; Draft bool; CIState, CISummary string; CreatedAt, UpdatedAt time.Time } // State open|closed|merged; CIState pending|passed|failed
func (s *Store) SavePR(ctx, PR) error; PRByTask(ctx, taskID int64) (PR, bool, error); PRByNumber(ctx, repo string, n int) (PR, bool, error); OpenPRs(ctx) ([]PR, error)
func (c *github.Client) CreatePull(ctx, tok Token, repo string, p NewPull) (Pull, error)        // draft true
func (c *github.Client) FindOpenPull(ctx, tok Token, repo, headOwner, branch string) (Pull, bool, error)
func (c *github.Client) CreateCheckRun(ctx, tok Token, repo string, r CheckRun) error
func (c *github.Client) RequiredChecks(ctx, tok Token, repo, branch string) ([]string, error) // union of classic protection contexts+checks and ruleset required_status_checks; 404 on either → empty part
func (c *github.Client) CheckRuns(ctx, tok Token, repo, sha string) ([]CheckRunState, error) // paginated; Name, Status, Conclusion, App slug, HTMLURL
func (c *github.Client) CombinedStatus(ctx, tok Token, repo, sha string) ([]StatusState, error)
func (c *github.Client) Compare(ctx, tok Token, repo, base, head string) (status string, err error) // "identical"|"ahead"|"behind"|"diverged"
```
- [ ] **Tests (httptest fake GitHub):** `TestPublishPermissionsNarrow` (token request body has exactly the three permissions and one repository); `TestRequiredChecksUnion` (protection contexts, protection checks and rulesets merged, deduplicated; a 404 on protection with rulesets present still returns the ruleset names); `TestCheckRunsPaginates`; `TestSavePRRoundTrip`.
- [ ] Implement, test, commit `Add PR storage and GitHub write helpers`.

### Task 2: Publish

**Files:** Create `internal/publish/publish.go`, `internal/publish/body.go`, `internal/publish/publish_test.go`; modify `internal/gitops/mirror.go` (`ImportBundle(ctx, repo string, r io.Reader, sha string) error` into `refs/frosty/candidates/<sha>`; `Push(ctx, repo, sha, branch string, token string) (PushResult, error)` with the create-only lease and `ls-remote` check; remote base from config).

**Interfaces:**
```go
type publish.Publisher struct{ Store *store.Store; GitHub *github.Client; Mirrors *gitops.Mirrors; Helper gitops.Helper; SF *stageflow.Client; DashboardURL string; Log *slog.Logger }
func (p *Publisher) Publish(ctx context.Context, taskID int64) error // idempotent; resumes
var ErrPushRefused = errors.New("publish: GitHub refused the push")
```
Steps, each recorded on a `publish` step so a restart resumes: (1) evidence: the task's stored review and implement steps prove §9.3 (runs succeeded, latest verification passed, envelope success, candidate = checked = reviewed, verdict `approve`, reviewer ≠ coder, attempts ≤ budget, task input carried the plan digest); while the Stageflow runs still exist, re-read them with `GetRun`/`Verification` and require agreement with the stored evidence; (2) `Helper.Bundle(review checkout, base, candidate)` → `Mirrors.ImportBundle`; verify the imported object is the candidate and its first parent is the approved base; (3) push; GitHub's workflow refusal → `publish_refused` naming the file; any other refusal → `error`; (4) `FindOpenPull` then `CreatePull` (draft); (5) both check runs; (6) `SavePR`, task → `ci`.
- [ ] **Tests (local bare repo as the remote via `web_url`, fake GitHub API, fake Host from slice 4):** `TestPublishHappyPath` (branch tip = candidate, PR draft with the expected title and body, two check runs on the candidate, task `ci`); `TestPublishResumesAfterPush` (Review Focus 1: exactly one PR); `TestPublishRefusesExistingBranchWithOtherTip`; `TestPublishWorkflowRefusal` (Review Focus 2, pre-receive hook); `TestPublishRejectsEvidenceMismatch` (stored candidate ≠ Stageflow evidence → `error`, nothing pushed); `TestPublishTokenNotInArgs`.
- [ ] Implement, test, commit `Publish reviewed commits as draft PRs`.

### Task 3: The CI watcher

**Files:** Create `internal/ci/ci.go`, `internal/ci/ci_test.go`.

**Interfaces:**
```go
type ci.Result struct{ State string; Missing, Failing []string; Summary string } // State pending|passed|failed
func ci.Evaluate(required []string, runs []github.CheckRunState, statuses []github.StatusState, elapsed time.Duration, frostyApps []string) Result
type ci.Watcher struct{ Store *store.Store; GitHub *github.Client; Timeout time.Duration; Log *slog.Logger; now func() time.Time }
func (w *Watcher) Check(ctx context.Context, taskID int64) (done bool, err error) // one evaluation; moves the task to your_review or ci_failed when decided
func (w *Watcher) Notice(n webhook.Notice) // check_run, check_suite, status, workflow_run, pull_request for a tracked PR head → schedule Check
```
`Evaluate` ports ci.mjs §6 exactly, with check runs and statuses merged by name (a status counts as a job with bucket from its state); Frosty's own check runs (by App slug or the two names) are excluded. Before declaring `passed`, `Check` requires `Compare(plan base SHA, base branch)` to be `identical` or `ahead`; otherwise the task becomes `stale_base` (slice 7 handles it).
- [ ] **Tests:** table-driven `TestEvaluate` covering: registration wait, any fail/cancel fails fast, required name missing keeps pending, required satisfied by a commit status (Review Focus 4), all pass/skip → passed, nothing active after 120 s with empty required set → failed "No checks reported" (Review Focus 3), Frosty's own runs ignored; `TestCheckTimesOut` (45 min → `ci_failed` "Timed out waiting for CI"); `TestCheckStaleBase`; `TestCheckPassedMovesToYourReview` (the PR stays a draft: no ready-for-review call).
- [ ] Implement, test, commit `Wait for required checks on the exact head`.

### Task 4: Scheduling, webhooks and PR state

**Files:** modify `internal/delivery/scheduler.go`, `cmd/frosty/serve.go` (notice handler forwards to `ci.Watcher.Notice` and PR state updates), `internal/store/delivery.go` (new statuses).

Behaviour: the scheduler runs `Publish` for `reviewed` tasks (counts against `max_tasks`, as a running task does) and `Check` for `ci` tasks every 60 s and on notices; `pull_request` notices with `action: closed` for a tracked PR set the PR and task to `merged` (if `merged`) or `closed` and stop CI watching; `synchronize` on a tracked PR whose head ≠ recorded head records the new head and moves the task to `error` "PR head changed outside Frosty" (slice 7 refines).
- [ ] **Tests:** `TestSchedulerPublishesReviewedTasks`; `TestNoticeTriggersCICheck`; `TestPRClosedStopsCI` (Review Focus 5); `TestPRMergedOnGitHub`; `TestHeadChangedOutsideFrosty`.
- [ ] Implement, test, commit `Schedule publishing and CI and track PR state`.

### Task 5: Dashboard and MCP

**Files:** modify `internal/web/templates/work.html`, `internal/web/work_progress.go`, create `internal/web/task.go`, `internal/web/templates/task.html`; modify `internal/agentapi/delivery.go`, `internal/mcpserver/tools_delivery.go`.

Work page: the progress bar gains Publish and CI segments; **Needs you** lists `your_review` (title, repo, PR link, "CI passed on <short head>"), `ci_failed` (failing check names with links), `publish_refused` (reason); counters "Open PRs" and "Merged this week" become real. `/tasks/{id}`: plan summary, steps with attempts and outcomes, review summary and `pr-summary.md` (escaped), PR link and CI state; it is the check runs' `details_url`. MCP `get_work`/`list_work` include PR URL, head SHA and CI state (model-written text stays wrapped as untrusted).
- [ ] **Tests:** `TestWorkPageShowsYourReview`; `TestTaskPageEscapesModelText`; `TestGetWorkIncludesPR`.
- [ ] Implement, run `go test -race ./...`, commit `Show publishing, CI and PRs on the dashboard`.

### Task 6: Real GitHub check (Claude)

Not for the implementing agent. With a real App on a sandbox repository: publish one task end to end, confirm the draft PR, the two check runs, the CI wait on the exact head and the `your_review` state; confirm the workflow-file refusal (design §18 item 1) and which permission reading required checks needs (§18 item 3). Record results in `docs/verification.md`.
