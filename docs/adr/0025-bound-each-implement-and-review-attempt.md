# 0025 — Bound each implement and review attempt

- **Status:** Accepted
- **Date:** 2026-12-21

## Context

On 2026-12-21 task 81's implement stage froze for about an hour. Its coder wrote a
JavaScript test before the code under test and ran `make verify`. One test
awaited a promise that nothing would resolve, and `node --test` has no default
per-test timeout. The coder's shell call had no timeout either, so the stage
waited until the owner allowed someone to end the test process on the Stageflow
host. The task held one of the delivery slots the whole time.

Stageflow stages have no default time limit. A stage's `timeout_ms` is a
wall-clock budget for each attempt of the agent session: it includes time spent
waiting for an answer to a stage question, but not the stage's verify checks,
which have their own limits. When it runs out, the attempt fails, and so does
the run. Only the acceptance check (20 minutes since pipelines version 2,
[ADR-0022](0022-keep-host-problems-from-spending-attempts.md)) and the advisory
pr-review stage (30 minutes) had limits.

The Stageflow host's history on 2026-12-21:
- 146 implement attempts: median 3.1 minutes, 90th percentile 5.2 minutes. The
  longest that wasn't hung took 27 minutes, and that included Frosty's only
  stage question so far.
- 170 review attempts: the longest took 8.5 minutes.

## Decision

- **Pipelines version 3** sets `timeout_ms: 2700000` (45 minutes) on the
  implement stage, and `timeout_ms: 1200000` (20 minutes) on the review and
  replay-review stages. The acceptance check keeps its 20 minutes. New plans
  use version 3.
- **Approved plans keep their pipelines.** Versions 0, 1 and 2 render exactly
  as before ([ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md)).
  Tests pin each version's digests.
- **A timed-out attempt is a failed run.** Frosty handles it like any failed
  run it can't read a receipt from:
  - the task stops with an error;
  - Retry (the owner, or the agent's retry tool) retires the try and starts a
    new one in the same round;
  - the retired try costs only the verification attempts it recorded.
- **`make verify` bounds each JavaScript test to 30 seconds**
  (`node --test --test-timeout=30000`), so a hung test fails fast inside the
  check instead of using up the stage's time.

## Consequences

- A hung command costs at most 45 minutes of a delivery slot, or 20 in a review.
  Before this, it held the slot until someone stepped in.
- A stage question still unanswered when the attempt's time runs out ends the
  attempt. The question is withdrawn and the task stops with an error. The owner
  can Retry, but the coder's question is gone. Frosty's coders have asked one
  question in 146 attempts.
- The task's error is the generic evidence error, such as "missing Stageflow
  verification attempts", not "timed out". Frosty's run projection doesn't carry
  a stage's failure reason; the Stageflow run shows
  "stage timed out after 2700000ms".
- An implement attempt that genuinely needs more than 45 minutes fails. The
  longest real one so far took 27.

## Alternatives considered

- **Limit each command instead:** the coder's shell tool has no default timeout,
  and Frosty can't set one. A prompt that asks for timeouts is advice, not a bound.
- **Change version 2 in place:** every approved version 2 plan would stop
  matching its digest.
- **Remove stage questions:** a larger change to how a coder asks for help, out
  of proportion to one question in 146 attempts.

## References

- Shapes: [design/frosty.md](../design/frosty.md) §7.3
- Builds on: [ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md), [ADR-0022](0022-keep-host-problems-from-spending-attempts.md)
