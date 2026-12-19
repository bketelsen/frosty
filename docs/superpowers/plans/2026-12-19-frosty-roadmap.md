# Frosty build roadmap

**Spec:** `docs/superpowers/specs/2026-12-19-frosty-design.md` (approved 2026-12-19). Every slice plan argues from it; read both.

The design is too large for one plan, so it is built in eight slices. Each slice gets its own detailed plan in this folder, written just before it starts, and lands as one or more PRs that pass CI before merging. Slice 1 fixes the package layout and the interfaces every later slice builds on.

## Package layout (fixed by slice 1; later slices add packages, never move these)

| Package | Owns | Slice |
|---|---|---|
| `cmd/frosty` | subcommand dispatch: `serve`, `webhook`, `caddy-ips`, `stagehelper`, `app-setup`, `backup`, `version` | 1 (adds as slices need) |
| `internal/config` | TOML config, defaults, validation, secret files | 1 |
| `internal/store` | SQLite, embedded migrations, all reads and writes, change notifications | 1 (each slice adds its own migration file and query file) |
| `internal/events` | coalescing change broadcaster | 1 |
| `internal/tsauth` | Tailscale identity and the three access rules (owner, MCP node, webhook node) | 1 |
| `internal/web` | dashboard pages, Datastar live streams, static assets | 1, then 3, 6 |
| `internal/github` | App JWT, installation and user tokens, REST and GraphQL client | 2 |
| `internal/webhook` | receiver process, signature check, socket forwarding, serve-side listener | 2 |
| `internal/caddyips` | GitHub hook IP ranges to a Caddy snippet | 2 |
| `internal/memory` | collector, watches, snapshots | 3 |
| `internal/agentapi` | the agent interface (no human-only methods) | 3 |
| `internal/mcpserver` | MCP tools over `agentapi` only | 3 |
| `internal/stageflow` | MCP client to the Stageflow Host | 4 |
| `internal/pipelines` | embedded pipeline YAML and digests | 4 |
| `internal/gitops` | mirrors, checkouts via the stage helper, replay | 4, 7 |
| `internal/delivery` | queue, scheduler, task state machine, steps | 4 |
| `internal/publish` | evidence checks, push, draft PR, check runs | 5 |
| `internal/ci` | required checks on the exact head | 5 |
| `internal/passkey` | WebAuthn registration and action-bound assertions | 6 |
| `internal/humanapi` | the human interface (passkey-gated) | 6 |

`internal/agentapi` and `internal/humanapi` must never import each other, and `internal/mcpserver` must never import `internal/humanapi`. Slice 3 adds a test that fails if it does.

## Slices

| # | Slice | Delivers | Depends on | Who |
|---|---|---|---|---|
| 1 | Foundation | `frosty serve` on tsnet with owner-only access, SQLite with migrations, a live Work page over Datastar, CI | none | Codex implements, Claude reviews |
| 2 | GitHub Apps and webhooks | two-App config, token minting with narrowing, user-token link flow, `frosty webhook` on its own tsnet node, `frosty caddy-ips`, `frosty app-setup` (manifest flow) | 1 | Codex |
| 3 | Memory and MCP | memory tables, collector and watches, the agent interface, the MCP server with read and write tools, Memory page | 1 (GitHub reads use slice 2's client; stub until it lands) | Codex |
| 4 | Delivery up to review | Stageflow client, embedded pipelines, plans and batch digests, queue with `max_tasks` / `max_tasks_per_repo`, implement, acceptance and review steps, progress on the Work page | 1, 3 | Claude leads, Codex on pieces |
| 5 | Publish and CI | evidence verification, push of the reviewed commit, draft PR, check runs, CI wait on the exact head | 2, 4 | Codex |
| 6 | Human actions | passkeys, Needs you, batch approval page, PR page with diff, approve and merge as `bketelsen` | 2, 5 | Claude leads |
| 7 | Keeping work current | rebase and update with a lease, send back, CI reruns, existing-PR reviews, stage questions | 5, 6 | Codex |
| 8 | Deployment | systemd units, Caddy block, Tailscale ACL, sudoers rule, backups, setup guide | all | Claude |

Slices 2 and 3 run in parallel after slice 1 merges. Slice 4's Stageflow preparation (below) runs in parallel with 2 and 3.

## Work outside the frosty repository

- **Pinned Stageflow engine branch** (spec §7.3): in the Stageflow fork, branch from `5883b0c3`, cherry-pick `b50621bd`, `e3e9b982`, `63b083d0`, `a9997751`, build an image. Start during slices 2 and 3.
- **Scripted model for integration tests** (spec §18 item 6): find or add a way to run a Stageflow Host whose model is scripted. Same window.

## Steps only Brian can take (requested when the slice that needs them is ready)

1. A Tailscale auth key tagged `tag:frosty` for `frosty serve` and one tagged for `frosty-hooks`; tag the Stageflow VM and the Caddy VM (slice 1 deploy, slice 2).
2. Create the two private GitHub Apps through `frosty app-setup` (one click each in the browser) and install them on the chosen repositories (slice 2).
3. Add the webhook site block on the Caddy VM (slice 2 or 8).
4. Register the first passkey with the setup code (slice 6).

## Verification items from spec §18, by slice

- Slice 2, once an App exists: (1) push touching `.github/workflows` without the `workflows` permission is refused; (2) installation token reading public repositories without the App; (4) dismissing a stale review with `pull_requests: write`.
- Slice 5: (3) the permission needed to read required checks.
- Slice 6: (5) go-webauthn's user-verification setting.
- Slice 4: (6) scripted Stageflow model.
