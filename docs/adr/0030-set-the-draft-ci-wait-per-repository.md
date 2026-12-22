# 0030 — Set the draft CI wait per repository

- **Status:** Proposed
- **Date:** 2026-12-22

## Context

A draft PR waits for CI for `limits.ci_timeout`, 45 minutes by default, and
then ends as `ci_failed`. Since
[ADR-0029](0029-count-reported-snosi-pull-request-workflows.md) Frosty also
waits for every reported `frostyard/snosi` pull request workflow. Two runs on
[snosi #1486](https://github.com/frostyard/snosi/pull/1486) took longer than
the default:

- [Build sysexts](https://github.com/frostyard/snosi/actions/runs/50966080262)
  succeeded after 127 minutes.
- [Forky mechanics](https://github.com/frostyard/snosi/actions/runs/50966080367)
  failed after 58 minutes.

That PR was not green, and a longer wait would not have made it pass. But at
45 minutes Frosty reports only a timeout: it sees neither the success nor the
failure, and a PR whose sysext build needs that long cannot pass at all.

One longer global timeout would also delay the report of stuck CI in every
other repository.

## Decision

The operator can set the draft CI wait for a repository in Frosty's config
file, in the table `[draft_ci_timeouts]`. A key is a quoted
`owner/name`, compared without case. A value is a duration from 5 minutes to
12 hours. Frosty refuses to start on a malformed or repeated repository or a
value outside those bounds, and its error does not repeat the value or a
malformed name. A repository without an entry keeps
`limits.ci_timeout`. No repository has an entry by default.

The watcher that ends the wait and the scheduler that plans the polls read
the same value. The wait counts from the stored time the head entered CI, so
a restart does not extend it.

The entry never applies to a merge. A merge wait still ends 45 minutes after
it starts, or sooner with a shorter `limits.ci_timeout`
([ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md)).

## Consequences

- A longer wait lets slow failures show as well as slow successes: the task
  then names the workflow that failed instead of a timeout.
- In a listed repository, CI that hangs is reported only after the longer
  wait. A check that fails still ends the wait at once.
- A change needs a restart of `frosty-serve`. It then applies to PRs already
  waiting: a wait that is longer than the new value ends at the next poll. A
  PR that already timed out needs **Recheck CI**.
- An entry for a repository Frosty does not know has no effect and no warning.
- A build without this setting refuses a config file that has the table, so
  remove it before going back to one.
- Slow workflows that run or rerun after a PR is marked ready can still
  outlast the 45-minute merge wait. This decision does not solve that.

## Alternatives considered

- **Raise `limits.ci_timeout`:** needs no code, but every repository waits
  longer for stuck CI.
- **Build in a value for snosi:** the right value depends on the operator's
  runners and changes with the workflows.
- **Edit it on the Settings page:** needs a stored setting and a passkey
  action for a value that rarely changes.
- **Derive it from `timeout-minutes` in the workflows:** those caps leave out
  queueing and are often absent.

## References

- Shapes: [design: Frosty, task states and steps](../design/frosty.md#91-task-states-and-steps)
- Builds on: [ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md), [ADR-0029](0029-count-reported-snosi-pull-request-workflows.md)
