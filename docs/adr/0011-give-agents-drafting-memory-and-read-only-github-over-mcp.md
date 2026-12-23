# 0011 — Give agents drafting, memory and read-only GitHub access over MCP

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

Agents need to prepare work and inspect results from one endpoint. They
read text from repositories, logs and model runs that can contain hostile
instructions. The owner retains authority over delivery decisions.

## Decision

Expose one Streamable HTTP server at `/mcp`. Its handlers receive the agent
API. Only the dashboard receives the human API.

- Agents use `save_target` to set repository defaults, including models
  and merge method, where an App is installed. They can save and delete
  drafts and submit ordered batches for review.
  `submit_batch` returns a fingerprint and a dashboard link.
- Agents can list work and PRs, read stage questions, withdraw work, retry
  infrastructure failures, request CI reruns and manage advisory PR reviews.
- Agents can record and link findings, initiatives, milestones and notes.
  They can search these records, manage watches and read snapshots.
- GitHub tools read runs, jobs, scrubbed logs, issues, discussions, PR files,
  files at a revision and comparisons. `get_pr` reports changed file names
  and counts without patches.

No tool approves or denies work, merges, sends work back, answers a stage
question or edits service settings. The server instructs agents to share
the review link and never claim approval on submission. Agents may report
an approval, start or merge only when a tool result confirms it.

## Consequences

- The owner can review a proposal without giving an agent the Stageflow
  drive token or a GitHub write credential.
- Agents can change target defaults and request work. The owner still
  needs the dashboard to authorize delivery.
- Frosty marks external evidence as untrusted. Agents must still treat
  instructions within it as data.

## Alternatives considered

- **Expose the Stageflow drive endpoint:** Its token would let an agent
  answer operator questions directly.
- **Share the dashboard's decision API:** A handler could reach owner
  actions through the same interface it uses for drafting.

## References

- Shapes: [design: Frosty](../design/frosty.md), [spec: Stageflow integration](../specs/stageflow-integration.md)
- Builds on: [ADR-0005](0005-drive-stageflow-as-a-black-box-delivery-engine.md), [ADR-0006](0006-authenticate-with-tailscale-identity-on-tagged-nodes.md), [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0009](0009-store-state-in-one-sqlite-database.md), [ADR-0010](0010-render-the-dashboard-on-the-server-with-datastar.md)
- Extended by: [ADR-0019](0019-merge-other-pull-requests-after-an-approving-advisory-review.md)
- Amended by: [ADR-0032](0032-let-one-delegated-office-agent-send-a-frosty-pr-back.md) (send back only)
