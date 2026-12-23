# Frosty: design

Repository: `bketelsen/frosty` (new, public). Go module `github.com/bketelsen/frosty`. This file lives at `docs/design/frosty.md`, with the mockup at `docs/mockups/dashboard-v2.html`.

Status: approved by the owner on 2026-12-19. Written for the builder. Sections marked **(my call)** are decisions the designer made and the owner has not explicitly confirmed. Everything else was decided with the owner (Brian, GitHub `bketelsen`).

Rationale: [ADR-0004](../adr/0004-run-frosty-as-one-go-binary-with-two-processes.md), [ADR-0005](../adr/0005-drive-stageflow-as-a-black-box-delivery-engine.md), [ADR-0006](../adr/0006-authenticate-with-tailscale-identity-on-tagged-nodes.md), [ADR-0007](../adr/0007-require-a-passkey-for-every-owner-action.md), [ADR-0008](../adr/0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0009](../adr/0009-store-state-in-one-sqlite-database.md), [ADR-0010](../adr/0010-render-the-dashboard-on-the-server-with-datastar.md), [ADR-0011](../adr/0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md), [ADR-0012](../adr/0012-merge-only-after-a-head-bound-approval-and-green-checks.md), [ADR-0013](../adr/0013-receive-webhooks-on-a-separate-node-behind-caddy.md), [ADR-0014](../adr/0014-title-commits-and-pull-requests-with-the-approved-conventional-commits-header.md), [ADR-0015](../adr/0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md), [ADR-0016](../adr/0016-label-pull-requests-ready-for-human-when-every-gate-has-passed.md), [ADR-0017](../adr/0017-deploy-main-from-a-verified-rolling-dev-release.md), [ADR-0018](../adr/0018-leave-workflow-changes-to-people.md), [ADR-0019](../adr/0019-merge-other-pull-requests-after-an-approving-advisory-review.md), [ADR-0020](../adr/0020-let-the-owner-give-a-stopped-task-one-more-attempt.md), [ADR-0021](../adr/0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md), [ADR-0022](../adr/0022-keep-host-problems-from-spending-attempts.md), [ADR-0023](../adr/0023-keep-bases-fresh-and-let-the-owner-order-the-queue.md), [ADR-0032](../adr/0032-let-one-delegated-office-agent-send-a-frosty-pr-back.md), [ADR-0033](../adr/0033-surface-outside-pull-requests-and-vet-dependabot-updates.md). Contract: [spec: Stageflow integration](../specs/stageflow-integration.md). Plan: [roadmap](../plans/roadmap.md). Vision: [product vision](vision.md).

## 1. Intent

Brian wants to hand work to an AI and have it get done, while staying the one who decides what runs and what ships.

Today that lives inside Stageflow as the "Frosty" example (`examples/frosty/` in the Stageflow fork). Stageflow's delivery pipeline is good: verified stages, repair attempts within a budget, independent review, a publisher that only pushes reviewed commits. Frosty's memory and GitHub inspection are good. The chat and agent experience inside Stageflow is not, and the artifact dashboards are read-only table viewers.

The new shape:

- **Claude or Codex is where Brian asks for work.** They connect to Frosty over MCP and can do everything except decide.
- **The Frosty dashboard is where Brian looks and decides.** It shows what needs him, what is running and how far along it is, the queue, the PRs Frosty opened (with diffs), and the memory. Brian never opens Stageflow.
- **Stageflow is a black box** that runs model work: implementation, acceptance checks, independent review, PR reviews. Frosty drives it through its API.

One service, `frosty`, is the middle piece: one MCP endpoint for the AI, one dashboard for Brian, the GitHub App, the work queue and the memory.

## 2. Goals

1. Brian can drive the whole process from an external Claude or Codex session: record findings and plans, draft specs, submit batches, follow progress, request PR reviews and CI reruns, read all memory and GitHub evidence.
2. Brian decides everything consequential from the dashboard: approving batches, approving CI reruns, approving PRs, merging. Each of those needs his passkey.
3. The dashboard shows, live: what needs Brian, running tasks with real step-by-step progress, the queue, PRs with diff view and checks, and memory (watches, findings, plans).
4. GitHub access goes through private GitHub Apps, with short-lived tokens narrowed to each job.
5. One Go binary, simple to deploy on Brian's homelab.

## 3. Non-goals (v1)

- Multiple users or tenants. Brian is the only user.
- Reaching the dashboard or MCP from the public internet, or from cloud Claude sessions.
- A Marketplace or public GitHub App.
- Contributing to repositories where the App is not installed (today's fork mode is dropped).
- Issue text screening (the TypeSafe `jev` classifier) and the research quarantine. See §13.
- Stageflow's chat, agents (Frosty, Partner, Research), artifacts, live reports and functions. Frosty stops using all of them.
- Importing existing data from Stageflow tables or the OpenBot portfolio snapshot. The database starts empty and Claude fills it, which doubles as the first real test of the MCP surface.
- Moving pipelines into GitHub Actions, or using GitHub Issues or Projects as the queue.

## 4. Anti-goals (failure even if it "works")

- Anything the AI can reach that approves, merges, or pushes outside the reviewed-publish path. The AI reaches Frosty from Brian's workstation, on Brian's tailnet, as Brian; Tailscale identity alone cannot tell Brian's click from the AI's request.
- A dashboard you can only look at. Every "needs you" item has its action on the page.
- Several endpoints the AI has to juggle. The AI connects to exactly one MCP server.
- Fake progress. Progress bars show real delivery steps and attempt counts, not guessed percentages.
- Publishing a commit other than the one that was reviewed.

## 5. Constraints (decided)

- Language: **Go**. Single static binary (`CGO_ENABLED=0`).
- Live updates: **Datastar** (owner's preference over htmx). Core Datastar 1.0 is released; Go SDK `github.com/starfederation/datastar-go` (`datastar.NewSSE`, `PatchElements`, `PatchSignals`).
- Access: **Tailscale**. The service joins Brian's tailnet with `tsnet` (`tailscale.com/tsnet`). Brian's tailnet is not shared with anyone.
- Hosting: Brian's homelab. Frosty and the Stageflow Host share the existing Stageflow VM. Caddy runs on a separate VM on the tailnet. The **only** internet-facing piece is the GitHub webhook route on that Caddy, with IP restrictions.
- Two processes (owner confirmed): `frosty serve` and `frosty webhook` (§7.1).
- GitHub: private **GitHub Apps** in phase one, one per account (§7.4). Frosty opens PRs on both `frostyard` and Brian's personal repositories.
- Accounts: the App's bot identity authors Frosty's commits and PRs (replacing the `frostyard-machines` machine user for installed repos). Brian approves and merges as `bketelsen`.
- Repository: `bketelsen/frosty`, public, standalone. Nothing secret or homelab-specific is committed; hostnames, ids and secrets live in local config.
- Memory moves into Frosty in phase one.
- Stageflow keeps running model work. It is used only through its API.

## 6. Approaches considered

- **A. Standalone Frosty service (chosen).** New Go service owns the queue, memory, GitHub App, MCP endpoint and dashboard; Stageflow is only a run engine. Clean separation, exactly the surface Brian wants, Stageflow untouched. Costs a new UI and a port of the Node worker logic.
- **B. Frosty mode inside Stageflow's console plus a Frosty toolset on Stageflow's MCP.** Fastest to a first screen by reusing the console, but Brian would still be opening Stageflow, Frosty keeps growing inside a large fork, and Stageflow's rule that any MCP client holding the drive token is the operator would have to be fixed in the Host. Rejected.
- **C. Like A, with memory moved later.** Originally proposed to avoid a migration. Folded into A because nothing currently depends on the Stageflow-hosted memory.
- Also rejected: investing in Stageflow's chat (competing with Claude and Codex on their strongest feature), and splitting Frosty into three MCP servers (the trust split now lives inside one service, see §7).

## 7. Architecture

```
 internet           Caddy VM (tailnet)                Stageflow VM (tailnet)
 GitHub ──webhooks──> Caddy ──(tailnet)──> frosty webhook (tsnet node "frosty-hooks")
                     POST /github/webhook        │ (local Unix socket: events.sock)
                     GitHub IP ranges only       v
 Brian's devices ─┐                       frosty serve (tsnet node "frosty")
 (tailnet)        ├──────────────────────> dashboard (Datastar) + /mcp + worker
 Claude/Codex   ──┘                        owns SQLite, secrets, GitHub, Stageflow client
 (workstation)                                   │ sudo, fixed helper          │ App tokens
                                                 v                             v
                                          stage account                   GitHub API
                                          (Stageflow Host, checkouts)
```

### 7.1 Processes and what each holds

One binary, two long-running modes, each a systemd unit under its own system user (owner confirmed two processes):

| Process | Listens on | Holds | Can do |
|---|---|---|---|
| `frosty serve` | tailnet only (tsnet node `frosty`, HTTPS); local Unix socket for the webhook process | SQLite database; both Apps' private keys and client secrets; Brian's GitHub user refresh tokens; Stageflow drive token; passkey public keys; tsnet state | Serves the dashboard and `/mcp`, runs the worker (queue, collectors, Stageflow, GitHub). Identifies every tailnet caller with `WhoIs`. Verifies passkey assertions before any human-only action. |
| `frosty webhook` | tailnet only (tsnet node `frosty-hooks`) | the Apps' webhook secrets; its tsnet state | Accepts requests only from the Caddy VM's node, verifies signatures, forwards minimal event notices to `frosty serve` over the local socket. |

Rules that make this hold:

- Inside `frosty serve`, the MCP handlers receive an **agent interface** that has no human-only methods at all; it is a separate Go type, not a flag. The only exception is the delegated `send_back` ([ADR-0032](../adr/0032-let-one-delegated-office-agent-send-a-frosty-pr-back.md)), whose shared rules live in `internal/correction`, which imports neither side. The dashboard handlers use the **human interface**, whose human-only methods require a verified passkey assertion bound to the action (§10). Keep the two in separate packages so an MCP handler cannot import the human side.
- The webhook process forwards only `{app_id, event, action, delivery_id, installation_id, repo, number or ref}`. The worker re-reads state from GitHub before acting on anything. A forged or replayed delivery can at worst cause an extra refresh. The worker dedupes `X-GitHub-Delivery` ids.
- A missed delivery is caught by polling. The CI watcher reads the PR of every task waiting for CI or a merge. Every five minutes, a reconciler reads each open PR whose task waits on the owner (Your review, approved, CI failed) and records a merge, a close or a push to its branch outside Frosty, as the `pull_request` webhook would have.
- GitHub tokens exist only in `frosty serve`'s memory. Never on disk, in git config, in remote URLs, in logs, in Stageflow task input, or in the stage account's environment. Git operations pass tokens per command (for example `http.extraHeader` through `-c`), never persisted.
- `frosty serve` is the only SQLite writer.

### 7.2 Network and identity

- `frosty serve` joins the tailnet as `frosty` with `tsnet`, serves HTTPS with `ListenTLS` (requires HTTPS enabled for the tailnet), and calls `LocalClient().WhoIs(ctx, r.RemoteAddr)` on every request.
  - Dashboard: allowed when `UserProfile.LoginName` equals the configured owner login. No login page, no sessions.
  - Requests from tagged nodes are always refused. Servers on the tailnet (the homelab host, the Stageflow VM, anything that runs model-written code) must be tagged so they never carry Brian's identity; otherwise a stage's shell could call the dashboard as Brian. Document this in the setup steps **(my call)**.
  - MCP: allowed only from configured node names (for example Brian's workstation) **(my call)**.
  - A Tailscale ACL should limit `tag:frosty` to Brian's devices; document it.
  - The Stageflow VM and the Caddy VM must themselves be tagged nodes, so a shell on either never carries Brian's identity.
- Passkeys (WebAuthn) need HTTPS on a stable hostname; the tsnet `ts.net` name provides both. Relying party id: the `frosty.<tailnet>.ts.net` host.
- Caddy runs on its own VM on the tailnet and exposes one route on one hostname: `POST /github/webhook`, proxied over the tailnet to `https://frosty-hooks.<tailnet>.ts.net/github/webhook`. Everything else returns 404. Body size cap: 25 MB (GitHub's payload cap). Caddy passes the raw body unchanged so signatures still verify.
  - `frosty webhook` checks `WhoIs` on every request and accepts only the Caddy VM's node (configured by node name or tag, for example `tag:caddy`). A Tailscale ACL should allow only that node to reach `frosty-hooks`. No other authentication is needed on this hop.
  - Source IPs: allow only GitHub's `hooks` ranges from `GET https://api.github.com/meta`. A daily systemd timer **on the Caddy VM** runs `frosty caddy-ips`, which rewrites a Caddy snippet and reloads Caddy; the single binary is copied there for this **(my call)**.
  - If Caddy sits behind another proxy, use the `client_ip` matcher with `trusted_proxies` configured. If it is directly exposed, `remote_ip`. Document both.
  - The webhook process verifies `X-Hub-Signature-256` (HMAC-SHA256 over the raw body, constant-time compare, `crypto/hmac.Equal`) before anything else.

### 7.3 Stageflow as a black box

Frosty treats Stageflow as a run engine reached through its **MCP endpoint** with a drive token held only by the worker. (Inline pipelines are MCP-only in Stageflow; its REST `POST /api/runs` takes pipeline paths.) Use the official MCP Go SDK client (`github.com/modelcontextprotocol/go-sdk`) over Streamable HTTP.

Calls used: `start_run` (inline `pipeline`, `checkout` relative to `project_root`, `git_sha`, task `input`), `get_run` / `wait_run` (or resource subscription to `stageflow://runs/{id}`), `cancel_run`, `list_waiting` and `answer_gate` (stage questions), `get_stage` / `run_files` (envelopes and artifacts).

**Which Stageflow (recommendation from a side review the owner asked for).** Frosty needs only the run engine: `start_run` / `get_run` / `wait_run`, `verify` with `on_verify_fail`, checkouts, envelopes, model access. Pin a small engine build instead of the fork's current `main`:

- Cut a branch in the Stageflow fork from the last upstream merge `5883b0c3`.
- Cherry-pick the three runtime fixes that followed it: `b50621bd` (Anthropic stage tool schemas; apply the selected Pi model), `e3e9b982` (stable installation UUID for OpenAI OAuth; `credentialBinding`), `63b083d0` (Pi 1.10.0). About 50 lines in 6 files under `src/agent`, `src/tools` and `src/runtime/credentialBinding.ts`.
- Also cherry-pick `a9997751` (independent packaging: update checks off in the Docker image, explicit telemetry endpoint, repository metadata, guarded registry publishing), so the pinned image does not contact the upstream project.
- Publish it as a container image; Frosty's config pins the image by digest. The fork's `main` stays for reference.
- Why this is safe: the 31 Frosty commits since `a9997751` change nothing in `src/runtime`, `src/engine`, `src/envelope`, `src/runread`, `src/toolExecutor`, `src/catalog` or `src/hitl`. Their other changes serve tables, chat and triggers, which Frosty no longer uses.
- The Host must be reachable only by the Frosty worker: bind it to loopback or a private network, and require a control token (`STAGEFLOW_REQUIRE_CONTROL_TOKEN=1` or `STAGEFLOW_CONTROL_TOKEN`; the shipped compose file turns the token off). If it runs as a container, the stage helper writes checkouts into the project volume as the container user's UID, and the container mounts no Frosty paths.

Claude and Codex never connect to Stageflow and never see its token. (Stageflow's Host treats any MCP client with the drive token as the operator, including `decide_agent_action` and `answer_gate`. That is why the token stays in the worker.)

**Co-location constraint.** `start_run` expects the checkout directory to already exist on the Host's filesystem. So the worker runs on the same machine or VM as the Stageflow Host, and prepares checkouts as the stage account through a narrow helper:

- `frosty stagehelper <op>` runs via a sudoers rule that allows only that command as the stage account. Operations: create a checkout from the worker's local mirror at a given SHA; bundle a candidate commit; read a declared run artifact. This replaces today's unrestricted `sudo -u stageflow`.
- The worker keeps bare mirrors per repository, fetched with read-only installation tokens. The stage helper fetches from the mirror path. The stage account never holds a GitHub credential.
- Permission is one-way: the stage account (which runs model-written shell commands) cannot read anything of the worker's.

Pipelines are owned by the frosty repository as YAML, embedded in the binary, and sent inline. Their digests are part of every plan (§9.2). Port them from `examples/frosty/delivery.mjs`, `evidence.mjs` and `frosty-pr-review.pipeline.yaml`:

- **implement**: one stage on the approved spec in a disposable checkout; `verify` with `checkout_changes` and the approved check `command`; `on_verify_fail: { mode: repair, max_attempts: <remaining budget>, include_failed_checks: true }`.
- **acceptance**: the approved check in a fresh clean checkout of the candidate commit, without ignored files.
- **review**: an independent model reviews the candidate against the spec; verdict `approve | changes_requested | needs_scope`; may declare a public-ready `pr-summary.md` artifact (port that part of `evidence.mjs`). From pipelines version 1 the review converges: only blocking findings (an unmet acceptance criterion, a failing test or check, a regression, a security flaw, a broken safety rule the spec names) justify `changes_requested`, everything else is a follow-up; a later round gets `previous_candidate` and `previous_findings` and judges what changed since; the last round gets `final_round`. Frosty's own rounds are not reviews under a repository's blocker-to-guard or corrections-record rules; an owner send-back is ([ADR-0021](../adr/0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)). No screenshot capture or upload: screenshots a task needs are committed to the repository like any other file and reviewed in the diff.
- **pr-review**: advisory review of an existing PR pinned at its head; verdict `approve | changes_requested | needs_context`; no GitHub writes.
- **replay-review**: review of a deterministic replay onto a new base. From version 1 it judges the replay, not the approved change, and with `same_patch` (equal `git patch-id --verbatim`) it approves without judging the code again; the acceptance check in the same run decides ([ADR-0021](../adr/0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)).
- **Version 2** adds a 20-minute `timeout_ms` to the acceptance check ([ADR-0022](../adr/0022-keep-host-problems-from-spending-attempts.md)).
- **Version 3** bounds each implement attempt to 45 minutes and each review or replay-review attempt to 20, waits for a stage answer included; a timed-out attempt fails its run ([ADR-0025](../adr/0025-bound-each-implement-and-review-attempt.md)).
- **Version 4** renders the version 3 pipelines. The updater publishes a same-patch replay without a replay-review run (§9.5, [ADR-0026](../adr/0026-publish-a-same-patch-replay-without-a-replay-review.md)).
- **Checkouts.** Every hour, and when Frosty starts, the stage helper removes the checkouts of merged, closed, withdrawn, denied and expired tasks ([ADR-0022](../adr/0022-keep-host-problems-from-spending-attempts.md)).
- **Versions.** Each plan records the pipelines version it was approved with (`pipelines`; absent means version 0). The stored-plan check rebuilds a plan with its own version, so an approved task never changes pipelines under it ([ADR-0021](../adr/0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)).

### 7.4 GitHub App

Frosty opens PRs on `frostyard` repositories **and** on Brian's personal repositories (owner decision). A private App can only be installed on the account that owns it, so there are **two private Apps with the same permissions and events** **(my call)**:

- one owned by the `frostyard` organization, installed on selected `frostyard` repositories;
- one owned by `bketelsen`, installed on selected personal repositories.

Why not one public, unlisted App: anyone with its link could install it and send webhooks to the homelab, and the worker would have to police an installation allowlist. Two private Apps keep "nobody else can install it" true at GitHub's end.

What two Apps change:

- Config, keys and token minting are keyed by App. Each repository maps to one App and installation.
- Both Apps can point at the same webhook URL, each with its own secret. The webhook process picks the secret by the App id in `X-GitHub-Hook-Installation-Target-ID` and rejects unknown App ids.
- Brian links his GitHub account to **both** Apps once. Approvals and merges on a repository use the user token from that repository's App (a user token only reaches repositories where its App is installed).
- Both Apps' bot identities author Frosty PRs; the dashboard treats them as the same Frosty.

Permissions:

| Permission | Level | Why |
|---|---|---|
| Contents | write | push publication branches; read code and compare |
| Pull requests | write | open draft PRs, update, close, dismiss stale reviews |
| Checks | write | post "Frosty acceptance" and "Frosty review" check runs (only Apps can create check runs) |
| Actions | write | rerun failed jobs after Brian approves |
| Issues | read | watches and findings |
| Commit statuses | read | CI that reports statuses instead of check runs |
| Metadata | read | required |
| Workflows | **none** | see below |

**No `workflows` permission (decided; the refusal was seen on 2026-12-20).** GitHub refuses Frosty pushes that touch `.github/workflows`, which closes the hole where a model-edited workflow runs with repository secrets. A task whose candidate touches workflow files ends in `publish_refused` right after implementation, before the review, with a reason naming the files; GitHub's refusal at publish stays as a backstop. People make workflow changes ([ADR-0018](../adr/0018-leave-workflow-changes-to-people.md)).

Events: `pull_request`, `pull_request_review`, `check_run`, `check_suite`, `status`, `workflow_run`, `push`, `issues`, `installation`, `installation_repositories`.

Tokens (worker only):

- Mint installation tokens per job with `ghinstallation/v2` or a direct call to `POST /app/installations/{id}/access_tokens`, narrowing `repositories` and `permissions`. Tokens last one hour.
  - Collector and reads: read-only permissions on the watched repositories.
  - Publish: `contents: write, pull_requests: write, checks: write` on one repository.
  - Rerun: `actions: write` on one repository.
- Brian's actions use a **user access token** from the same App: link once through the App's OAuth web flow (callback on the dashboard host), keep the refresh token in the worker. User tokens expire after 8 hours; refresh tokens after 6 months. Activity is attributed to `bketelsen`. (From 2027-01-05 new Apps only support expiring user tokens; design for expiry.)

Check runs on each Frosty PR head: **Frosty acceptance** (from the acceptance run) and **Frosty review** (verdict plus the review's `pr-summary.md`), each with a `details_url` to the task page on the dashboard.

## 8. Data model (SQLite)

Pure-Go driver `modernc.org/sqlite` (no cgo; pin `modernc.org/libc` to the version in its go.mod). WAL mode. Schema migrations embedded in the binary. `frosty backup` uses SQLite's online backup.

Entities (names indicative; the builder owns the schema):

- **repos**: owner/name, App installed (bool), installation id, default branch, publication target settings (base branch, default check command, default models), watch settings.
- **watches**: repo, cadence, enabled, last pass, attention flags (failing workflow, stale PRs).
- **snapshots**: what the collector saw (issues, PRs, workflow runs) Findings cite the issue, PR and run URLs and when they were observed. Frosty keeps the last five snapshots for each repository.
- **findings**: key, source (issue, PR, run URL), problem statement, status (`open | in_progress | deferred | resolved | dismissed`), defer reason and revisit condition. Scoped like memories through `finding_scopes` (at least one scope; migration 0022 turned each finding's old `repo` into a repository scope). `finding_fixes` records the PRs that fixed one, including PRs Frosty didn't open.
- **initiatives**: key, title, **summary (required, at least one sentence on what it is for)**, **done_when (required)**, status, order. Optionally scoped through `initiative_scopes`; `initiative_blockers` names the findings that block one.
- **milestones**: initiative, title, acceptance, evidence, status. `milestone_dependencies` holds their prerequisites as rows, with cycles refused. Prerequisite text that named no milestone moved into the milestone's evidence (migration 0022).
- **links_legacy**: the old free-form links table, kept read-only as history and shown nowhere. Migration 0022 converted its "fixed by" and "blocked by" rows into the typed tables above.
- **planning**: `plan_stages`, `plan_steps`, `plan_step_tasks` and `plan_step_dependencies` (with kinds in `plan_dependency_kinds`), from the planning design. Planning uses them from its release loop on; nothing writes them yet.
- **memories**: typed knowledge (decision, principle, goal, question, aspiration, fact) with a source, scoped to the org, to groups or to repositories, and ended by retiring, superseding or promoting, never deleted ([ADR-0027](../adr/0027-keep-memory-in-a-relational-schema-around-repositories.md)). They replaced the free-form `notes` table (migration 0021), which had replaced the portfolio `knowledge` and `relationships` tables.
- **drafts** (specs being written), **batches**, **tasks**, **steps** (per task: step name, attempt, round, Stageflow run id, timestamps, outcome), **prs**.
- **approvals**: an audit record of every human decision: action, target, bound digest or head SHA, actor login, Tailscale node, passkey credential id, time.
- **events**: append-only audit log of state changes; also feeds live updates.
- **webhook_deliveries**: delivery id dedupe.
- **settings**: model map, `max_tasks`, `max_tasks_per_repo`, budgets.

## 9. Work lifecycle

### 9.1 Task states and steps

A task moves through these steps; each is a segment of its progress bar:

1. **Draft**: Claude writes the spec (`save_draft`). Each draft needs an acceptance check command and a Conventional Commits title of at most 72 characters. The title becomes the PR title and the commit message.
2. **Awaiting approval**: Claude submits drafts as a batch (`submit_batch`). Appears in Needs you. When Brian approves the batch, Frosty deletes the drafts it was built from, unless one was saved again after submission; each task keeps its own copy of the approved plan. A denied or withdrawn batch keeps its drafts for revision.
3. **Queued**: Brian approved; waits for a slot. Two configurable limits (owner decision): `max_tasks` (running tasks overall, default **4**) and `max_tasks_per_repo` (default **2**). Both live in config and in the settings table, editable from the dashboard settings page (§11.5); a change applies to the next task picked, never stops a running one. Each task has its own checkout and branch, so two tasks on one repository don't share state; when one merges, the other's PR shows as behind and §9.5 updates it.
4. **Implement** (attempt n of budget).
5. **Acceptance**.
6. **Review** (round k). `changes_requested` with budget left → a correction round (back to Implement on the same checkout chain). `needs_scope` → stops in Needs you.
7. **Publish**: verify evidence (§9.3), push the reviewed commit to `frosty/<approval>`, open a **draft** PR, post check runs.
8. **CI**: wait for required checks on the exact head. Required check names come from branch protection and rulesets (port `ci.mjs`); fall back to "all reported PR checks" only after checks have registered; timeout 45 minutes (`limits.ci_timeout`), or the repository's own entry in `draft_ci_timeouts` ([ADR-0030](../adr/0030-set-the-draft-ci-wait-per-repository.md)). That entry never changes the merge wait in step 10.
9. **Your review**: CI passed. The PR stays a **draft** and appears in Needs you with its diff. Frosty adds `ready-for-human` only after confirming the live head, CI evidence and core's triage rule. It removes a tracked label on state exit or when a later probe finds that head or its checks no longer ready ([ADR-0016](../adr/0016-label-pull-requests-ready-for-human-when-every-gate-has-passed.md), [ADR-0031](../adr/0031-withdraw-stale-ready-for-human-labels.md)).
10. **Merging**: Brian approved; Frosty marks it ready and merges at the approved head when required checks pass (§10).
11. **Merged** or **Closed**.

For `frostyard/snosi`, CI also considers the overall outcomes of reported
GitHub Actions `pull_request` workflows for the exact head, whether or not
branch rules name those workflows. Recheck CI and the merge poll use the
same evidence. A run that hasn't reported isn't verified, and a skipped or
neutral workflow doesn't count as a success
([ADR-0029](../adr/0029-count-reported-snosi-pull-request-workflows.md)).
The ready-label probe also reads these exact-head workflow outcomes, even
before a run reports its first job.

Core's triage rule looks at the newest job per App and name across all event
types. The labeler separately applies the watcher's PR CI rules to the
uncollapsed jobs after joining their Actions events. A successful push job
cannot mask a failed PR job. Outside snosi, workflow outcomes do not gate the
label, and a required job's newer skipped PR report does not carry forward
its older success.

The labeler probes issued labels in Your review and Approved on startup or
on the next minute pass after an add, then about every five minutes. Known
negative reports still count if another page or source fails; repeated
unknown probes only withdraw a label if Frosty can confirm it is still on
an open PR. Owner, triage and Frosty removals do not re-arm the add in the
same ready period. A POST that overlaps a replay or gets an ambiguous reply
stays tracked for cleanup, not treated as valid on a new head. The labeler
leaves ongoing merge check decisions to the merge watcher. Stale checks can
change the label without changing the task, stored CI result or approval.

Other task statuses the code sets, besides `queued`, `running`, `merged` and `closed`: `reviewed`, `publishing`, `ci`, `your_review`, `approved`, `merging`, `updating`, `question` and `awaiting_approval` (a task in a batch waiting for your decision) for the steps above and the work around them; and `needs_scope`, `budget_exhausted`, `publish_refused`, `ci_failed`, `stale_base` (handled by §9.5), `withdrawn`, `denied` and `error` (infrastructure; retryable unless the external PR head or branch changed) for tasks that stopped or finished.

### 9.2 Plans and batches

Each task's plan is canonical JSON: repo, base branch, base SHA, title, spec, check command, coder model, reviewer model (must differ from the coder), budget (default 4), pipeline digests, publication target (draft PR on the repo). The plan digest is SHA-256 over the canonical JSON; the batch digest covers its plans. Port the digest and verification approach from `delivery.mjs` and `publish.mjs`.

Brian's approval binds the batch digest. Any change to any plan makes a new batch. Tasks run on the approved base SHA even if the branch has moved; the PR then shows as behind and §9.5 updates it (owner confirmed; today a moved base invalidates the approval). A batch holds at most 6 tasks per repository, and `submit_batch` warns about drafts in one repository whose specs name the same file ([ADR-0023](../adr/0023-keep-bases-fresh-and-let-the-owner-order-the-queue.md)).

### 9.3 Evidence before publishing

Before pushing, the worker re-verifies from Stageflow, as `publish.mjs` does today: every run in the chain succeeded; the latest attempt's verification outcome is `passed`; the envelope status is `success`; the task input carries the approved plan digest; the reviewed commit equals the candidate; the reviewer was the independent model and its verdict was `approve`; attempts used stay within the budget. **The published commit is byte-identical to the reviewed commit.**

### 9.4 Budget

One budget per approved task (default 4), shared by implement repair attempts, review correction rounds, replays that need corrections, and Brian's send-backs. Deterministic replays do not spend it. With pipelines version 1, each conflicted replay first gets its own allowance of 2 attempts, which never count as attempts used; only after those does its correction spend the budget ([ADR-0021](../adr/0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)). A failed implementation run whose checks name a known host problem (a full disk, golangci-lint's shared lock) gets those attempts back as grant steps marked as Frosty's, at most 2 per task, and starts a new try; before any run, Frosty waits while the Stageflow host has less than `stageflow.min_free_gb` free ([ADR-0022](../adr/0022-keep-host-problems-from-spending-attempts.md)). When a task stops only because it has no attempts left, Brian can give it one more attempt with a passkey: an audited grant that the runner, the updater and the publication proof count from the round it starts. The approved plan and its budget don't change ([ADR-0020](../adr/0020-let-the-owner-give-a-stopped-task-one-more-attempt.md)).

### 9.5 Keeping PRs current (rebase and update)

Port `previewRebase`, `replay.mjs` and the update path in `publish.mjs`:

- When Frosty publishes a PR, on a `push` to a PR's base branch (or a periodic check: hourly, and once when Frosty starts, because due refreshes are kept only in memory), preview a deterministic replay of the reviewed change onto the new base with `git merge-tree --write-tree` and `git commit-tree` (fixed metadata). Outcomes: `current`, `replayed`, `already_included`, `conflict`, `needs_verification`.
- `replayed`: run acceptance and replay-review on the new commit. On approve, push with `--force-with-lease=<ref>:<exact expected old head>`, dismiss any approval Brian gave the old head, and return the task to CI, then Your review.
- From pipelines version 4, a clean replay whose patch equals the reviewed head's (`same_patch`) skips acceptance and replay-review. Frosty pushes it as above, keeping the verdict and summaries of the review that approved the patch. Its `Frosty acceptance` and `Frosty review` check runs say it is the same patch as the previous head and wasn't checked again, and GitHub CI on the new head decides. A same-patch replay that breaks against the new base therefore fails CI (`ci_failed`) instead of starting a correction round ([ADR-0026](../adr/0026-publish-a-same-patch-replay-without-a-replay-review.md)).
- `conflict` or a replay that needs corrections: a correction round within the remaining budget (for a version 1 conflict, its allowance first); with no attempts left, `needs_scope`.
- A PR that GitHub reports as conflicting with its base (`mergeable: false`) gets no `pull_request` CI. While the task is in `ci`, Frosty records it as `stale_base` ("The PR conflicts with its base branch") so the refresh above replays it, instead of failing it as "No checks reported". Pull requests Frosty didn't create keep today's behaviour ([ADR-0019](../adr/0019-merge-other-pull-requests-after-an-approving-advisory-review.md)).
- `already_included`: close the PR with a comment.
- A refresh that becomes due while every slot is busy holds the next free slot in its repository. Deliveries and advisory reviews count that slot as busy, so a PR that only needs bringing up to date doesn't wait behind queued tasks. A repository holds at most one such slot, for its oldest due refresh. A refresh still inside the 30-second coalescing window after a base push holds nothing yet.
- Updates within the original spec and budget do **not** need a new batch approval; Brian still reviews before merge (owner confirmed; today each replay plan needs its own digest approval).

### 9.6 Other flows

- **Send back to Frosty** (dashboard with a passkey; over MCP only by the one delegate Brian enabled, below): Brian's comments start a correction round within the remaining budget; the PR is updated with a lease and returns to CI.
- **Delegated send-back** ([ADR-0032](../adr/0032-let-one-delegated-office-agent-send-a-frosty-pr-back.md), [guide](../delegation.md)): off by default. `frosty delegate enable` on the host pins one allowed MCP node and writes a high-entropy credential to an owner-only file; only its SHA-256 digest is stored. The MCP tool `send_back(task_id, head_sha, comments)` is accepted only when, on that very request, `WhoIs` gives Brian's login on the pinned, allowed, untagged node *and* the bearer credential matches the active delegation; `frosty delegate disable` revokes it at once. It shares the `internal/correction` rules with the dashboard (exact task, repo and PR, open `frosty/` branch, same candidate and head, not external, comments without credentials) and is stricter: the task must be in `your_review` or `ci_failed`, Brian must not have approved the head on GitHub, comments are at most 8,000 bytes and the live PR must match. The live check and the move run under the PR decision lock that serializes approval and merge, the live read reads the PR, the owner's review history (an approval still in force, even after a later comment, or an unreadable list refuses) and the PR again, and the transition repeats the status, candidate and head checks in its transaction, requires the same delegation to be still active and the same owned repo, PR number, branch and base, drops any carried approval and records a `delegate_audit` row (delegation, task, head, comments digest, outcome code, time) in the same transaction; a unique index lets one round through per task and head. The correction reaches the stages as `delegated_feedback` (pipelines version 5 prompts treat it as untrusted and in scope only), never as `owner_feedback`, and its stored text starts with a notice that an agent wrote it. Audited heads are validated full commit ids or the marker `invalid`; a credential-bearing call from the delegate is audited as a refusal without its text. It uses the same `send_back` replay, so scheduling, the lease, review, acceptance, publication and CI are unchanged and the budget, plan and permissions are untouched. With no attempt left the task stops at `needs_scope` with the correction kept, waits for Brian's grant (§9.4) and the tool says so.
- **Stop / withdraw** (dashboard or MCP): cancel the current Stageflow run; mark withdrawn. If a PR exists, offer to close it.
- **Retry** (dashboard or MCP): re-run a step that failed for infrastructure reasons, within the remaining budget.
- **Give 1 more attempt** (dashboard only, passkey): a task that stopped at `budget_exhausted`, or at `needs_scope` because an update had no correction attempts left, gets one more attempt and goes back to work. Not offered after a reviewer's `needs_scope` verdict ([ADR-0020](../adr/0020-let-the-owner-give-a-stopped-task-one-more-attempt.md)). A task stopped by a failed implementation run also qualifies: the grant retires the failed run and the round starts a new try ([ADR-0022](../adr/0022-keep-host-problems-from-spending-attempts.md)).
- **CI rerun**: Claude or Brian requests; appears in Needs you; on approval the worker re-checks the exact run attempt and head SHA, then reruns failed jobs. Port `githubReruns.mjs`. After a rerun finishes on GitHub, the owner presses Recheck CI to put a `ci_failed` task back into `ci`; the watcher then records the result.
- **Review an existing PR**: `request_pr_review(repo, number, focus)` runs the pr-review pipeline on the PR head (forks included, via `refs/pull/N/head`). Result is advisory, stored and shown; the review itself makes no GitHub writes. Once it has finished with verdict `approve` on the PR's current head, the owner can approve, or approve and merge, that PR from the review page (§11.2, [ADR-0019](../adr/0019-merge-other-pull-requests-after-an-approving-advisory-review.md)). Port `review.mjs`.
- **Outside pull requests and Dependabot vetting** ([ADR-0033](../adr/0033-surface-outside-pull-requests-and-vet-dependabot-updates.md)): each pass of an enabled watch also reads the repository's open PRs from `/pulls` (read-only token, 100 per page, at most 5 pages) into `external_prs`, because the snapshot's `/issues` sample has no author or head. A PR is Frosty's own only when a non-`external` task has it in `pull_requests`. The author is classified from GitHub's author record: login `dependabot[bot]`, type `Bot` and ID 49699333 is Dependabot, any other Bot is other automation, anyone else a contributor; titles and branch names count for nothing. A complete read confirms what it saw; an open row it did not list is closed only after GitHub reports that PR closed (at most 20 such reads per pass); a failed or truncated read keeps every other row, marked stale with the error. For each fresh, open, non-draft, same-repository Dependabot head in a saved target, after a live read confirms number, open state, draft flag, author and head, the collector queues one ordinary private advisory review (fixed static focus; at most 2 per repository per pass; nothing is queued when 5 reviews are queued or running, and the head is retried on a later watch). `dependabot_vets` (repository, number, head) is written in the same transaction as the review row and is never cleared, so a cancelled, failed or earlier manual review of that head, a concurrent poll or a restart cannot queue a second one, and nothing retries. Nothing is approved, merged, commented, labelled or rerun, and no MCP tool or decision endpoint is added.
- **Stage questions**: if a stage asks the operator a question, it appears in Needs you and is answered from the dashboard only, with a passkey; MCP can read it **(my call)**.

## 10. Human-only actions and passkeys

Claude reaches Frosty from Brian's workstation as Brian, so it can call dashboard endpoints too. The rule **(my call)**: the dashboard performs an action without a passkey only if the MCP surface also allows it, or if it can only reduce what runs. Everything else needs a passkey.

- Passkey required: approve a batch; approve a CI rerun; approve a PR; approve and merge (also a PR Frosty did not create, after an approving advisory review of the same head, [ADR-0019](../adr/0019-merge-other-pull-requests-after-an-approving-advisory-review.md)); send back to Frosty (it feeds new instructions into an approved task; the one delegate of ADR-0032 may do it over MCP, without a passkey, under the limits in §9.6); answer a stage question (same reason); raise a delivery limit, or clear an override when clearing raises the effective limit (kind `change_limits`, bound to the exact new values shown); give a stopped task one more attempt ([ADR-0020](../adr/0020-let-the-owner-give-a-stopped-task-one-more-attempt.md)).
- No passkey: deny, stop, withdraw, retry, run a queued task next, pause a watch, un-defer a finding, add a repository or change its attributes or groups (§11.6), lower a delivery limit or clear an override when clearing lowers it (it only reduces what runs; the change is still audited), check a watch now, recheck CI on a `ci_failed` task, request an advisory review of a PR (agents queue the same review over MCP). Requesting a CI rerun needs no passkey either; approving it does.

A passkey prompt does not show what is being approved. The dashboard shows a plain summary of the action next to the prompt, and the challenge is bound to that action. A bug that let an attacker control the dashboard could still mislead Brian into one wrong touch; nothing can act without one.

- Library: `github.com/go-webauthn/webauthn` (v0; pin the version). User verification **required**. Brian can register more than one passkey (phone, security key).
- First passkey registration needs a one-time setup code printed by `frosty serve` on first start **(my call)**.
- Each action gets a fresh challenge bound to `{action, target ids, batch digest or head SHA}`, single use, expiring in 2 minutes. The browser runs `navigator.credentials.get`; the server verifies origin, relying party id, user verification, counter and binding, then acts through the human interface.
- **Approve as bketelsen**: `POST /repos/{o}/{r}/pulls/{n}/reviews` with `event: APPROVE` and `commit_id` = the head shown.
- **Approve and merge**: approve as above; mark ready (GraphQL `markPullRequestReadyForReview`, draft PRs cannot be merged); then Frosty merges at that head itself with `mergePullRequest` and `expectedHeadOid`, never in the same request as marking ready: it waits at least 60 seconds, for every workflow run on that head created after marking ready to finish, and for the required checks to pass on that head. Frosty never uses GitHub's auto-merge, which does not remember the approved head **(decided after the slice 6 security review)**. Approve and merge is offered only when Frosty has already seen CI pass on exactly that head. Merge method follows the repository's settings. If the head moved, nothing merges and the page shows the new head for review. Like GitHub's "require branches to be up to date", Frosty merges only when the PR head already contains the base branch's current tip: it compares the base branch with the head when each poll starts and again immediately before merging. If the head lacks that tip, nothing merges: the task becomes `stale_base` and §9.5 replays the change onto the new base, runs CI and returns it to Your review. If that replay is clean and the same patch, CI passes on the new head and the passkey approval is at most 24 hours old, the approval carries: Frosty approves the new head with the owner's token, marks it ready and starts a merge wait bound to the original approval, with no second press; anything else leaves the task in Your review ([ADR-0024](../adr/0024-carry-a-merge-approval-across-a-same-patch-replay.md)). The carry follows a chain of same-patch replays: when the base moves again before the carry is used, the next same-patch replay keeps it; a replay after CI failed drops it ([ADR-0026](../adr/0026-publish-a-same-patch-replay-without-a-replay-review.md)). A comparison that fails only skips that poll. Frosty's own merges in one repository run one at a time, so the second of two ready PRs sees the tip the first merge made. A PR Frosty did not create runs the same steps; it is tracked in a task row marked `external`, so nothing else Frosty does to its own PRs (replay, send back, labelling) applies, and its squash headline is the PR's title plus ` (#N)` ([ADR-0019](../adr/0019-merge-other-pull-requests-after-an-approving-advisory-review.md)).
- Every decision writes an `approvals` audit row.

Marking ready only after Brian approves means workflows gated on `ready_for_review` or `draft == false` (often the ones with secrets) only run on code Brian has read.

## 11. Dashboard

Mockup: `docs/mockups/dashboard-v2.html`. Server-rendered HTML with Go `html/template` **(my call; templ is fine if the builder prefers)**, Datastar for live updates: each page opens one SSE stream (`datastar.NewSSE`) and the server patches elements as the worker's event feed reports changes. No other front-end framework.

Navigation: **Work**, **Pull requests**, **Memory**, **Repositories**, **Settings** (`/settings`). Header shows the live indicator and who is connected (login and Tailscale device).

Every page ends with a footer reading "Frosty <version>", the value `frosty version` prints. A version of 7 to 40 lowercase hex digits (a commit prefix from the release build) links to that commit on GitHub; any other value, such as `dev`, is plain text.

### 11.1 Work (home, the "needs you first" layout)

- Counters: Need you, Running, Queued, Open PRs, Merged this week.
- **Needs you**: batches awaiting approval, PRs ready for review, CI rerun requests, stage questions, tasks stopped at `needs_scope` / `budget_exhausted` / `ci_failed`. Each with its action button. A task stopped at `needs_scope`, `budget_exhausted` or `publish_refused` with no open PR also offers Withdraw (no passkey); it moves to Recently finished as `withdrawn` and nothing on GitHub changes. With an open PR it leaves Needs you when the PR is closed or merged.
- **Running**: one row per task with the step progress bar (§9.1), attempt and round counts, elapsed time, PR link once published, Details and Stop.
- **Queued**: in the order they will run, with Run next and Withdraw. Run next (no passkey) moves a task ahead of the others without changing its plan ([ADR-0023](../adr/0023-keep-bases-fresh-and-let-the-owner-order-the-queue.md)).
- **Recently finished**: merged, closed, withdrawn and denied tasks, newest first. Each row shows when the task finished and a Why? link to the task page's "Why it stopped" section. There is still no Retry here: Retry is offered only for `error` tasks, which stay in Needs you.
- **Why it stopped** (task page, anchor `#why`): shown for tasks at `needs_scope`, `budget_exhausted`, `error`, `ci_failed`, `publish_refused`, `stale_base`, `merged`, `closed`, `withdrawn` and `denied`. It lists the status, the stop reason (`Task.Error`, or "None recorded"), the last review and, for a new acceptance failure, the failing check's output. The output is the last 4 KiB of the `acceptance` check's stderr and stdout, scrubbed, stored on the `acceptance` step written by the implement path only, and never sent to agents. The page shows it only while that failed `acceptance` step is the task's latest step; any later step hides it. The last review is the newest `review` or `replay_review` step whose outcome has a verdict (never `Task.Feedback` or `Task.Summary`); with none, the section says "No review yet". Step outcomes that are receipts show labelled fields (status, verdict, attempts, short SHA, summary) above the collapsed raw outcome.

### 11.2 Pull requests

- List of Frosty PRs (open first) with CI state, Frosty review verdict, Brian's review state, behind-base indicator. Brian's review state and the behind-base indicator are read live for open PRs only; merged and closed rows show what Frosty stored, with no GitHub request.
- PR page: title, repo, link to GitHub, base and head SHAs, up-to-date indicator; checks on the exact head including the two Frosty check runs; "How Frosty got here" (spec link, attempts used, review rounds, reviewer notes); file list; unified diff (from the PR files or compare API, read token; large diffs truncated with a link to GitHub; syntax highlighting optional).
- Action bar: Send back to Frosty, Approve as bketelsen 🔑, Approve and merge 🔑. States clearly that actions apply only to the head shown. If the head changes while the page is open, it reloads to the new head.
- Also lists advisory reviews of non-Frosty PRs requested through `request_pr_review`.
- **Outside pull requests** (`#outside-prs`, [ADR-0033](../adr/0033-surface-outside-pull-requests-and-vet-dependabot-updates.md)): open PRs in enabled watched repositories that Frosty did not create, contributors first, then other automation, then Dependabot grouped by repository. Each row: repository and PR with a GitHub link, author, draft, head, age, freshness (stale rows say when they were last confirmed and the repository's read error is shown above), checks and review state (shown as unknown: the watch read does not fetch them), and the matching advisory review with its status or verdict, labelled "older head" when it covers another head. The row's Request review button is the existing manual path. A verdict is an opinion; the owner decides on the review page with a passkey (ADR-0019). The Work page adds an Outside PRs counter and, when contributors have open PRs, one Needs you row linking here.
- Advisory review page (`/pr-reviews/{id}`): when the review has finished with verdict `approve` on the PR's current head, the PR is open, in a saved target (from a fork or a branch of the repository alike), and its checks are green, it has the same action bar without Send back: Approve as bketelsen 🔑 and Approve and merge 🔑, for the head shown only. If the PR changes any file under `.github/workflows/`, Approve and merge is not offered and the page says the merge has to happen on GitHub, because neither Frosty App has the `workflows` permission; Approve alone is still offered. A new commit removes the actions until a new review approves the new head. The regular PR page offers no action for such a PR, and the server refuses them there. Agents have no tool for any of this ([ADR-0019](../adr/0019-merge-other-pull-requests-after-an-approving-advisory-review.md), [ADR-0011](../adr/0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)).

### 11.3 Batch approval

Every task's spec (expandable), repo and base SHA, check command, coder and reviewer models, publication target, budget; plan fingerprint; Deny and Approve N tasks 🔑.

### 11.4 Memory

- **Watches**: repo, cadence, last look, attention flags, Pause, and **Check now**, which collects a fresh snapshot through the memory collector's `Refresh` (the function the webhook handler calls). The latest snapshot's items carry actions that reach existing code, with no second implementation: a `pull_request` item for a PR Frosty tracks links to `/prs/{owner}/{repo}/{n}` (the same lookup that page uses, so it never 404s), and any other keeps its GitHub link and offers **Request review** (`delivery.RequestPRReview`, with an optional focus; the page then links to `/pr-reviews/{id}`); a `run` item whose conclusion is `failure` offers **Request rerun** (asks for a reason, posts to `/reruns/request`, which calls `delivery.RequestRerun`; approving the rerun still needs a passkey). PR numbers and run IDs come from each item's `Ref` and are validated first. Check now and Request review appear only with GitHub configured, Request rerun only with passkeys configured too. The buttons are handled by one delegated listener in `static/memory.js`, so they keep working after a live update; results and errors show in a notice at the top of the page.
- **Watch badge**: a watch with a flag shows the flag. A watch with a successful collection, no error and no flag shows "<P> open PRs · <F> failing workflows" (from its latest snapshot) in the "ok" style, with the title "Newest run of each workflow among the last <R> runs on <branch>. Issues are not checked." A watch that never succeeded, or has an error, shows no such badge.
- **Findings**: title, scopes, source link, the PRs that fixed it (linked to GitHub), status; un-defer.
- **Plans**: each initiative shows its scopes, its **summary sentence and "done when" line** above milestone progress, then the next milestone, its acceptance and prerequisites, and the findings that block it. (Owner requirement.)
- Claude writes memory, but the page also offers actions: Pause/Resume on a watch, Un-defer on a finding, Check now, and Request review and Request rerun on snapshot items (above).

### 11.5 Settings

`/settings` gathers Frosty's settings. For each delivery limit (most tasks at once, most per repository, default budget) it shows the effective value, the config default and whether an override is set, with one form to change them. Valid values match `config.Validate`: max tasks at least 1, per repository from 1 to max tasks, budget from 1 to 10. The form can also clear an override so the config default applies again.

Lowering a limit, or clearing an override that lowers it, applies at once without a passkey. Raising a limit, or clearing an override that raises it, goes through the passkey flow of §10 as the kind `change_limits`, bound to the exact new values the owner saw. Every change, with or without a passkey, writes an `approvals` row. Overrides are stored in the settings table; the scheduler reads the limits before each pick, so a change to the task limits applies to the next task picked and never stops a running one. The default budget is different: it is resolved when a draft plan is saved, so it applies to plans drafted after the change, and an already approved plan keeps the budget it was approved with. A change writes all its settings in one transaction and the scheduler reads them in one query, so a pick never sees a half-applied set.

The page links to `/settings/passkeys` and, when a GitHub App is configured, `/settings/github`. The Settings navigation item is current on all three pages.

### 11.6 Repositories

`/repos` is the owner's portfolio ([ADR-0027](../adr/0027-keep-memory-in-a-relational-schema-around-repositories.md)): every registered repository, one row each in name order. A row shows the repository (linked to its page), its purpose, criticality, lifecycle and priority (an unset one shows an "Unset" warning badge), its groups, whether it is a delivery target, the GitHub App whose installation covers it (when GitHub is configured; "No App installed" otherwise) and its watch ("Every N h", "Paused" or "None"). Everything comes from stored rows, with no GitHub calls.

Below the rows, the owner can:
- **add a repository** by typing `owner/name`, with suggestions from the repositories the GitHub Apps can see that aren't registered yet. Adding one that exists changes nothing and opens its page.
- **add or edit a group**: a key (lowercase letters, digits and hyphens), a title and a purpose. Saving an existing key changes its title and purpose.

`/repos/{owner}/{name}` shows one repository:
- the attribute form: purpose (free text, at most 1000 characters), and criticality, lifecycle and priority, each chosen from its lookup table in order;
- a checkbox for each group;
- its delivery settings when it is a target (base branch, acceptance check, coder and reviewer models, budget, merge method, when they were saved; an empty merge method shows "Repository default": Frosty uses the first of squash, merge and rebase that the repository allows), or a note that agents add a target with `save_target`;
- its App and watch.

Adding a repository and changing its attributes or groups, and saving a group, need no passkey, like lowering a limit (§10, §11.5): they change nothing that runs or ships. Each writes an `events` row. A value outside the lookup tables, a malformed name or an unknown group is refused with a 400 and changes nothing. Agents register repositories as a side effect of saving a target, watch, finding, draft or group membership, and read attributes, groups and the memories that apply with `get_repository`. They list groups with `list_groups` and manage them with `save_group` and `set_group_members` ([ADR-0028](../adr/0028-let-agents-manage-repository-groups.md)), but can't set a repository's attributes.

## 12. MCP surface

One server at `https://frosty.<tailnet>.ts.net/mcp` (Streamable HTTP, official Go SDK, `NewStreamableHTTPHandler`). Configured in Claude Code, for example `claude mcp add --transport http frosty https://frosty.<tailnet>.ts.net/mcp`.

Server instructions and prompts carry what used to be the Frosty agent's instructions: how to write a spec (scope, acceptance check), plan by outcome (initiatives need a summary and done-when), defer a finding with reason and revisit condition, triage watches, weekly planning. Port the substance from `tests/fixtures/agents/frosty.agent.yaml` and the Frosty agent files in the Stageflow repo.

Prompts: `write-draft` teaches how to write a draft's title (Conventional Commits, 72 characters at most) and spec (kept inside the target repository, parity by named mechanism, a check that understands the file type, no `.github/workflows/` edits); `plan-week` teaches weekly planning and shares its text with the Recommendations part of the server instructions. The instructions point at `write-draft` for spec writing.

Tools (indicative names):

- Read: `bridge_usage` (no arguments; the last 24 hours of Host usage estimates saved on Frosty step receipts, see [stageflow-integration](../specs/stageflow-integration.md)), `status`, `bridge_queue` (one bounded JSON object: effective limits, occupied and free scheduler slots overall and per repository, nonterminal owned task counts and live advisory review counts by status; read-only, it is an observation and not authority to schedule; slots are Frosty's admission budget, not Stageflow Host availability; occupancy uses the admission rule in `internal/store` `occupiedSlots`, including external occupants and reserved refreshes, so it can exceed the limit; without a scheduler it returns `scheduler_configured:false` and no capacity; it fails rather than truncate), `list_work`, `get_work`, `list_prs`, `get_pr` (with paged diff), `search_memory`, `get_memory`, `get_repository` (attributes and groups, §11.6, and the memories that apply, each with its routes: the org, a group or the repository), `list_groups`, and GitHub evidence ported from `githubTools.mjs`: workflow runs, jobs, job logs (paged, secret-redacted), issue, discussion, PR files, file at revision, reviews, compare.
- Write (propose or record): `save_draft`, `delete_draft`, `submit_batch` (returns the batch id, preview and dashboard link), `withdraw`, `retry`, `prioritize`, `request_pr_review`, `request_rerun`, `save_finding` (scoped like a memory; `repo` is shorthand for one repository scope), `set_finding_scopes`, `defer_finding`, `resolve_finding` (with `fixed_by`, a list of `owner/repo#N`), `save_initiative` (summary and done_when required; optional `scopes` and `blocked_by`, a list of finding keys), `save_milestone` (`prerequisites` is a list of milestone keys), `save_memory`, `supersede_memory`, `retire_memory`, `promote_memory`, `set_memory_scopes`, `save_group`, `set_group_members`, `save_watch`, `pause_watch`, `save_target` (only repositories where the App is installed can be targets).
- Delegated: `send_back` (task id, full head SHA, comments), only for the one connection Brian enabled with `frosty delegate enable`; every other caller is refused. It returns `queued` or `waiting_for_owner` and the task link.
- Never exposed: approving or denying anything, merging, answering stage questions, changing settings or the model map. Sending back is exposed only through `send_back` above.

Every result that contains GitHub-sourced text (issues, comments, reviews, PR bodies, diffs, logs) wraps it in `<untrusted_external_text source="…">` with XML escaping, as Frosty does today, and logs pass through secret-pattern redaction (port from `githubTools.mjs`).

## 13. Memory collection

- The worker runs the collector inside the service: per-watch cadence (default hourly) plus webhook-triggered refreshes for installed repositories. Port `github.mjs` and `watch.mjs` to Go and to App tokens.
- **What counts as failing.** Among the last 10 workflow runs on the default branch, only the newest completed run of each workflow counts, and it counts as failing when its conclusion is `failure`, `startup_failure` or `timed_out`. `cancelled`, `skipped`, `neutral`, `success` and any other conclusion do not. The flag reads "Failing workflows: N". Issues are not checked for failures.
- **Archived.** A snapshot of an archived repository raises the flag "Archived", whatever the watch's thresholds.
- Public repositories where the App is not installed can be watched read-only. Whether an installation token can read them is unconfirmed (§18); otherwise use unauthenticated requests with their lower rate limit.
- **No issue screening in v1 (owner decision).** The AI is Claude or Codex, with its own prompt-injection safeguards; those lower the risk but do not remove it. What makes dropping screening acceptable is structural: nothing the AI can call approves, merges or pushes, and every batch shows its full specs before Brian approves. The remaining risk is that a misled session tries to send memory elsewhere through its other tools; that is the same risk as any untrusted page the AI reads, and the AI client's own checks cover it.

## 14. What to port, drop or replace from `examples/frosty`

Source: the Stageflow fork at `origin/main` (`80af6767`), about 2,900 lines of Node plus `tests/examples.frosty.test.ts` (2,100 lines).

| File | Fate |
|---|---|
| `delivery.mjs` | Port: plans, digests, pipelines, launch and resume, reviewed rounds, replay plans |
| `publish.mjs` | Port: evidence verification, candidate import, publish, preview rebase, update with lease, approval checks |
| `replay.mjs` | Port |
| `ci.mjs` | Port: required checks, registration wait, timeout |
| `dispatch.mjs`, `operator.mjs` | Replace with the worker's queue and state machine |
| `review.mjs` | Port (existing-PR reviews) |
| `githubReruns.mjs` | Port |
| `evidence.mjs` | Port only the review's `pr-summary.md`; drop screenshot capture and upload (owner decision) |
| `githubTools.mjs` | Port as MCP read tools |
| `github.mjs`, `watch.mjs` | Port (collector, watches) |
| `issues.mjs` | Drop (screening); keep only issue caching if the collector needs it |
| `portfolio.mjs` | Drop (no import in v1) |
| `share.mjs`, `application.mjs`, `daily.mjs`, `githubMcp.mjs`, `isMain.mjs`, `*.function.yaml`, `overview.oui` | Drop |
| `frosty-pr-review.pipeline.yaml` | Port into the embedded pipelines |
| `frosty*.agent.yaml` | Drop; substance moves to MCP instructions and prompts |

Invariants to keep from the Node implementation and its reviews:

- Approval digests over canonical JSON; any change invalidates.
- The reviewed commit is the published commit.
- Force pushes use an exact lease on the expected old head.
- GitHub's PR `base.sha` does not follow the base branch; fetch the base branch to know its tip.
- `gh pr checks --json`-style data returns success even while checks are pending; Frosty reads check runs and statuses for the exact SHA instead of trusting an exit code.
- CI state must be read for the exact head SHA; never trust a check rollup that may describe an older head.
- Main-module and path handling must not silently no-op (an earlier bug: a symlinked path made the publisher exit 0 without doing anything). In Go, prefer explicit subcommands and fail loudly.

## 15. Testing

- Unit: digests and canonical JSON, the task state machine, budget accounting, replay outcomes (with temporary git repositories), webhook signature checks, passkey challenge binding, token narrowing requests, untrusted-text wrapping and redaction.
- GitHub: an `httptest` fake covering the REST and GraphQL calls used, with fixtures from real responses.
- Stageflow: integration tests need a Stageflow Host whose model is scripted. Stageflow's own tests use a scripted fake agent that is not exposed outside its repository (§18).
- End-to-end smoke on the homelab against a sandbox repository with the App installed.

## 16. Deployment

- `CGO_ENABLED=0 go build` produces one binary. CI publishes each push to `main` as the rolling `dev` prerelease with a build-provenance attestation, and `frosty-update.timer` on the Stageflow VM installs it after verifying that attestation ([ADR-0017](../adr/0017-deploy-main-from-a-verified-rolling-dev-release.md)).
- On the Stageflow VM: `frosty-serve.service` and `frosty-webhook.service`, each under its own system user (the stage account stays separate). Secrets delivered with systemd `LoadCredential` **(my call)**.
- On the Caddy VM: `frosty-caddy-ips.service` and `.timer` (daily), plus the Caddy site block that proxies the webhook route to `frosty-hooks` over the tailnet.
- Config file (for example `/etc/frosty/frosty.toml`): owner login, allowed MCP nodes, Caddy node for the webhook, tsnet hostnames and state dirs, per-App id and installation ids, Stageflow MCP URL and project root, stage account name, the free space a run needs (`stageflow.min_free_gb`, default 5), model map, `max_tasks` and `max_tasks_per_repo`, budgets, the CI timeout and its per-repository draft overrides, Caddy snippet path (on the Caddy VM). None of it is committed.
- Secrets, per App: private key, client secret, webhook secret (webhook secrets also go to the webhook unit). Shared: Stageflow token, Tailscale auth key for first start.
- Document: creating the App (permissions and events in §7.4, callback URL, webhook URL), the Caddy site block, the Tailscale ACL, the sudoers rule for `frosty stagehelper`, backups.

## 17. Behaviour changes from today's Frosty

- PRs stay drafts until Brian approves; approving marks them ready (today Frosty marks them ready after CI).
- No `workflows` permission: Frosty cannot change workflow files.
- No fork mode; only repositories with the App installed receive PRs.
- No issue screening, research agent, Partner agent, artifacts or daily view.
- No screenshot upload step. Screenshots a task needs are committed to the repository and reviewed in the diff.
- PR updates after a rebase do not need a separate approval.
- Approvals happen in Frosty's dashboard with a passkey, not Stageflow's Inbox.
- The database starts empty.

## 18. Left to the builder, and things to verify first

Verify before building on them:

1. A push from an App installation token without `workflows` permission is refused when it touches `.github/workflows`.
2. Whether an installation token can read public repositories where the App is not installed.
3. Which permission reading required status checks needs (branch protection details may need Administration read; the rulesets endpoint may not).
4. Whether the App can dismiss a stale review with `pull_requests: write`.
5. go-webauthn's constant for "user verification required" and its behaviour.
6. How to run a Stageflow Host with a scripted model in CI. If none exists, a small change on the pinned engine branch to expose one is acceptable (Brian maintains the fork).

Left to the builder: schema details, the message format on the webhook-to-serve socket, template structure, diff rendering and highlighting, MCP tool names and schemas within §12, retry and backoff policy, log format, config format, Caddy snippet format.

Suggested slice order: (1) binary skeleton, config, SQLite, `frosty serve` on tsnet with WhoIs and a live Datastar page; (2) GitHub App auth, the webhook process and Caddy snippet; (3) memory and the MCP read and write tools; (4) Stageflow client, embedded pipelines and the delivery steps up to review; (5) publish, check runs and CI; (6) passkeys, Needs you, approve and merge; (7) rebase and update, send back, reruns, existing-PR reviews; (8) deployment docs.

## 19. Calls the designer made (owner to check)

- Agent and human interfaces as separate Go types in separate packages inside `frosty serve`.
- MCP accepted only from named tailnet devices; the webhook process accepts only the Caddy VM's node.
- Daily refresh of GitHub's webhook IP ranges into Caddy, by a timer on the Caddy VM.
- Two private Apps (one per account) rather than one public, unlisted App.
- Stage questions answered only from the dashboard.
- First passkey registration via a one-time setup code.
- `html/template` for the dashboard; systemd `LoadCredential` for secrets.
- A generic `notes` table replaces the portfolio knowledge tables. (Since replaced by typed memories: [ADR-0027](../adr/0027-keep-memory-in-a-relational-schema-around-repositories.md).)
- The pinned Stageflow engine branch (from `5883b0c3` plus four cherry-picks), passed on from a side review; the designer added `a9997751` to the three runtime fixes.
- Tagged tailnet nodes are refused; send back and stage answers need a passkey, except the delegated `send_back` of ADR-0032 (a per-request credential plus the pinned node).

## 20. Questions from the builder check (all answered)

1. **Answered.** Frosty opens PRs on both `frostyard` and `bketelsen` repositories (§7.4). Every target repository is public or on a paid plan, so draft PRs, branch protection and rulesets are available. If opening a draft PR ever fails for plan reasons, the task stops in Needs you with that error rather than falling back to a non-draft PR.
2. **Answered.** Frosty and the Stageflow Host share the existing Stageflow VM; Caddy is on a separate VM on the tailnet (§5, §7.2). Whether the Host on that VM is running the pinned engine branch is checked at the start of slice 4; if not, standing it up from the pinned branch is that slice's first step. That VM must be a tagged node (§7.2); if it is currently logged in as Brian, re-tagging it is a setup step.
3. **Answered.** Two processes: `frosty serve` and `frosty webhook` (§7.1).
4. **Answered.** Both approval-scope changes confirmed (§9.2, §9.5).
