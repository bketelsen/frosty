# Frosty slice 4: delivery up to review — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Claude drafts specs and submits batches over MCP; once a batch is approved, Frosty runs each task through Stageflow (implement with repairs, clean acceptance, independent review, correction rounds within the budget), resumes after restarts, and shows real step-by-step progress on the Work page. Publishing is slice 5; the passkey-gated approval button is slice 6.

**Architecture:** `internal/stageflow` is a typed client for the Stageflow Host's MCP endpoint. `internal/pipelines` holds the embedded pipeline templates and digests. `internal/gitops` keeps bare mirrors and prepares checkouts inside the Host's project root through `frosty stagehelper`, run as the stage account. `internal/delivery` owns plans, the scheduler and the per-task runner, persisting every step so a restart resumes. `internal/humanapi` gains `ApproveBatch`/`DenyBatch` (wired to the dashboard with passkeys in slice 6); the agent side cannot reach them.

**Tech Stack:** `github.com/modelcontextprotocol/go-sdk` v1.9.1 client (`mcp.NewClient`, `mcp.StreamableClientTransport`), `go.yaml.in/yaml/v3`, git CLI, slices 1–3.

**Spec:** design §7.3, §8, §9.1–9.4, §9.6 (stop, withdraw, retry), §11.1, §12. **Reference:** `docs/specs/stageflow-integration.md` (MCP schemas, pipeline format, evidence field paths, engine behaviour; committed with this plan). Builds on slices 1–3.

## Global Constraints

- Everything in slices 1–3's Global Constraints. Migration number `0004`.
- Stageflow is reached only through `POST <stageflow.mcp_url>` (bare `/mcp`, no `toolsets` query) with `Authorization: Bearer <token>` from `stageflow.token_file`. The token never leaves `internal/stageflow`.
- `wait_run` is called with `timeout_ms: 120000` and an HTTP timeout of 150 seconds, in a loop while `reason == "timeout"`.
- Plan and task-input field names must not contain `key`, `token`, `secret`, `auth`, `password` or `session` in any case (Stageflow redacts such values in stored task YAML). The draft identifier is called `name`.
- Digests are SHA-256 hex over canonical JSON: object keys sorted, no insignificant whitespace, produced by `digest.Canonical`. Frosty has no Node-made approvals to verify.
- Coder and reviewer are `provider/model` strings and must differ case-insensitively. Budget default 4, range 1–10.
- Checkouts live at `<stageflow.project_root>/.frosty/<task id>/<step>-<round>` and are created only through the stage helper. Frosty never writes into the project root as itself.
- Every Stageflow `task.id` is unique per step: `frosty-<task id>-<step>-<round>`. It is how a lost `start_run` reply is recovered.
- Tokens for mirror fetches reach git only through its environment config (`GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_0=http.extraHeader`/`GIT_CONFIG_VALUE_0`), never as command arguments (other users on the VM, including the stage account, can read process arguments), git config files or remote URLs.
- Run evidence Frosty relies on later (verdict, review summary, `pr-summary.md`, candidate SHA, attempt counts) is copied into Frosty's database when a step finishes, because Stageflow slims succeeded runs after 3 days.

## Review Focus

1. Frosty restarts while a step is starting (run started, reply lost): on resume it finds the run by `task.id` and continues; if Stageflow has no such run, it recreates the checkout and starts once. Never two runs for one step. (Test in Task 6.)
2. The Stageflow Host is restarted mid-run: `wait_run` errors are retried with backoff (up to 10 minutes) before the task moves to `error` (retryable), not `failed`. (Test in Task 1/6.)
3. The base branch moved after approval: the task still runs on the approved base SHA (owner decision); the mirror fetch must fetch that SHA even if it's no longer a branch tip. (Test in Task 3.)
4. `max_tasks` or `max_tasks_per_repo` lowered while tasks run: running tasks continue; no new task starts until under the new limit. (Test in Task 7.)
5. A Stageflow rejection (`{error: …}` JSON) versus an unstructured failure on `start_run`: the first means "not started" and is safe to retry; the second is treated as uncertain and resolved by lookup. (Test in Task 1/6.)

---

### Task 1: Stageflow MCP client and fake Host

**Files:** Create `internal/stageflow/client.go`, `internal/stageflow/types.go`, `internal/stageflow/errors.go`, `internal/stageflow/fakehost/fakehost.go` (exported test helper), `internal/stageflow/client_test.go`; modify `internal/config` (`Stageflow.TokenFile` read with `ReadSecret`; `ValidateServe` requires `mcp_url`, `project_root` absolute when `[stageflow]` is present).

**Interfaces:**
```go
type Client struct{ /* url, token, mcp session */ }
func New(url, token string, hc *http.Client, log *slog.Logger) *Client
type StartRequest struct{ ProjectRoot string; Pipeline map[string]any; Checkout, GitSHA string; Task Task }
type Task struct{ ID, Goal string; Input map[string]any }
type StartResult struct{ RunID string; Queued bool; QueuePosition int }
func (c *Client) StartRun(ctx context.Context, r StartRequest) (StartResult, error)
func (c *Client) GetRun(ctx context.Context, runID string) (Run, error)            // includes run_manifest
func (c *Client) FindRunByTaskID(ctx context.Context, taskID string, since time.Time) (string, bool, error) // get_run list, match task_id
func (c *Client) WaitRun(ctx context.Context, runID, until string) (WaitResult, error) // loops on "timeout"; until any|waiting|terminal
func (c *Client) Verification(ctx context.Context, runID, stageID string) (Verification, error) // get_stage view verification
func (c *Client) Envelope(ctx context.Context, runID, stageID string, attempt int) (Envelope, error)
func (c *Client) Artifact(ctx context.Context, runID, path string) (string, error)  // run_files view artifact, UTF-8 only
func (c *Client) CancelRun(ctx context.Context, runID, reason string) error
type Run struct{ ID, Status, TaskID, ProjectRoot string; Stages []Stage; WaitingStageID, WaitingKind, WaitingPromptID string; Manifest Manifest }
type Stage struct{ ID, Status string; Envelope *Envelope }
type Envelope struct{ Status, Summary string; Artifacts []string; Payload map[string]any }
type Manifest struct{ PipelineBody map[string]any; TaskBody, TaskSHA256 string }
type Verification struct{ Attempts []Attempt }
type Attempt struct{ Attempt int; Status, Outcome string; Checks []Check } // Outcome: verification_outcome
type Check struct{ ID, Status string; Stdout, Stderr string; ExitCode int }
func (v Verification) Latest() (Attempt, bool)
func (a Attempt) PassedStdout(checkID string) (string, bool) // trimmed stdout of a passed check
type Rejection struct{ Message, Code string; Status int }   // JSON {error: string} result: the run did not start
var ErrUncertain = errors.New("stageflow: start outcome uncertain")
```
`fakehost.New(t, root string, script Script) (url string, h *Host)` serves a real MCP server (go-sdk) at `/mcp` with `start_run`, `get_run`, `wait_run`, `get_stage`, `run_files`, `cancel_run`. For each started run it executes the `Script` callback for the stage (for example "write `hello.txt` and emit `{status: success, summary, payload}`"), then runs the pipeline's `verify` commands with `bash -c` in the checkout, recording checks and attempts and repairing up to `max_attempts` exactly as the notes describe. It can inject a lost reply, a rejection and a restart (all sessions return 404).
- [ ] **Tests:** `TestStartRunSendsBearerAndInlinePipeline`; `TestStartRunRejectionIsTyped` (`errors.As(err, *Rejection)`); `TestStartRunUnstructuredErrorIsUncertain` (`errors.Is(err, ErrUncertain)`); `TestWaitRunLoopsOnTimeout`; `TestClientReinitializesAfterSessionLoss`; `TestFindRunByTaskID`; `TestVerificationLatestAndPassedStdout`.
- [ ] Implement, run `go test -race ./internal/stageflow/...`, commit `Add the Stageflow MCP client and a fake Host for tests`.

### Task 2: Canonical digests and pipelines

**Files:** Create `internal/digest/digest.go` (+ test), `internal/pipelines/pipelines.go`, `internal/pipelines/implement.yaml`, `internal/pipelines/review.yaml`, `internal/pipelines/pipelines_test.go`.

**Interfaces:**
```go
func digest.Canonical(v any) ([]byte, error)  // JSON with sorted keys; numbers as json.Number
func digest.Of(v any) (string, error)         // hex sha256 of Canonical
type pipelines.Params struct{ Coder, Reviewer, Check, BaseSHA string; MaxAttempts int }
func pipelines.Implement(p Params) (map[string]any, error)
func pipelines.Review(p Params) (map[string]any, error)
func pipelines.Digest(p Params) (string, error) // digest.Of({"implement": Implement(p), "review": Review(p)}) with MaxAttempts = the approved budget
```
Templates use `text/template` with every interpolated value passed through a `yamlquote` function, then `yaml.Unmarshal`. Content is the notes' §2b (implement) and §2c (review) with these changes: drop every screenshot sentence (owner decision); keep the four verify checks `candidate`, `changes`, `acceptance`, `checked` verbatim; implement `gate_kinds: [free_text]`; review verdict enum `approve | changes_requested | needs_scope`; keep the `pr-summary.md` instruction; replace "the publisher" wording with "Frosty".
- [ ] **Tests:** `TestCanonicalSortsKeys`; `TestDigestStable` (same plan, different map insertion order → same digest); `TestImplementHasVerifyChecksAndRepair` (`max_attempts` equals Params, `retry_safety: idempotent`); `TestTemplateQuotesHostileCheck` (a check containing `'`, newline and `{{` renders as one string); `TestNoScreenshotInstructions`; `TestReviewVerdictEnum`.
- [ ] Implement, test, commit `Add canonical digests and embedded pipelines`.

### Task 3: Mirrors and the stage helper

**Files:** Create `internal/gitops/mirror.go`, `internal/gitops/helper.go`, `internal/gitops/gitops_test.go`, `cmd/frosty/stagehelper.go`; modify `cmd/frosty/main.go`.

**Interfaces:**
```go
type Mirrors struct{ Dir string; Tokens func(ctx context.Context, repo string) (string, error) /* "" = anonymous */ }
func (m *Mirrors) Fetch(ctx context.Context, repo string, shas ...string) error // bare mirror at Dir/<owner>/<name>.git; fetches refs/heads/* and each SHA explicitly
func (m *Mirrors) Bundle(ctx context.Context, repo, sha string) (io.ReadCloser, error) // git bundle create - <sha>
type Helper interface {
    Create(ctx context.Context, dir, sha string, bundle io.Reader) error // new checkout at project_root/dir, detached at sha
    CloneLocal(ctx context.Context, dir, fromDir, sha string) error      // from another checkout under the same root
    Bundle(ctx context.Context, dir, base, head string) (io.ReadCloser, error) // git bundle create - head ^base
    Remove(ctx context.Context, dir string) error
}
func NewSudoHelper(binary, stageAccount, projectRoot string) Helper // runs: sudo -n -u <account> <binary> stagehelper <op> --root <root> ...
func NewLocalHelper(projectRoot string) Helper                      // same operations in-process, for tests and single-user dev
```
`frosty stagehelper <create|clone-local|bundle|remove> --root <abs> --dir <rel> [...]`: refuses a non-absolute root, a `dir` that is not `filepath.IsLocal` or doesn't start with `.frosty/`, a path that resolves (after `EvalSymlinks` of the parent) outside the root, and `create` on an existing path. Bundles go to stdout; `create` reads its bundle from stdin. Exit non-zero with a one-line reason on any refusal.
- [ ] **Tests:** `TestFetchGetsUnreachableApprovedSHA` (a SHA no longer at a branch tip after a force-push is still fetched); `TestFetchPassesTokenPerCommand` (no token in `config` of the mirror afterwards); `TestHelperCreateCloneBundleRemove` (local helper end to end with temp repos); `TestHelperRefusesEscapes` (`../x`, absolute dir, symlinked parent, existing path); `TestStagehelperCommandRefusesBadRoot`.
- [ ] Implement, test, commit `Add git mirrors and the stage helper`.

### Task 4: Delivery storage

**Files:** Create `internal/store/migrations/0004_delivery.sql`, `internal/store/delivery.go`, `internal/store/delivery_test.go`.

**Interfaces (package `store`; every write notifies and appends an event):**
```go
type Target struct{ Repo, BaseBranch, Check, Coder, Reviewer string; Budget int; UpdatedAt time.Time }
type Draft struct{ Name, Repo, BaseBranch, Spec, Check, Coder, Reviewer string; Budget int; CreatedAt, UpdatedAt time.Time }
type Batch struct{ ID int64; Digest, Status string; CreatedAt time.Time; DecidedAt *time.Time; DecidedBy string } // awaiting_approval | approved | denied | withdrawn
type Task struct{ ID, BatchID int64; Position int; Name, Repo, PlanJSON, PlanDigest, Status, Step string;
    AttemptsUsed, Round, Budget int; Candidate, Verdict, Feedback, Summary, PRSummary, Error string;
    CreatedAt, UpdatedAt time.Time; StartedAt, FinishedAt *time.Time }
type Step struct{ ID, TaskID int64; Name string; Round int; StageflowTaskID, RunID, Checkout, Status string; Attempts int; StartedAt time.Time; FinishedAt *time.Time; Outcome string }
func (s *Store) SaveTarget(ctx, Target) error; Targets(ctx) ([]Target, error); Target(ctx, repo) (Target, bool, error)
func (s *Store) SaveDraft(ctx, Draft) error; DeleteDraft(ctx, name) error; Drafts(ctx) ([]Draft, error)
func (s *Store) CreateBatch(ctx, digest string, tasks []Task) (Batch, error)  // tasks start "awaiting_approval"
func (s *Store) DecideBatch(ctx, id int64, digest, status, by string) error   // digest must match; awaiting_approval only
func (s *Store) Batch(ctx, id) (Batch, []Task, error); BatchesAwaiting(ctx) ([]Batch, error)
func (s *Store) NextQueued(ctx, maxTasks, maxPerRepo int) (Task, bool, error) // FIFO; respects both limits against running tasks
func (s *Store) UpdateTask(ctx, Task) error; Task(ctx, id) (Task, error); TasksByStatus(ctx, statuses ...string) ([]Task, error)
func (s *Store) SaveStep(ctx, Step) (Step, error); Steps(ctx, taskID) ([]Step, error); OpenSteps(ctx) ([]Step, error)
func (s *Store) Limits(ctx, defaults config.Limits) (config.Limits, error) // settings max_tasks / max_tasks_per_repo / budget override config
```
Task statuses: `awaiting_approval`, `queued`, `running`, `reviewed` (slice 5 picks up), `needs_scope`, `budget_exhausted`, `withdrawn`, `denied`, `error`. `Step` holds the progress segment: `implement`, `acceptance`, `review`.
- [ ] **Tests:** `TestDecideBatchRequiresMatchingDigest`; `TestNextQueuedRespectsLimits` (4/2: three tasks for repo A and two for B queued with one A running → next is A then B, never a third A); `TestLimitsFromSettingsOverrideConfig`; `TestStepRoundTrip`.
- [ ] Implement, test, commit `Add delivery storage`.

### Task 5: Plans, batches and the MCP surface for work

**Files:** Create `internal/delivery/plan.go` (+ test), `internal/humanapi/humanapi.go` (+ test); modify `internal/agentapi` (new methods), `internal/mcpserver` (new tools, `TestToolListExact`), `internal/mcpserver/instructions.go`.

**Interfaces:**
```go
type delivery.Plan struct{ Repo, BaseBranch, BaseSHA, Name, Spec, Check, Coder, Reviewer string; Budget int; PipelinesDigest string }
func delivery.BuildPlan(ctx context.Context, d store.Draft, baseSHA string) (Plan, error) // validates; pipelines.Digest with Budget
func delivery.BatchDigest(plans []Plan) (string, error) // digest.Of({"plans": [digest of each plan in order]})
func (a *agentapi.API) SaveDraft / DeleteDraft / Drafts / SaveTarget / Targets
func (a *agentapi.API) SubmitBatch(ctx context.Context, names []string) (BatchPreview, error) // resolves each base branch tip via the GitHub reader, builds plans, CreateBatch, returns id, digest, plans and the dashboard URL /batches/<id>
func (a *agentapi.API) ListWork / GetWork / Withdraw(taskOrBatch) / Retry(taskID)
func humanapi.New(st *store.Store, sched *delivery.Scheduler) *API
func (h *humanapi.API) ApproveBatch(ctx context.Context, id int64, digest string, by Approver) error // re-derives the digest from stored plans; queues tasks; slice 6 adds the passkey assertion to Approver
func (h *humanapi.API) DenyBatch(ctx context.Context, id int64, by Approver) error
type humanapi.Approver struct{ Login, Node string }
```
`SaveTarget` requires the repository in `InstallationRepos` (slice 2). New MCP tools: `save_draft`, `delete_draft`, `list_drafts`, `save_target`, `list_targets`, `submit_batch`, `list_work`, `get_work`, `withdraw`, `retry`. Add a "Delivery" paragraph to the instructions: describe outcome, scope and acceptance; leave the approach to the implementer; every draft needs an acceptance check command; submitting a batch only asks Brian; never claim approval.
- [ ] **Tests:** `TestBuildPlanRejectsSameModels`; `TestBatchDigestChangesWithAnyPlan`; `TestSubmitBatchPinsBaseSHA`; `TestApproveBatchRejectsStaleDigest`; `TestMCPHasNoApproveTool` (still); boundary test still passes (`humanapi` not reachable from `mcpserver`).
- [ ] Implement, test, commit `Add plans, batches and the delivery MCP tools`.

### Task 6: The task runner

**Files:** Create `internal/delivery/runner.go`, `internal/delivery/evidence.go`, `internal/delivery/runner_test.go`.

**Interfaces:**
```go
type Runner struct{ Store *store.Store; SF *stageflow.Client; Mirrors *gitops.Mirrors; Helper gitops.Helper; ProjectRoot string; Log *slog.Logger }
func (r *Runner) Run(ctx context.Context, taskID int64) error // idempotent; resumes from stored steps
```
Algorithm (port of `reviewedRun`, notes §4): `remaining = budget`. Round k: ensure the mirror has the base SHA; implement checkout from the mirror bundle (round 1) or `CloneLocal` from the previous implement checkout at the candidate (later rounds); record a `starting` step; `start_run` implement with `max_attempts = remaining` and input `{plan fields, approval: plan digest, feedback?}`; on `ErrUncertain` or restart, `FindRunByTaskID`; wait terminal; `remaining -= len(attempts)`; verify (run succeeded, latest outcome `passed`, envelope `success`, `candidate` check stdout is 40-hex and equals `checked`); step `acceptance` is recorded from the `acceptance` check. Review: `CloneLocal` from the implement checkout at the candidate; `start_run` review with input `{plan fields, approval, candidate, implementation_run, attempt, previous_review?, implementer_claims?}`; verify `reviewed` stdout equals candidate and read `payload.verdict`; store summary and `pr-summary.md` (if declared). `approve` → task `reviewed` with `candidate`; `needs_scope` → `needs_scope`; `changes_requested` with `remaining > 0` → next round with the review summary as feedback; otherwise `budget_exhausted`. Stageflow transport errors retry with backoff up to 10 minutes, then `error`. Stop/withdraw cancels the active run with reason `withdrawn by Brian`.
- [ ] **Tests (fake Host from Task 1, local helper, temp git repos):** `TestRunnerHappyPath` (one round, verdict approve, task `reviewed`, candidate's parent is the base SHA); `TestRunnerCorrectionRound` (changes_requested then approve; attempts summed); `TestRunnerBudgetExhausted`; `TestRunnerNeedsScope`; `TestRunnerResumesAfterLostStartReply` (exactly one run for the step); `TestRunnerRestartsStepWhenRunNeverStarted`; `TestRunnerRetriesHostRestart`; `TestWithdrawCancelsRun`; `TestRunnerRejectsMismatchedCandidate`.
- [ ] Implement, test, commit `Add the resumable task runner`.

### Task 7: Scheduler, serve wiring and live progress

**Files:** Create `internal/delivery/scheduler.go` (+ test), `internal/web/work_progress.go`, `internal/web/batches.go`, `internal/web/templates/batch.html`; modify `internal/web/templates/work.html`, `cmd/frosty/serve.go`.

**Interfaces:** `type Scheduler struct{ Store; Runner; Defaults config.Limits; Log }`; `func (s *Scheduler) Loop(ctx context.Context)` (on start: resume `running` tasks; then on every store change or 15 seconds: start tasks from `NextQueued` with the current limits, one goroutine per task); `func (s *Scheduler) Stop(taskID int64)`.
Work page (spec §11.1): real counters; **Needs you** lists batches awaiting approval with a link to `/batches/<id>` (the read-only batch page shows every plan, base SHA, models, check, budget and the batch fingerprint; its Approve button arrives in slice 6) and tasks at `needs_scope`, `budget_exhausted`, `error`; **Running** rows show the step bar (Implement · Acceptance · Review), `attempt n of budget`, `round k`, elapsed time, Stop (POST, no passkey); **Queued** with Withdraw; **Recently finished** with the reason.
- [ ] **Tests:** `TestSchedulerHonoursLoweredLimit`; `TestSchedulerResumesRunningTasks`; `TestWorkPageShowsProgress` (a running task at review round 2 renders the bar with the first two segments done); `TestStopActionCancels`; `TestBatchPageShowsFingerprint`.
- [ ] Implement, run `go test -race ./...`, commit `Schedule tasks and show live progress`.

### Task 8: Real Host check (Claude)

Not for the implementing agent. On the Stageflow VM, with the pinned engine deployed (spec §7.3) and `STAGEFLOW_MAX_CONCURRENT_RUNS` ≥ 6, run one approved task against a sandbox repository and confirm the steps, progress and verdict match. Record results in `docs/verification.md`.
