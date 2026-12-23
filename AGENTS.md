# Frosty

Frosty is a dashboard and MCP server for one owner who hands coding work to AI
agents: agents draft tasks and record memory over MCP, Stageflow runs each task
through implementation, an acceptance check and an independent review, and the
owner approves, merges or sends back the resulting pull requests from the
dashboard. Start at [docs/README.md](docs/README.md); the design is
[docs/design/frosty.md](docs/design/frosty.md).

This file (`AGENTS.md`) is the CANONICAL agent instructions — `CLAUDE.md`,
`GEMINI.md`, `.cursorrules`, and `.github/copilot-instructions.md` are symlinks
to it, and `.claude/skills` symlinks to `.agents/skills/`
([ADR-0002](docs/adr/0002-agent-portable-instruction-surface.md)). Edit only
the canonical paths; keep content tool-agnostic.

## Skills (follow these for common tasks)

Step-by-step procedures live in [.agents/skills/](.agents/skills/); follow
them rather than improvising, whichever agent you are:

- *(none yet — add the first one when a procedure repeats; start from
  `.agents/skills/SKILL.template.md`)*

## Code conventions (live — the code exists)

- **Layout.** `cmd/frosty/` holds the subcommands of the single binary
  (`serve`, `webhook`, `stagehelper`, `app-setup`, `backup`, `caddy-ips`);
  `internal/` holds everything else, one package per concern. There is no
  public Go API.
- **Storage only through `internal/store`.** `store.Open(ctx, path)` opens the
  one SQLite database and applies the embedded migrations in
  `internal/store/migrations/` in order. A schema change is a new numbered
  migration; never edit a released one. Transactions defer
  `rollback(tx, &err)`.
- **Who is acting.** Dashboard and MCP handlers read the caller from
  `tsauth.FromContext`; never trust a header or a form field for identity
  ([ADR-0006](docs/adr/0006-authenticate-with-tailscale-identity-on-tagged-nodes.md)).
  Every owner action that changes what runs or ships goes through
  `internal/humanapi` and needs a passkey assertion bound to what the owner
  saw ([ADR-0007](docs/adr/0007-require-a-passkey-for-every-owner-action.md)).
- **Agents never decide.** `internal/mcpserver` and `internal/agentapi` expose
  drafting, memory and read-only GitHub. Never add an MCP tool that approves,
  merges, answers a stage question or changes settings
  ([ADR-0011](docs/adr/0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)).
  The one exception is `send_back`, for the single connection the owner
  enabled with `frosty delegate enable`: it proves the pinned node and a
  per-request credential, shares `internal/correction` with the dashboard,
  and never approves or merges
  ([ADR-0032](docs/adr/0032-let-one-delegated-office-agent-send-a-frosty-pr-back.md),
  [docs/delegation.md](docs/delegation.md)). `internal/mcpserver`,
  `internal/agentapi` and `internal/correction` never import `web`,
  `humanapi` or `passkey`; never put a credential, token or comment text in a
  log, an audit row or a tool result.
- **Fingerprints.** Approved plans and batches are hashed with
  `digest.Of` over `digest.Canonical` JSON. A field added to `proof.Plan` uses
  `omitempty` so existing fingerprints stay valid.
- **Untrusted text.** Pass text that comes from agents, GitHub or Stageflow
  through `redact.Scrub` before you log, store or show it, as
  `internal/delivery/runner.go` does.
- **GitHub.** Only `internal/github` talks to the GitHub API. Reads use
  read-only installation tokens; approvals and merges use the owner's linked
  user token ([ADR-0008](docs/adr/0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md)).
  A merge sends `expectedHeadOid`.
- **Stageflow.** Only `internal/stageflow` talks to the Stageflow Host, and
  only `internal/pipelines` renders pipelines. Never give a stage a GitHub
  credential
  ([ADR-0005](docs/adr/0005-drive-stageflow-as-a-black-box-delivery-engine.md)).
- **Dashboard.** Pages are `html/template` files in `internal/web/templates/`,
  embedded with `//go:embed`; live updates use Datastar over server-sent
  events. No JavaScript build step.
- **Errors.** Error strings start lowercase and have no final period
  (golangci-lint ST1005); wrap with `fmt.Errorf("context: %w", err)`.
- **Tests use fakes, never the network.** `internal/testutil/prtest` is the
  fake GitHub for pull request flows, `internal/stageflow/fakehost` the fake
  Stageflow Host, and `internal/testutil/softauth` the software passkey. A fix
  for a real-GitHub or real-Stageflow behaviour also changes the fake so it
  behaves the same way.
- Run `make verify` before you call any change done. CI job `verify` runs
  `make ci`, which also checks the corrections records against the PR base: no
  record removed or renamed, only an empty `promoted_to` filled, and the old
  corrections file does not come back. Run `make ci BASE=origin/main` for the
  same check locally.
- A doc that says what a gate refuses names the command, the condition it
  runs under (for example `make ci BASE=<ref>`, not `make ci`) and each change
  the gate allows (for example a filled empty `promoted_to`), as the
  `Makefile`, the workflow and the gate's code define them.
- `mise.toml` and `mise.lock` pin every tool the gate runs (ADR-0043 in core);
  Go comes from `go.mod`. Run `mise install` to get those versions. Change a
  pin only with `mise lock`, in a commit of its own.
- Pull request titles and commit subjects use Conventional Commits
  (`feat:`, `fix:`, `docs:`, `chore:` …).
- Changelog fragments are an opt-in add-on: see
  [addons/changelog/README.md](addons/changelog/README.md). Once installed,
  `changelog.d/README.md` holds its rules.

**Test reliability.** No sleeps for timing (wait on a condition or inject a
clock). No network and no wall clock in unit tests (inject them). A flaky test
gets an issue, then a fix or a quarantine (skip with the issue link) in the
same PR. Never retry a job or a test until it is green.

**Blocker to guard.** When a review (agent cross-review, owner review, or a
human) finds a blocking point, the PR that fixes it also adds a guard: a
targeted test that fails without the fix (preferred), or an `AGENTS.md` rule
when no test can catch it. The same PR adds 1 record file under
`.memory/corrections/` (name `<date>-pr-<N>-<words>.json`; `evidence`: the PR
and the review; `promoted_to`: the test or the rule). See `.memory/README.md`.
Frosty's own review rounds and conflict corrections are not reviews here
(ADR-0021): they add no corrections record, and a reviewer never asks for
one. An owner send-back is an owner review.

**Risk paths.** `.github/risk-paths.json` gives each glob a level, from `L1`
(read every line) to `L4` (title and CI); `L1` and `L2` also add `risk:high`,
which means the high risk tier. Add a path when you add a file of that kind
(signing, auth, publish, secrets, destructive operations, CI), with a `why`
that names its category. The gate requires schema version 2.

**Vendored files.** `scripts/lib/risk-paths.mjs`,
`scripts/lib/check-readme.mjs` and `scripts/check-corrections.mjs` are copies
from frostyard/core; never edit them by hand (`make verify` checks their hashes).
The template gate runs the README checker unchanged for root `README.md`
([core README spec](https://github.com/frostyard/core/blob/main/docs/specs/readme.md),
baseline B17, rules R1 to R12).

## Repository boundary

- This repository is public. It holds no secrets and nothing specific to one
  deployment: no hostnames, tailnet names, IP addresses or App IDs. Examples
  use placeholders (`example-org`, `<tailnet>`, `hooks.example.com`). A
  deployment's configuration and credentials live on its machines.
- Stageflow itself is a separate project; Frosty only drives a pinned build of
  it. Changes to Stageflow belong there.
- An org-wide rule is decided in frostyard/core (an ADR listed in
  `docs/org-adrs.md`); this repository only follows it. Change the 3 vendored
  core files only by copying them again from core (see **Vendored files**).

## Releases and dependencies

- Tag format: one rolling prerelease under the literal tag `dev`; no version
  tags.
- How a release starts: a merge to `main`. CI's `release` job publishes the
  `dev` prerelease after `verify` passes on that commit, and
  `frosty-update.timer` installs it on the server after verifying its build
  provenance ([ADR-0017](docs/adr/0017-deploy-main-from-a-verified-rolling-dev-release.md),
  [docs/deploy.md](docs/deploy.md)).
- Who tags: CI only. Agents never tag, push tags or create a release.
- Version rule: the binary reports the commit it was built from
  (`-X main.version=<SHA prefix>`).
- Internal dependencies (Dependabot bumps the action SHAs and Go modules
  monthly; change a `mise.toml` or `mise.lock` pin with `mise lock`):
  - A pinned Stageflow engine build, named in
    [docs/specs/stageflow-integration.md](docs/specs/stageflow-integration.md).
  - frostyard/core's reusable workflow `pr-triage.yml`, pinned in
    [`risk-paths.yml`](.github/workflows/risk-paths.yml).
  - The 3 vendored core files (see **Vendored files**), each pinned by core
    commit and sha256 in `checkVendored()` of
    [`scripts/check-template.mjs`](scripts/check-template.mjs).

## Documentation rules

`make verify` checks only 2 of these: each doc is in the `docs/README.md`
index (and its links resolve), and each ADR that a design doc links links that
design doc back. Check the rest yourself.

Docs live in `docs/` in four categories. **Every new doc starts from its
category's `TEMPLATE.md`** and follows its structure:

- `docs/adr/` — why we decided. Immutable once Accepted; reversals are new
  ADRs that mark the old one Superseded. This includes ADRs 0001 to 0003 that
  come with the template: their `YYYY-MM-DD` date is a placeholder, not a
  draft status. A new org-wide rule goes in a core ADR listed in
  `docs/org-adrs.md`; a new project rule goes in a new ADR.
- `docs/design/` — how it fits together. Living; updated in place to match
  reality. The [product vision](docs/design/vision.md) is the starting document
  for intended users, outcomes and scope. For product discovery, read the
  approved vision and cite the user benefit of a proposed change.
- `docs/specs/` — exact contracts. Change only alongside implementing code.
- `docs/plans/` — order of work. Phases with "Done when" outcomes.

### Cross-linking is mandatory

A doc without its required links is incomplete — do not finish a docs change
until they exist, in both directions:

- **ADR** → links every design doc/spec it shapes, and prior ADRs it builds on.
- **Design doc** → links the ADR(s) providing its rationale, the spec(s)
  pinning its contracts, and the roadmap phase that builds it.
- **Spec** → links its motivating ADR(s) and the design doc showing where it
  fits.
- **Plan** → every phase links the design docs/specs it implements; resolved
  open questions become ADRs.

When you touch a doc, verify its links still hold (targets exist, section
anchors valid) and add the back-links on the targets. Use relative paths.

### Housekeeping

- New doc ⇒ add a line to the index in [docs/README.md](docs/README.md).
- New significant decision ⇒ new ADR *first*, then update the affected design
  docs/specs in the same change.
- Convert relative dates ("next weekend") to absolute dates in all docs.
