# 0009 — Store state in one SQLite database

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

The dashboard, worker and agent tools share a queue, memory and approval
history. A restart must preserve the link between an approved plan, its
runs and its published commit. The Stageflow engine has no table tools.

## Decision

Store Frosty's durable application state in one SQLite database. This
includes work, memory, run receipts, PRs, approvals, settings, webhook
delivery IDs, passkey records and GitHub refresh tokens. Git mirrors and
Tailscale node state live separately.

Frosty uses the pure Go SQLite driver with write-ahead logging and foreign
keys enabled. On open, it checks the embedded SQL migrations and recorded
versions for gaps. It applies each pending migration in order, in its own
transaction.

A daily systemd timer runs `frosty backup`. The command uses `VACUUM INTO`
to write a consistent snapshot to a new file with mode `0600`. After a
successful backup the service prunes all but the newest 14 snapshots.

## Consequences

- Frosty can back up the database while serving requests.
- Every snapshot contains credentials and needs the same protection as
  the live database.
- SQLite serializes writes. An inconsistent migration history prevents
  the service from opening the database.

## Alternatives considered

- **PostgreSQL:** A separate database service adds deployment and backup
  work for a single owner.
- **Files per record:** Updating related records atomically and searching
  across them would require custom storage code.

## References

- Shapes: [design: Frosty](../design/frosty.md), [spec: Stageflow integration](../specs/stageflow-integration.md)
- Builds on: [ADR-0004](0004-run-frosty-as-one-go-binary-with-two-processes.md), [ADR-0005](0005-drive-stageflow-as-a-black-box-delivery-engine.md), [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md)
