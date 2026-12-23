# Documentation

Docs are split by the question they answer:

| Directory | Question | Contents |
| --- | --- | --- |
| [adr/](adr/) | **Why** did we choose this? | Architecture Decision Records — immutable once accepted; superseded, never edited |
| [design/](design/) | **How** does it fit together? | Living documents describing the current architecture |
| [specs/](specs/) | **What exactly** is the contract? | Precise, testable interface definitions |
| [plans/](plans/) | **When/in what order** do we build? | Roadmaps and phase plans; updated as work lands |

## Index

### Decisions (ADRs)

- [0001 — Record architecture decisions](adr/0001-record-architecture-decisions.md)
- [0002 — Agent-portable instruction surface](adr/0002-agent-portable-instruction-surface.md)
- [0003 — Verify gate, risk paths and corrections](adr/0003-verify-gate-risk-paths-and-corrections.md)
- [0004 — Run Frosty as one Go binary with two processes](adr/0004-run-frosty-as-one-go-binary-with-two-processes.md)
- [0005 — Drive Stageflow as a black-box delivery engine](adr/0005-drive-stageflow-as-a-black-box-delivery-engine.md)
- [0006 — Authenticate with Tailscale identity on tagged nodes](adr/0006-authenticate-with-tailscale-identity-on-tagged-nodes.md)
- [0007 — Require a passkey for every owner action](adr/0007-require-a-passkey-for-every-owner-action.md)
- [0008 — Use one GitHub App per account and the owner's token to approve](adr/0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md)
- [0009 — Store state in one SQLite database](adr/0009-store-state-in-one-sqlite-database.md)
- [0010 — Render the dashboard on the server with Datastar](adr/0010-render-the-dashboard-on-the-server-with-datastar.md)
- [0011 — Give agents drafting, memory and read-only GitHub access over MCP](adr/0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)
- [0012 — Merge only after a head-bound approval and green checks](adr/0012-merge-only-after-a-head-bound-approval-and-green-checks.md)
- [0013 — Receive webhooks on a separate node behind Caddy](adr/0013-receive-webhooks-on-a-separate-node-behind-caddy.md)
- [0014 — Title commits and pull requests with the approved Conventional Commits header](adr/0014-title-commits-and-pull-requests-with-the-approved-conventional-commits-header.md)
- [0015 — Keep pull requests current by replaying the reviewed change](adr/0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md)
- [0016 — Label pull requests ready-for-human when every gate has passed](adr/0016-label-pull-requests-ready-for-human-when-every-gate-has-passed.md)
- [0017 — Deploy main from a verified rolling dev release](adr/0017-deploy-main-from-a-verified-rolling-dev-release.md)
- [0018 — Leave workflow changes to people](adr/0018-leave-workflow-changes-to-people.md)
- [0019 — Merge other pull requests after an approving advisory review](adr/0019-merge-other-pull-requests-after-an-approving-advisory-review.md)
- [0020 — Let the owner give a stopped task one more attempt](adr/0020-let-the-owner-give-a-stopped-task-one-more-attempt.md)
- [0021 — Make reviews converge and scope replay reviews to the replay](adr/0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)
- [0022 — Keep host problems from spending attempts](adr/0022-keep-host-problems-from-spending-attempts.md)
- [0023 — Keep bases fresh and let the owner order the queue](adr/0023-keep-bases-fresh-and-let-the-owner-order-the-queue.md)
- [0024 — Carry a merge approval across a same-patch replay](adr/0024-carry-a-merge-approval-across-a-same-patch-replay.md)
- [0025 — Bound each implement and review attempt](adr/0025-bound-each-implement-and-review-attempt.md)
- [0026 — Publish a same-patch replay without a replay review, and carry an approval along its replay chain](adr/0026-publish-a-same-patch-replay-without-a-replay-review.md)
- [0027 — Keep memory in a relational schema around repositories](adr/0027-keep-memory-in-a-relational-schema-around-repositories.md)
- [0028 — Let agents manage repository groups](adr/0028-let-agents-manage-repository-groups.md)
- [0029 — Count reported snosi pull request workflows](adr/0029-count-reported-snosi-pull-request-workflows.md)
- [0030 — Set the draft CI wait per repository](adr/0030-set-the-draft-ci-wait-per-repository.md)
- [0031 — Withdraw stale ready-for-human labels](adr/0031-withdraw-stale-ready-for-human-labels.md)
- [0032 — Let one delegated Office agent send a Frosty PR back](adr/0032-let-one-delegated-office-agent-send-a-frosty-pr-back.md)
- [0033 — Surface outside pull requests and vet Dependabot updates](adr/0033-surface-outside-pull-requests-and-vet-dependabot-updates.md)

### Org-wide decisions

- [Org-wide decisions (frostyard/core ADRs)](org-adrs.md)

### Guides

- [Deploy Frosty](deploy.md) — the Stageflow machine, the Caddy machine, the GitHub Apps, first start and backups
- [Delegate send-back to one Office agent](delegation.md) — one-time setup, revocation and smoke check for the `send_back` MCP tool
- [Verify a deployment](verification.md) — the checks that need a real tailnet, GitHub and Stageflow Host, with results
- [Develop Frosty](develop.md) — tools, the gate, building and running locally
- [After you create a repository from this template](new-repository.md) — GitHub settings

### Design

- [Product vision](design/vision.md) — intended users, experience and scope
- [Frosty](design/frosty.md) — the approved design: components, data, delivery, GitHub and security
- [Agent-ready repository](design/agent-ready-repository.md) — how this repository is set up for agents

### Specs

- [Stageflow integration](specs/stageflow-integration.md) — the Stageflow Host contract Frosty relies on

### Plans

- [Frosty build roadmap](plans/roadmap.md)
- [Frosty slice 1: foundation — implementation plan](plans/01-foundation.md)
- [Frosty slice 2: GitHub Apps and webhooks — implementation plan](plans/02-github.md)
- [Frosty slice 3: memory and MCP — implementation plan](plans/03-memory-mcp.md)
- [Frosty slice 4: delivery up to review — implementation plan](plans/04-delivery.md)
- [Frosty slice 5: publish and CI — implementation plan](plans/05-publish-ci.md)
- [Frosty slice 6: human actions — implementation plan](plans/06-human-actions.md)
- [Frosty slice 7: keeping work current — implementation plan](plans/07-keeping-current.md)

## Conventions

- **New docs start from their category's `TEMPLATE.md`** (in each directory).
- New decision → new ADR with the next number; if it reverses an old one, mark
  the old one `Superseded by NNNN` rather than editing it.
- Design docs are updated in place to always reflect reality.
- Specs change only alongside the code that implements them.
- Cross-links between categories are mandatory in both directions — see the
  documentation rules in [AGENTS.md](../AGENTS.md) (CLAUDE.md/GEMINI.md are
  symlinks to it, ADR-0002).
- Adding a doc means adding it to the index above.
