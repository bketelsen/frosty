# 0024 — Carry a merge approval across a same-patch replay

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

A passkey assertion binds one head
([ADR-0007](0007-require-a-passkey-for-every-owner-action.md)), and Frosty
merges only that head, and only while it contains the base branch's current
tip ([ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md)).
When the owner approves two Frosty PRs in one repository, the first merge
moves the base. The merge wait on the second ends (`stale_base`), the refresh
replays it onto the new tip
([ADR-0015](0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md)),
usually with an identical patch
([ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)),
and the task waits in Your review for another passkey press. On 2026-12-20
that cost 7 presses for 3 PRs.

## Decision

An owner's merge approval carries to the replayed head when nothing but the
base moved, and only then.

- **Save.** When a base change ends the merge wait of a task Frosty created,
  Frosty saves a carry in the same transaction: the original approval's ID,
  the head it covered, the merge method and the time of the passkey
  approval. The audit row says `carried: base moved before merge; waiting
  for a same-patch replay`.
- **Keep.** The carry survives only an update that is a clean replay
  (`needs_verification`) of that head whose patch equals the reviewed one
  (`same_patch`, equal patch-ids). That update records the replay commit on
  the carry. A conflict, a correction, a send-back, a changed patch, a push
  outside Frosty, a closed PR, a rewritten base and a new passkey decision
  each drop it.
- **Use.** When the CI watcher moves the task to Your review, it converts the
  carry into a merge wait only if the PR head is the recorded replay commit,
  CI passed on it, the reviewed candidate is that head, and the passkey
  approval is at most 24 hours old. Under the lock that orders approvals and
  updates, it re-reads the PR, checks that the head contains the base
  branch's tip, posts the owner's approval of the new head with the owner's
  token and marks the PR ready, as **Approve and merge** does. The new wait
  keeps the original approval's ID; a separate audit row records
  `carried from <old head> (same patch); merging`. Any failed check drops the
  carry and leaves the task in Your review as before.
- **Merge.** The wait then runs the unchanged merge path of ADR-0012:
  the one-minute wait, required checks, workflows since the wait began, the
  final reconcile and `expectedHeadOid`.

This amends ADR-0007 and ADR-0012: one assertion may cover a replayed head
only when the patch is identical, the replay was clean, CI passed on the new
head and the approval is at most 24 hours old. Pull requests Frosty didn't
create are never replayed, so their approvals never carry
([ADR-0019](0019-merge-other-pull-requests-after-an-approving-advisory-review.md)).

## Consequences

- Approving several PRs in one repository takes one press each, as long as
  each replay is a clean same-patch replay that passes CI within 24 hours.
- Frosty posts a GitHub approval with the owner's token, and marks ready, a
  head the owner didn't see, so workflows gated on `ready_for_review` run on
  it. Its patch is the one the owner approved, by patch-id, and the audit
  row records it with the original passkey identity.
- One assertion can authorize a chain of replays, each started by another
  base change, but never past 24 hours from the passkey press: every carry
  keeps the original approval's time.
- A carry that fails a check is dropped, not retried: the owner presses
  again, as before this change.

## Alternatives considered

- **Warn only:** tells the owner the approval will lapse, but still needs
  the second press.
- **Queue approvals per repository:** holding the second approval until the
  first PR merges still leaves its head behind the new base, so it needs the
  replay and a second press anyway.
- **Merge without a replay:** the merged result would never have run CI on
  the new base, which ADR-0012 forbids. Unsafe.

## References

- Shapes: [design/frosty.md](../design/frosty.md) §10
- Builds on: [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md), [ADR-0015](0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md), [ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)
