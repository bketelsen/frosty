# Frosty slice 6: human actions — implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Brian approves batches, and approves or approves-and-merges Frosty PRs as `bketelsen`, from the dashboard, each with a passkey touch bound to exactly what the page showed. The Pull requests list and PR page (diff, checks, how Frosty got here) arrive with them.

**Architecture:** `internal/passkey` wraps go-webauthn: passkey registration (first one gated by a one-time setup code), and per-action challenges bound to `{kind, targets, binding}` that return the bound action on success, so a handler never takes action parameters from the request that carries the assertion. `internal/humanapi` performs the actions with the repository App's user token and re-checks the binding against live state (batch digest, PR head). `internal/web` adds the batch Approve/Deny bar, the PR list and PR page, and the passkey settings page. `internal/mcpserver` gains read-only PR tools only.

**Tech Stack:** `github.com/go-webauthn/webauthn` v0.18.2 (pinned), slices 1–5, GitHub REST and GraphQL with user tokens.

**Spec:** design §10 (all of it), §11.1 (Needs you actions), §11.2, §11.3, §12 (MCP stays without approvals). Send back, CI reruns and stage questions are slice 7.

## Global Constraints

- Everything in slices 1–5's Global Constraints. Migration number `0006`.
- Passkey required: approve a batch; approve a PR; approve and merge. No passkey: deny a batch (and everything slice 4 already allows). Removing a passkey or adding a second one requires a passkey; adding the first requires the setup code.
- WebAuthn: RP ID = the dashboard host name (tsnet `CertDomains()[0]`; `localhost` in devmode), RP origin = `https://<host>` (`http://localhost:<port>` in devmode only). User verification **required** at registration and at every assertion; an assertion without the UV flag is refused. A clone warning from the library is refused.
- Challenges: 32 random bytes from go-webauthn, kept server-side with the bound action; single use (removed on the first finish attempt, success or not); expire after 2 minutes; at most 16 outstanding.
- The bound action is `{Kind: "approve_batch"|"approve_pr"|"approve_merge"|"add_passkey"|"remove_passkey", Targets: []string, Binding: string, Summary: string}`; `Binding` is the batch digest or the PR head SHA. The summary text shown next to the passkey button is generated from the bound action, e.g. `Approve 3 tasks in batch 12 (fingerprint 3f9a…c21b)`, `Approve frostyard/sled#42 at 1a2b3c4 as bketelsen`, `Approve and merge frostyard/sled#42 at 1a2b3c4 as bketelsen`.
- The setup code: 12 characters from an unambiguous alphabet, printed once to stderr by `frosty serve` on a start with no registered passkeys (`Passkey setup code: XXXX-XXXX-XXXX (valid until the first passkey is registered)`); only its SHA-256 is stored (settings key `passkey_setup_hash`); five wrong entries replace it with a new code (printed again).
- Approve as bketelsen: `POST /repos/{o}/{r}/pulls/{n}/reviews` with `event: APPROVE`, `commit_id: <bound head>`, using `UserTokens.Access` for the repository's App. Before calling, the PR must be open, its head must equal the binding, and it must be a Frosty PR tracked in `prs`.
- Approve and merge: approve as above (skipped if Brian's latest review at this head is already APPROVED); then GraphQL `markPullRequestReadyForReview`; then record a merge wait. Frosty's watcher merges with `mergePullRequest(expectedHeadOid: <bound head>, mergeMethod: <method>)` only when at least 60 s have passed since ready, every workflow run on that head created after ready has finished with success, skipped or neutral, and the required checks pass on that head; 45-minute limit, then `ci_failed`. GitHub auto-merge is never used (it does not remember the expected head). Approve and Approve and merge are offered only for tasks in `your_review` or `approved` whose recorded head equals the binding and whose CI passed on that head. The owner's diff view is never passed through secret scrubbing and is fetched with the exact base and head SHAs (compare API). Merge method: the target's `merge_method` (new optional field: `squash`, `merge` or `rebase`), else the first the repository allows in the order squash, merge, rebase.
- If the head moved at any point, nothing is approved or merged; the page reloads to the new head and the action must be taken again.
- Every decision writes an `approvals` row: kind, targets, binding, login, Tailscale node, credential id, outcome (`done`, `refused: <reason>`, `error: <reason>`), time.
- New task statuses: `approved` (Brian approved, not merging), `merging`.

## Review Focus

1. A challenge issued for "approve PR #42 at head A" is replayed after the head moved to B: refused, nothing approved, `approvals` row `refused: head moved`. (Test in Task 3.)
2. A valid assertion for one challenge is submitted with another challenge's id: refused, both challenges consumed. (Test in Task 1.)
3. An assertion whose authenticator data lacks the UV flag: refused (design §18 item 5). (Test in Task 1.)
4. A cross-site POST to any passkey finish or Deny endpoint: refused by `protect()` before the passkey code runs. (Test in Task 4.)
5. Approve-and-merge where `markPullRequestReadyForReview` triggers new required checks: the task goes to `merging` (auto-merge or Frosty's watcher), never merges before the required checks pass, and merges with `expectedHeadOid`. (Test in Task 3.)

---

### Task 1: Passkeys

**Files:** Create `internal/passkey/passkey.go`, `internal/passkey/challenges.go`, `internal/passkey/softauth_test.go` (a software authenticator: P-256 key, authenticatorData with chosen flags, clientDataJSON, signature), `internal/passkey/passkey_test.go`, `internal/store/migrations/0006_human.sql`, `internal/store/passkeys.go` (+ test).

**Interfaces:**
```go
type passkey.Action struct{ Kind string; Targets []string; Binding, Summary string }
type passkey.Service struct{ /* webauthn, store, challenges */ }
func passkey.New(st *store.Store, rpID, origin, owner string) (*Service, error)
func (s *Service) SetupCode(ctx context.Context, out io.Writer) error                         // prints a new code if no passkeys exist
func (s *Service) BeginRegistration(ctx context.Context, setupCode string) (json.RawMessage, string, error) // returns creation options and challenge id; needs a valid setup code when no passkeys exist, else returns ErrNeedsPasskey
func (s *Service) FinishRegistration(ctx context.Context, challengeID, label string, r *http.Request) error
func (s *Service) BeginAction(ctx context.Context, a Action) (json.RawMessage, string, error)   // assertion options and challenge id
func (s *Service) FinishAction(ctx context.Context, challengeID string, r *http.Request) (Action, Credential, error)
var ErrNeedsPasskey, ErrChallenge, ErrVerification error
```
Store: `passkeys(id, label, credential_json, created_at, last_used_at)`, `approvals(...)` as in Global Constraints. `FinishAction` updates the credential's sign count and `last_used_at`.
- [ ] **Tests:** `TestFirstRegistrationNeedsSetupCode`; `TestSetupCodeRotatesAfterFiveFailures`; `TestSecondPasskeyNeedsPasskey` (`add_passkey` action); `TestActionRoundTrip` (software authenticator with UP|UV → returns the bound action); `TestActionWithoutUVRefused` (Review Focus 3); `TestChallengeSingleUse`; `TestChallengeExpiresAfterTwoMinutes`; `TestAssertionForOtherChallengeRefused` (Review Focus 2); `TestWrongOriginRefused`; `TestCloneWarningRefused`.
- [ ] Implement, test, commit `Add passkeys bound to actions`.

### Task 2: GitHub user-token actions

**Files:** modify `internal/github` (add `ApprovePull`, `PullReviews`, `MarkReady`, `MergePull`, `EnableAutoMerge`, `RepoMergeSettings`, `PullFiles`); tests with the httptest fake.

**Interfaces:**
```go
func (c *Client) ApprovePull(ctx, user Token, repo string, n int, head string) error
func (c *Client) PullReviews(ctx, tok Token, repo string, n int) ([]Review, error)        // latest per user: Login, State, CommitID
func (c *Client) MarkReady(ctx, user Token, nodeID string) error                           // GraphQL
func (c *Client) MergePull(ctx, user Token, nodeID, head, method string) (merged bool, blocked bool, err error) // GraphQL mergePullRequest with expectedHeadOid; blocked = pending required checks
func (c *Client) EnableAutoMerge(ctx, user Token, nodeID, head, method string) (allowed bool, err error)
func (c *Client) RepoMergeSettings(ctx, tok Token, repo string) (squash, merge, rebase, autoMerge bool, err error)
func (c *Client) PullFiles(ctx, tok Token, repo string, n int, max int) ([]PullFile, bool, error) // filename, status, additions, deletions, patch; truncated flag
```
- [ ] **Tests:** `TestApprovePullSendsCommitID`; `TestMergePullSendsExpectedHeadOid`; `TestMergePullBlockedByChecks` (GitHub's "Required status checks are expected" / "is not mergeable" GraphQL errors map to `blocked`); `TestPullFilesTruncates` (over 300 files or 1 MiB of patch).
- [ ] Implement, test, commit `Add PR review and merge calls for user tokens`.

### Task 3: humanapi actions

**Files:** modify `internal/humanapi/humanapi.go` (+ test), `internal/ci` (merge-when-green for `merging` tasks), `internal/store` (statuses, `merge_method` on targets).

**Interfaces:**
```go
type humanapi.Approver struct{ Login, Node, CredentialID string }
func (h *API) ApproveBatch(ctx, id int64, digest string, by Approver) error      // existing; now requires CredentialID
func (h *API) DenyBatch(ctx, id int64, by Approver) error                         // existing; no passkey
func (h *API) ApprovePR(ctx, taskID int64, head string, by Approver) error
func (h *API) ApproveAndMerge(ctx, taskID int64, head string, by Approver) error
```
Each re-reads live state (batch digest from stored plans; PR open, head and draft state from GitHub with a read token) and refuses with an `approvals` row if the binding no longer holds.
- [ ] **Tests:** `TestApprovePRRefusesMovedHead` (Review Focus 1); `TestApprovePRUsesRepoAppUserToken` (frostyard vs bketelsen App chosen by the repository); `TestApproveAndMergeHappyPath` (approve, ready, merge with expectedHeadOid, task `merging` then `merged` on the webhook); `TestApproveAndMergeWaitsForChecks` (Review Focus 5, both the auto-merge path and Frosty's watcher path); `TestApproveSkipsWhenAlreadyApprovedAtHead`; `TestEveryDecisionAudited`; `TestUserNotLinkedIsClearError`.
- [ ] Implement, test, commit `Approve and merge as Brian with live binding checks`.

### Task 4: Dashboard

**Files:** create `internal/web/passkeys.go`, `internal/web/prs.go`, `internal/web/static/passkey.js` (no framework: `navigator.credentials.create/get`, base64url helpers, POST with `Datastar-Request: true`), templates `prs.html`, `pr.html`, `settings_passkeys.html`; modify `batches.go`, `batch.html`, `work.html`, `layout.html` (Pull requests nav link live), `server.go`.

Routes: `POST /passkey/begin` (body: `{kind, targets, binding}`; the server rebuilds the summary from live state, never from the body's text), `POST /passkey/finish` (challenge id + assertion; performs the bound action through humanapi and patches the page), `GET /settings/passkeys`, `POST /settings/passkeys/register/begin|finish`, `POST /batches/{id}/deny`; `GET /prs`, `GET /prs/{owner}/{repo}/{n}`, `GET /live/prs/{owner}/{repo}/{n}` (SSE: head changes reload the page with a banner "New commits; review the new head"). All POSTs go through `protect()`.
PR page per §11.2: title, repo, GitHub link, base and head SHAs, behind-base indicator, checks on the exact head (Frosty's two runs first), "How Frosty got here" (spec link, attempts used, review rounds, reviewer notes escaped), file list, unified diff (escaped; additions and deletions styled; truncated with a GitHub link), action bar with the summary sentence next to each passkey button and the line "Actions apply only to head `<short>`".
Batch page: Approve N tasks 🔑 and Deny. Work page Needs you: `your_review` rows link to the PR page with Approve 🔑 and Approve and merge 🔑.
- [ ] **Tests:** `TestPasskeyEndpointsRequireProtect` (Review Focus 4); `TestBeginIgnoresClientSummary`; `TestPRPageEscapesDiffAndNotes`; `TestPRPageShowsHeadBinding`; `TestBatchPageApproveFlow` (software authenticator end to end through the HTTP handlers); `TestSettingsPasskeysFirstRegistration`.
- [ ] Implement, test, commit `Add PR pages and passkey-gated actions to the dashboard`.

### Task 5: MCP reads and serve wiring

**Files:** modify `internal/agentapi`, `internal/mcpserver` (tools `list_prs`, `get_pr`: state, head, CI, Brian's review state, URL; no diff text beyond file names and counts), `cmd/frosty/serve.go` (passkey service with the tsnet host, setup code on start, humanapi with GitHub).
- [ ] **Tests:** `TestToolListExact` updated; `TestMCPHasNoApproveTool` still passes; `TestServePrintsSetupCodeOnce`.
- [ ] Implement, run `go test -race ./...`, commit `Wire passkeys and PR reads`.

### Task 6: Real check (Claude)

Not for the implementing agent. Register a real passkey on the deployed dashboard (phone and security key), approve a sandbox batch, approve-and-merge a sandbox PR; confirm the UV flag is enforced with an authenticator that skips UV if one is available (§18 item 5). Record in `docs/verification.md`.
