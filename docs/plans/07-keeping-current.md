# Frosty slice 7: keeping work current — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Frosty PRs stay mergeable without Brian babysitting them: when a base branch moves, the reviewed change is replayed deterministically, re-checked and pushed with an exact lease; Brian can send a PR back with comments; Claude or Brian can ask for CI reruns (Brian approves); Claude can request advisory reviews of any PR; and questions a stage asks reach Brian, who answers from the dashboard.

**Architecture:** `internal/replay` ports `previewRebase` (merge-tree in Frosty's bare mirror, deterministic `commit-tree`). `internal/delivery` gains an updater that drives replay → replay-review → update-with-lease, reusing the runner for correction rounds and the publisher's git and GitHub helpers. Reruns, advisory PR reviews and stage questions are small flows on the same store, scheduler and passkey actions as slices 4–6.

**Tech Stack:** slices 1–6.

**Spec:** design §9.4 (budget), §9.5, §9.6 (send back, CI rerun, review an existing PR, stage questions), §10 (passkeys for send back, reruns and stage answers), §12 (`request_pr_review`, `request_rerun`; never answering or sending back over MCP). **Reference:** `docs/specs/stageflow-integration.md` §2 (replay-review and pr-review pipelines and prompts), §3 (replay decision), §4 (replay and update-with-lease), §5 (gates), §6 (reruns).

## Global Constraints

- Everything in slices 1–6's Global Constraints. Migration number `0007`.
- Replay commits are deterministic: `git merge-tree --write-tree --merge-base=<old base> <new base tip> <reviewed head>`, then `git commit-tree <tree> -p <new base tip>` with author and committer `Frosty <frosty@localhost>` and both dates equal to the reviewed head's committer date, message `Replay Frosty candidate <old head>`. The same inputs always give the same SHA.
- Replay outcomes: `current` (base tip unchanged or already an ancestor of the head), `already_included` (merged tree equals the base tip's tree), `conflict` (merge-tree exit 1; record the conflicting paths), `needs_verification` (a new commit).
- Deterministic replays do not spend the budget; correction rounds (after a conflict, a replay-review `changes_requested`, or a send-back) do (design §9.4).
- Updating a PR: `git push --force-with-lease=refs/heads/frosty/<approval>:<exact old head> <remote> <new>:refs/heads/frosty/<approval>`; verify the remote tip; wait for the PR's head to report the new SHA (backoff 0.5 s, 1 s, 2 s, 4 s); post one comment with the marker `<!-- frosty-update <old> <new> -->` (skipped if present); dismiss Brian's APPROVED review of the old head with the App token (`PUT …/reviews/{id}/dismissals`, message "Frosty updated the PR; review the new head"); the task returns to `ci` and then `your_review`. Never update a PR in `merging`.
- Send back, rerun approval and stage answers are passkey actions (`send_back`, `approve_rerun`, `answer_question`). Text Brian types (send-back comments, answers) is stored in the server-side challenge record and bound by its SHA-256 in `Binding`, so the request that carries the assertion cannot change it.
- Reruns: before calling `POST /repos/{o}/{r}/actions/runs/{id}/rerun-failed-jobs` (token narrowed to `actions: write` on one repository), re-read the run and require the approved `id`, `head_sha`, `run_attempt`, `status: completed`, `conclusion: failure`; record the request as `unknown` **before** the POST so a lost reply never re-posts.
- Advisory PR reviews never write to GitHub; they count against `max_tasks` and `max_tasks_per_repo` like a task.
- New task statuses: `updating` (replay or update in progress), `question` (a stage is waiting for Brian).

## Review Focus

1. The base branch moves while Brian has the PR page open and has approved the old head: the update dismisses that approval, and the page reloads to the new head; Approve and merge at the old head is refused (slice 6 binding). (Test in Task 3.)
2. Someone else pushes to `frosty/<approval>`: the lease fails, nothing is overwritten, the task goes to `error` "PR branch changed outside Frosty". (Test in Task 3.)
3. A replay conflicts and the budget is spent: the task becomes `needs_scope` with the conflicting paths, and the PR is left as it was. (Test in Task 2.)
4. A rerun request is approved after the run was already rerun by someone else (`run_attempt` changed): refused, nothing posted, audit row `refused: run changed`. (Test in Task 5.)
5. Claude submits a send-back or a stage answer through any MCP tool or dashboard endpoint without a passkey: impossible (no such tool; endpoints require a passkey challenge whose bound text matches). (Test in Tasks 4 and 7.)

---

### Task 1: Deterministic replay

**Files:** Create `internal/replay/replay.go` (+ test).

**Interfaces:**
```go
type replay.Outcome struct{ Kind string; Commit string; Paths []string } // Kind current|already_included|conflict|needs_verification
func replay.Preview(ctx context.Context, gitDir, oldBase, newBase, head string) (Outcome, error) // gitDir: Frosty's bare mirror
```
Requires `merge-base(oldBase, newBase) == oldBase` (base only moved forward); otherwise an error "base branch was rewritten".
- [ ] **Tests (temp repos):** `TestPreviewCurrent`; `TestPreviewReplaysDeterministically` (same SHA on two calls and across two clones); `TestPreviewConflictPaths`; `TestPreviewAlreadyIncluded`; `TestPreviewRewrittenBase`.
- [ ] Implement, test, commit `Add deterministic replay`.

### Task 2: Replay review and correction rounds

**Files:** modify `internal/pipelines` (embedded `replay-review.yaml` from reference §2, with the same changes as slice 4's templates), `internal/delivery` (new `updater.go` + test), `internal/store` (statuses, replay records on steps: step names `replay`, `replay_review`).

**Interfaces:**
```go
type delivery.Updater struct{ Runner *Runner; Publisher *publish.Publisher; Mirrors *gitops.Mirrors; Store *store.Store; Log *slog.Logger }
func (u *Updater) Refresh(ctx context.Context, taskID int64) error // idempotent; resumes from stored steps
```
Flow: fetch the base branch into the mirror; `Preview`; `current` → nothing; `already_included` → close the PR with a comment "Already included in <base> at <sha>", task `closed`; `needs_verification` → create a checkout from the mirror at the replayed commit, run replay-review (acceptance included, reference §3 `replayDecision`), approve → Task 3's update; `changes_requested` or `conflict` → a correction round through the runner from the replayed commit (or from the new base with the conflict paths as feedback) within the remaining budget, then a normal review; no budget → `needs_scope`.
- [ ] **Tests (fake Host, local remotes):** `TestRefreshReplayApproved`; `TestRefreshReplayNeedsCorrection` (budget charged only for the correction); `TestRefreshConflictNoBudget` (Review Focus 3); `TestRefreshAlreadyIncludedClosesPR`; `TestRefreshResumesAfterRestart`.
- [ ] Implement, test, commit `Replay reviewed changes onto moved bases`.

### Task 3: Update with a lease

**Files:** modify `internal/gitops/mirror.go` (`UpdateWithLease(ctx, repo, old, new, branch, token) error`), `internal/publish` (`Update(ctx, taskID, old, new string) error`: push, wait for the PR head, comment marker, dismiss approvals of the old head, task → `ci`), `internal/github` (`DismissReview`, `ListComments`, `CreateComment`, `ClosePull`).
- [ ] **Tests:** `TestUpdateWithLeaseRefusesForeignPush` (Review Focus 2); `TestUpdateDismissesOldApproval` (Review Focus 1); `TestUpdateCommentIdempotent`; `TestUpdateSkipsMergingTasks`; `TestUpdateTokenNotInArgs`.
- [ ] Implement, test, commit `Update PRs with an exact lease`.

### Task 4: Triggers and send back

**Files:** modify `cmd/frosty/serve.go` (a `push` notice to a tracked PR's base branch schedules `Refresh` for each open Frosty PR on that branch, debounced 30 s; `stale_base` tasks from slice 5 also schedule it), `internal/delivery/scheduler.go` (hourly `Refresh` sweep of open Frosty PRs), `internal/humanapi` (`SendBack(ctx, taskID, head, comments string, by Approver)`), `internal/web` (Send back form on the PR page: comments textarea → passkey `send_back` bound to task, head and SHA-256 of the comments).
Send back: a correction round from the current head with the comments as feedback (budget charged), normal review, then `Update`; no budget → `needs_scope`.
- [ ] **Tests:** `TestPushNoticeSchedulesRefresh`; `TestSendBackNeedsPasskeyAndBoundText` (changing the comment text after begin → refused; Review Focus 5); `TestSendBackRunsCorrectionAndUpdates`; `TestSendBackWithoutBudget`.
- [ ] Implement, test, commit `Refresh on base pushes and send back with comments`.

### Task 5: CI reruns

**Files:** create `internal/delivery/reruns.go` (+ test); modify `internal/store` (`reruns` table: repo, run id, attempt, head SHA, requested by, status `requested|approved|unknown|done|refused`, reason), `internal/agentapi` + `internal/mcpserver` (`request_rerun(repo, run_id, reason)`: only for a failed run on a tracked Frosty PR head or a watched repository), `internal/humanapi` (`ApproveRerun`), `internal/web` (Needs you row with Approve 🔑 and Dismiss).
- [ ] **Tests:** `TestRequestRerunValidatesRun`; `TestApproveRerunRechecksAttempt` (Review Focus 4); `TestRerunWritesUnknownBeforePost` (a lost reply leaves `unknown` and is never re-posted); `TestRerunTokenNarrowedToActions`.
- [ ] Implement, test, commit `Add approved CI reruns`.

### Task 6: Advisory PR reviews

**Files:** modify `internal/pipelines` (embedded `pr-review.yaml` from reference §2), create `internal/delivery/prreview.go` (+ test); modify `internal/store` (`pr_reviews` table), `internal/agentapi` + `internal/mcpserver` (`request_pr_review(repo, number, focus)`, `get_pr_review(id)`; results wrapped as untrusted), `internal/web` (PR list section "Advisory reviews" and a page per review).
Flow: fetch `refs/pull/<n>/head` into the mirror (forks included), create a checkout at that SHA, run pr-review, store verdict, summary and findings; no GitHub writes.
- [ ] **Tests:** `TestPRReviewForkHead`; `TestPRReviewMakesNoGitHubWrites` (fake GitHub fails on any non-GET); `TestPRReviewCountsAgainstLimits`; `TestPRReviewResultWrapped`.
- [ ] Implement, test, commit `Add advisory reviews of existing PRs`.

### Task 7: Stage questions

**Files:** modify `internal/delivery/runner.go` (wait with `until: any`; a `waiting` run records the question and sets the task to `question`), `internal/store` (`questions` table: task, run id, stage id, prompt id, kind, message, sub-questions JSON, status `open|answered|withdrawn`), `internal/humanapi` (`AnswerQuestion(ctx, questionID, answer Answer, by Approver)` → `answer_gate`; task back to `running`), `internal/web` (Needs you row and an answer form per kind: free text, confirm, multi-question → passkey `answer_question` bound to question id and SHA-256 of the canonical answer JSON), `internal/agentapi` + `internal/mcpserver` (questions visible in `get_work`, wrapped; no answer tool).
- [ ] **Tests:** `TestRunnerRecordsQuestion` (fake Host gate); `TestAnswerQuestionNeedsPasskeyAndBoundAnswer` (Review Focus 5); `TestAnswerResumesRun`; `TestAnswerTooLarge` (over 64 KiB refused before calling Stageflow); `TestWithdrawWithOpenQuestion`.
- [ ] Implement, run `go test -race ./...`, commit `Surface stage questions and answer them with a passkey`.
