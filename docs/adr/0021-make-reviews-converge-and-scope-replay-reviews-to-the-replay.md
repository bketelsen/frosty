# 0021 — Make reviews converge and scope replay reviews to the replay

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

A process audit of 2026-12-20 looked at why tasks run out of attempts. Ten
tasks in batch 8 stopped at `budget_exhausted` or `needs_scope`, and every
non-trivial task that succeeded needed two or three rounds. The causes were
in the pipeline, not in the coders:

- Every review round started from zero. The prompt asked for an independent
  review of the whole change against the base, and the reviewer got its
  previous review only as an opaque run ID. Nothing separated blocking
  defects from improvements, so each round could raise a new point.
- A target repository's "blocker to guard" rule asks for a guard test and a
  corrections record whenever a review finds a blocking point. Reviewers
  applied it to Frosty's own rounds before a PR existed, so each round added
  more for the next round to judge.
- A replay review reused the delivery review prompt unchanged, so code that
  was already approved was judged again on every base change.
- A conflict correction drew on the same budget as the delivery
  ([ADR-0015](0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md),
  design §9.4). A task that used most of its budget to succeed had nothing
  left when the base moved under it (tasks 36 and 42).

Pipelines are part of what the owner approves: a plan binds a digest of its
rendered pipelines, and the stored-plan check rebuilds that digest. Changing
a template in place would invalidate every approved plan.

## Decision

**Pipelines are versioned.** A plan records the template version it was
approved with in `pipelines`. Version 0 is the original set; plans approved
before this ADR have no field, so their canonical JSON and digests are
unchanged. New plans bind the current version, 1. The stored-plan check
rebuilds a plan with its own version, so an approved task never changes
pipelines under it, and a version change needs a new approval.

Version 1 changes four things:

1. **The reviewer converges.**
   - The review input carries `previous_candidate` and `previous_findings`
     (the candidate and summary of the review before it) and `final_round`
     when no attempt is left for another correction.
   - The prompt defines a blocking finding: an unmet acceptance criterion in
     the spec, a failing test or check, a regression, a security flaw, or a
     broken safety rule the spec names. Only those justify
     `changes_requested`. Everything else goes under Follow-ups with an
     approval.
   - In a later round the reviewer first says whether each earlier finding is
     resolved, then raises new blocking findings only in code changed since
     the previous candidate, or for a regression, a security flaw or an unmet
     criterion anywhere.
   - The reviewer is told the approved check already passed on the exact
     candidate, and runs only targeted tests.
2. **Frosty's own rounds are not reviews under a repository's
   blocker-to-guard or corrections-record rules.** Its review rounds and
   conflict corrections add no corrections record, and a reviewer never asks
   for one. A test that proves a fix is still welcome. An owner send-back is
   an owner review, and those rules apply to it.
3. **Replay and update reviews judge the replay, not the change.** A clean
   replay's review compares the approved patch with the replayed one and
   requests changes only if the replay altered the change or it now breaks on
   the new base. When the replayed patch equals the reviewed one (equal
   `git patch-id --verbatim`, context lines included), the review input says
   `same_patch` and the reviewer approves without judging the code again;
   the approved check, which still runs in the same Stageflow run, decides.
   Stageflow runs a model in every stage, so the reviewer still starts. A
   correction review during an update judges what the update changed.
4. **A conflict has its own allowance.** A conflicted replay gets 2 attempts
   that are spent first and never count as attempts used. After those, the
   correction draws on the remaining budget as before, and an owner grant
   ([ADR-0020](0020-let-the-owner-give-a-stopped-task-one-more-attempt.md))
   works as before once both are spent.

This amends ADR-0015's "independent review of the new SHA" for version 1
plans: a replay review is scoped to the replay, and the acceptance check is
the gate for a patch that did not change.

## Consequences

- Plans approved before this change keep version 0 and the old behaviour,
  including the shared budget for conflicts. To move a queued task to
  version 1, withdraw it and submit it again for approval.
- The runner and the publication proof build the same review input from the
  same helper. A version 1 publication proof rebuilds `previous_candidate`,
  `previous_findings` and `final_round` and checks them against the runs.
- Conflict corrections can now spend up to 2 attempts per conflict beyond
  the budget. The total is bounded by the number of times the base moved
  into a conflict, which the task does not control.
- A reviewer might approve with a real defect filed as a follow-up. The
  blocking definition, the acceptance check, CI and the owner's review
  before merge remain.
- Stageflow allows at most 10 repair attempts per run, so a request asks for
  at most 10 even when grants and an allowance leave more in hand.

## Alternatives considered

- **Change the templates in place:** every approved plan's stored check
  would fail, stranding queued tasks and open PRs.
- **Rely on owner grants alone (ADR-0020):** another round from a reviewer
  with no stopping rule usually brings another new point.
- **Skip the reviewer for same-patch replays:** Stageflow has no stage
  without a model, and Frosty does not run checks itself.
- **Exempt internal rounds only in the target repositories' rules:** each
  repository would need its own exception; the pipeline is where Frosty
  defines what its rounds are.

## References

- Shapes: [design/frosty.md](../design/frosty.md) §8, §9.2, §9.4, §9.5
- Builds on: [ADR-0005](0005-drive-stageflow-as-a-black-box-delivery-engine.md), [ADR-0015](0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md), [ADR-0020](0020-let-the-owner-give-a-stopped-task-one-more-attempt.md)
