# 0012 — Merge only after a head-bound approval and green checks

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

A PR can change after the owner reads the diff. Marking a draft ready can
start workflows that never ran on the draft. The earlier CI result cannot
cover those runs.

## Decision

Frosty requires passing CI on the displayed head for both **Approve** and
**Approve and merge**. It re-reads the PR and posts the owner's approval
with that SHA as `commit_id`. Approval alone leaves the PR in draft.

For **Approve and merge**, Frosty can reuse the owner's GitHub review on
that head. The merge request still needs its own passkey assertion. Frosty
selects an allowed merge method and marks the draft ready. It records the
authorization, head, base SHA, method and timing in SQLite.

Frosty counts workflows on that head from the second the ready request
begins, including runs created while the request is in flight. For a
non-draft PR the window starts when Frosty prepares the merge wait.
Frosty waits at least one minute after marking ready or starting the wait.

- Every workflow in the window must complete with `success`, `skipped` or
  `neutral`.
- Frosty reads branch protection and rulesets. Every required name needs a
  successful check or status on that head. Unreadable requirements block
  merging. With no required names, eligible reports must include a success
  and none can be pending or failing. Frosty excludes its own check runs.
- Frosty re-reads the PR and confirms the saved authorization immediately
  before merging. A moved head, changed base or closed PR ends the wait.

Frosty calls `mergePullRequest` with the owner's token and the approved SHA
as `expectedHeadOid`. It never enables GitHub auto-merge.

## Consequences

- A push between the final read and the mutation cannot substitute a new
  head. The base check depends on the final read.
- Even a green PR waits a minute. The wait survives restarts and times out
  after at most 45 minutes.

## Alternatives considered

- **Merge immediately on approval:** Workflows triggered by marking the
  PR ready might still be registering.
- **GitHub auto-merge:** It can merge a later head than the one the owner
  approved.

## References

- Shapes: [design: Frosty](../design/frosty.md), [spec: Stageflow integration](../specs/stageflow-integration.md)
- Builds on: [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0009](0009-store-state-in-one-sqlite-database.md)
- Extended by: [ADR-0019](0019-merge-other-pull-requests-after-an-approving-advisory-review.md)
- Amended by: [ADR-0024](0024-carry-a-merge-approval-across-a-same-patch-replay.md)
