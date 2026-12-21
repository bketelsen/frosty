# 0026 — Publish a same-patch replay without a replay review, and carry an approval along its replay chain

- **Status:** Accepted
- **Date:** 2026-12-21

## Context

Each push to a base branch replays every open Frosty PR on it (§9.5,
[ADR-0023](0023-keep-bases-fresh-and-let-the-owner-order-the-queue.md)).
From pipelines version 1, a replay whose patch equals the reviewed one
(`same_patch`, equal `git patch-id --verbatim`) is still sent to a
replay-review run. That run's model approves without judging the code again,
and its acceptance check decides
([ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)).
GitHub CI then runs on the pushed head, and nothing merges without CI passing
on a head that contains the base branch's tip
([ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md)).

Frosty's records to 2026-12-21 11:35 UTC:

- 33 same-patch replays ran 32 finished replay reviews. All 32 approved:
  none asked for changes, none ended `needs_scope`, and none failed
  acceptance. They took about 99 minutes (median 2.9). All 24 GitHub CI runs
  that finished on those heads passed.
- The one proven failure this guards against, two PRs each green alone but
  red together (#30 and #31 on 2026-12-20), is caught by CI on the combined
  head. Frosty now runs that CI before every merge.

When the owner approves several PRs in one repository, each merge replays
the rest. On 2026-12-21 the owner approved four PRs in 62 seconds. The last
one went through three replay, replay-review and CI cycles and merged about
45 minutes later. Two of the four needed a second passkey press. The second
base move came while CI was running on the first replay. A carried approval
([ADR-0024](0024-carry-a-merge-approval-across-a-same-patch-replay.md))
survived only an update from the head it covered, so the second same-patch
replay, which started from the first replay's commit, dropped it.

## Decision

- **Pipelines version 4.** It renders exactly the version 3 pipelines. New
  plans use it; an approved plan keeps the version it was approved with.
- **No replay review for a same-patch replay.** For a version 4 plan, a
  clean replay (`needs_verification`) whose patch equals the reviewed head's
  is published at once: no Stageflow run, no attempt spent, no acceptance
  run. The verdict, summary and PR summary stay those of the review that
  approved the patch. GitHub CI on the new head decides as before. The
  `Frosty acceptance` and `Frosty review` check runs on that head say it is
  the same patch as the previous head, and that Frosty did not run acceptance
  or review it again. A changed patch, a conflict, a send-back and every
  version 0 to 3 plan keep the replay review.
- **A carry follows its replay chain.** A same-patch replay keeps a carried
  approval when it starts from the head the carry covers, as before. It also
  keeps it when it starts from the carry's recorded replay commit while the
  task is in `ci` or Your review, meaning CI on that replay is running or
  has passed and the carry hasn't been used yet. The carry then records the
  new replay commit. A replay after CI failed on the previous one drops the
  carry, as does everything ADR-0024 lists. The
  24-hour limit still counts from the passkey press, and the carry is still
  used only after CI passes on the recorded replay commit.

This amends ADR-0021 (from version 4 a same-patch replay is not reviewed)
and ADR-0024 (a carry survives a chain of same-patch replays, not only one).

## Consequences

- A same-patch replay costs a push and a CI run, about 3 minutes less per
  cycle, with no model call. Approving several PRs in one repository takes
  one press each, even when a sibling merges while CI runs on a replay.
- A same-patch replay that breaks against the new base, as #30 and #31 did,
  is no longer caught by Frosty's acceptance run before the push, and no
  correction round starts on its own. CI fails on the PR, the task goes to
  `ci_failed`, and the owner sends it back or rechecks it. It still never
  merges. None of the 32 reviews above failed this way.
- Tasks approved on versions 0 to 3 keep the replay review until they finish.
- One CI cycle still runs per sibling merge. Testing approved PRs stacked on
  each other, as a merge queue does, would remove that, and would need its
  own decision.

## Alternatives considered

- **Keep the acceptance run and skip only the model:** keeps the automatic
  correction for a semantic break, but needs a separate pipeline and its own
  evidence checks, and the acceptance run repeats the CI check it comes
  before. The model call it would save is the cheap part.
- **Apply the skip to plans already approved:** would change what an
  approved plan runs, which ADR-0021 rules out.
- **Drop the rebase or the CI run before merge:** reopens #30 and #31's red
  main ([ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md)).

## References

- Shapes: [design/frosty.md](../design/frosty.md) §7.3, §9.5, §10
- Builds on: [ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md), [ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md), [ADR-0023](0023-keep-bases-fresh-and-let-the-owner-order-the-queue.md), [ADR-0024](0024-carry-a-merge-approval-across-a-same-patch-replay.md)
