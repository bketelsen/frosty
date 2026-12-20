# 0022 — Keep host problems from spending attempts

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

On 2026-12-20 the Stageflow host ran out of disk space, two tasks' checks
collided on golangci-lint's shared lock, and a loaded host left a race test
unfinished. Each of these fails the approved check inside an implementation
run. Stageflow repairs a failed check and charges an attempt, so a host
problem spent the coder's budget, and a run that ended this way stopped at
`budget_exhausted` with "Implementation verification failed". The owner could
not give such a task another try: [ADR-0020](0020-let-the-owner-give-a-stopped-task-one-more-attempt.md)
left failed runs out. Stage checks had no time limit, and stage checkouts
stayed on disk forever.

Check output is written by commands the coder's model controls, so Frosty
can't trust it to prove a host problem.

## Decision

- **Wait for disk space.** Before starting a run, Frosty reads the free space
  on the project root's filesystem. Below `stageflow.min_free_gb` (default
  5 GB) the task shows "Waiting for disk space on the Stageflow host" and
  waits, checking again with a backoff of up to a minute. A filesystem Frosty
  can't read doesn't block work.
- **Give back attempts lost to a host problem, a bounded number of times.**
  When an implementation run fails, Frosty counts its attempts whose failed
  checks name a known host problem: "no space left on device", "disk quota
  exceeded" or "parallel golangci-lint is running". It gives those attempts
  back as grant steps marked as Frosty's, with the reason, retires the failed
  run and starts a new try in the same round. Frosty gives back at most 2
  attempts per task in total, within ADR-0020's limit of 10 grants. Past
  that, the task stops with "Implementation verification failed on a host
  problem".
- **The owner can give a failed run another try.** A task stopped by a
  failed run, from the coder or the host, now offers ADR-0020's passkey
  action. The grant retires the failed run, and the round starts a new try.
- **A new try records its own acceptance.** A retired try's acceptance record
  stays in the history; the runner saves one for the new run, and the
  publication proof reads the newest, as before.
- **The acceptance check has a time limit.** Pipelines version 2 sets
  `timeout_ms: 1200000` (20 minutes, the CI job's limit) on the acceptance
  check of the implementation and replay reviews. Plans approved with
  versions 0 and 1 keep theirs ([ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)).
- **Remove finished checkouts.** Every hour, and when Frosty starts, the
  stage helper removes `.frosty/<task>` for tasks that are merged, closed,
  withdrawn, denied or expired. An open PR's correction can still need its
  review checkout, so nothing else is removed.
- **frosty's own golangci-lint waits for the lock** (`run.allow-serial-runners`).

## Consequences

- A host problem no longer stops a task unless it happens more than twice,
  and the dashboard says why it stopped.
- A coder could print a host signature on purpose to get attempts back. The
  cap of 2 per task bounds that; refunds are recorded as Frosty's grants with
  their reason, and they count toward ADR-0020's limit.
- A refund shows as granted attempts: "4 of 4 attempts used (2 granted)".
- A run that needs more than 20 minutes for its check fails it, as CI would.
- Other target repositories still need their own `allow-serial-runners`
  setting or the host's golangci-lint wrapper.

## Alternatives considered

- **Free retries without a cap:** model-written output could then buy
  unlimited attempts.
- **Owner grants only:** every host failure would need the owner, and the
  task would sit in Needs you until then.
- **Re-run the check inside the acceptance command when it hits a host
  problem:** the acceptance command is part of the approved pipeline and
  should run the check exactly once.

## References

- Shapes: [design/frosty.md](../design/frosty.md) §9.4, §9.5, §9.6, §16
- Builds on: [ADR-0020](0020-let-the-owner-give-a-stopped-task-one-more-attempt.md), [ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)
