# 0023 — Keep bases fresh and let the owner order the queue

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

A batch is planned on one base SHA, and each task runs on it even after the
branch moves (§9.2). On 2026-12-20 a 31-task batch running two at a time
started its last tasks hours after its plan. They published PRs that were
already behind main, and that waited for the next push to main to be
replayed. Several tasks in the batch changed the same files, so each merge
made the next PR conflict, and conflict corrections spent attempts. A fix for
a red main waited behind every queued task.

## Decision

- **Replay a PR as soon as Frosty publishes it.** Publishing makes the task's
  PR due for a refresh at once, through the same queue as a base push. A PR
  whose base hasn't moved is `current`, and the refresh ends there. One whose
  base moved is replayed on the current tip before CI judges it (§9.5).
- **The approved base stays the one the owner approved.** Runs still start on
  the plan's base SHA, so the approval binds what the coder starts from.
  Moving a run's start to the tip would change the approved plan, and the
  replay gives the same result with its own review.
- **At most 6 tasks per repository in one batch.** `submit_batch` refuses a
  bigger batch and says why. With one or two slots, a longer queue starts its
  last tasks on an old base.
- **Warn about shared files.** `submit_batch` returns a warning for each pair
  of drafts in the same repository whose specs name the same file path, so
  they can be ordered or merged before approval. The warning doesn't block.
- **Run next.** A queued task offers "Run next" on the dashboard (no passkey,
  like Withdraw), and agents have the `prioritize` MCP tool. Both set the
  task's priority; the scheduler starts prioritized tasks first, oldest first,
  and the Queued list shows them first. Priority changes only the order: the
  approved plan, its digest and its budget are unchanged.

## Consequences

- A just-published PR may be replayed before its first CI run, which needs a
  replay review when the replay isn't the same patch.
- An agent can move a task to the front, which it could already do by
  withdrawing the others. Running work isn't affected.
- Big plans need more than one batch. The limit counts per repository, so a
  batch can still hold work for several repositories.
- The overlap check only sees paths a spec names, such as
  `internal/web/templates/memory.html`; it misses files a spec doesn't name.

## Alternatives considered

- **Start each run on the current tip:** changes what Brian approved, and
  needs the proof to accept a base the plan doesn't name.
- **Block overlapping drafts:** would stop batches that are fine in order.
- **A numeric priority:** two levels cover "this fixes main" without a
  ranking the owner has to keep.

## References

- Shapes: [design/frosty.md](../design/frosty.md) §9.2, §9.5, §11, §12
- Builds on: [ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md), [ADR-0022](0022-keep-host-problems-from-spending-attempts.md)
