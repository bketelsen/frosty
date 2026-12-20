# 0015 — Keep pull requests current by replaying the reviewed change

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

A base branch can advance while a PR waits for review. The new tree needs
fresh checks. An update must preserve commits pushed by others and keep
the owner's approval tied to the head the owner saw.

## Decision

After a base push or during an hourly sweep, Frosty fetches the branch tip
and checks that it descends from the previous base. A rewritten base stops
replay. Frosty leaves a current PR alone. If the base already contains the
change, Frosty comments and closes the PR.

Frosty runs `git merge-tree` against the reviewed head and the new tip.
For a clean replay, `git commit-tree` makes the tip the sole parent. Frosty
reuses the reviewed message and author, sets the committer to that author
and uses the original committer timestamp for both Git dates.

The replay review runs clean acceptance and an independent review of the
new SHA. Both must pass. Deterministic replay costs no implementation
attempts. A conflict or requested correction goes to the coding model
within the original scope and remaining budget. With no attempts left,
the task stops at `needs_scope`.

Before pushing an update, Frosty dismisses the owner's approvals on the old
head. A failed dismissal blocks the push. Frosty pushes the reviewed commit
with `--force-with-lease=<ref>:<old-head>` and checks again for approvals
made during the push. The new head returns to CI and owner review.

## Consequences

- Repeating a clean replay with the same inputs produces the same commit.
- The lease prevents overwriting a concurrent push. A changed branch can
  stop the update even after the old approval was dismissed.
- An in-scope update needs no new batch approval. Merging still requires
  the owner's approval of the new head.

## Alternatives considered

- **Force-push without an exact lease:** This could discard another
  contributor's commits.
- **Require a new batch for every base change:** Routine advances would
  interrupt delivery even when the scope and budget stay the same.

## References

- Shapes: [design: Frosty](../design/frosty.md), [spec: Stageflow integration](../specs/stageflow-integration.md)
- Builds on: [ADR-0005](0005-drive-stageflow-as-a-black-box-delivery-engine.md), [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md), [ADR-0013](0013-receive-webhooks-on-a-separate-node-behind-caddy.md), [ADR-0014](0014-title-commits-and-pull-requests-with-the-approved-conventional-commits-header.md)
