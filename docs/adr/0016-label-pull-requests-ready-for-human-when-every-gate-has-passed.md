# 0016 — Label pull requests ready-for-human when every gate has passed

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

The owner finds pull requests that need a decision by the `ready-for-human`
label. Org ADR-0068 and ADR-0077 define it: the review passed at the PR head,
CI is green and nothing else is pending. A Frosty PR reaches Your review when
the independent review approved the published head and the required checks
passed on it, which is the same claim. Frosty PRs stay drafts until the owner
approves them ([ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md)),
so draft state cannot carry the signal.

Core's PR triage workflow runs in repositories that call it. It removes the
label, with one marker comment, when the head moves after the label, and when
the label is added while any check at the head is not green. It counts check
runs from every event and App, keeps the newest run of each name per App,
leaves out its own `pr-triage` jobs, and treats pending, failed and errored
commit statuses as not green. Adding a label the repository does not have
yet creates it.

## Decision

A labeler in `frosty serve` runs every minute. For each open Frosty PR it
compares the label Frosty last set, stored on the PR row, with the PR's state:

- The label belongs on a PR whose task is in Your review or approved with CI
  passed at the head, or whose merge is in progress.
- Before adding it, Frosty applies core's triage rule to the check runs and
  commit statuses at the head and waits until the rule passes. The required
  checks alone are not enough, because triage would remove the label.
- The label comes off when the state no longer calls for it: the head moved,
  CI failed, the owner sent the work back, a replay started or the base went
  stale. Removing a label that is already gone counts as done.
- Before pushing a replayed head, Frosty removes the label in the same step
  that dismisses the owner's old approvals, so triage has nothing to revoke.

Frosty uses the App's publish token (`pull_requests: write`). It leaves the
label alone on closed and merged PRs. A failed call is retried on the next
pass.

## Consequences

- `is:pr is:open label:ready-for-human` lists every Frosty PR that is waiting
  for the owner, next to agent PRs that follow the same rule.
- The label can appear up to a minute after Your review, and later while a
  non-required job is still running or after one failed.
- A label someone else removes stays off until the PR's state changes:
  Frosty never re-adds a label it believes it already set.
- In a repository without the label, the first PR creates it in GitHub's
  default grey.

## Alternatives considered

- **Add and remove the label at each state change:** the transitions are
  spread over CI, notices, send-back, replay and merge code; one reconciler
  covers all of them, including transitions added later.
- **Add the label as soon as the required checks pass:** triage removes a
  label added while any other job is pending or failed, with a comment.
- **Create the label with the fleet's color first:** that needs a permission
  to manage repository labels, which the Apps do not have.

## References

- Shapes: [design: Frosty](../design/frosty.md)
- Builds on: [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md), [ADR-0015](0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md), [org ADR-0077](https://github.com/frostyard/core/blob/main/docs/adr/0077-bind-ready-for-human-to-the-head-commit.md)
