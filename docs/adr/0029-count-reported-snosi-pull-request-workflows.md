# 0029 — Count reported snosi pull request workflows

- **Status:** Proposed
- **Date:** 2026-12-22

## Context

A green required check on `frostyard/snosi` does not show whether its image
and mechanics workflows ran or passed. Some of those workflows don't run for
every path. Naming them all as required would turn a normal absence into a
permanent wait.

## Decision

For `frostyard/snosi`, Frosty also checks the current outcome of every GitHub
Actions `pull_request` workflow run reported for the exact head. This applies
to the draft CI poll, Recheck CI and the merge poll, including runs created
before Mark ready. Branch-required names still need their own successful
check or status. Frosty's publication checks never provide snosi CI evidence.
Other repositories keep the existing policy.

A reported active run waits; a failed or cancelled run blocks. A completed
skipped or neutral run is non-blocking, not evidence of success. A green
result still needs at least one success. Successful workflows can provide
that evidence but cannot satisfy a required check name. A required name
that is itself skipped or absent still needs a successful report.
Frosty reads the current workflow run, not a history of attempts or a set of
job names. GitHub updates the same run when it is rerun; an independent run
of the same workflow is not a rerun.

## Consequences

- An absent workflow is neither required nor verified. GitHub's snapshot
  does not distinguish a path-filtered absence from a run that has not
  registered yet. The merge poll reads again after the ready grace period,
  but snapshots and merging are not atomic for non-required workflows.
- The policy reads the workflow's overall outcome, not the result of every
  job the workflow allows to fail. Non-PR events aren't additional evidence.
- Existing CI and merge timeouts remain in force. If slow image builds reach
  those bounds, follow up with a repository-specific deadline that also
  updates the scheduler's poll deadline.

## Alternatives considered

- **Hard-code job names:** This cannot distinguish absence from failure and
  needs updating when workflow jobs are renamed or expanded into a matrix.
- **Change GitHub branch rules:** Requiring a workflow that can be skipped by
  a path filter can leave affected pull requests unable to merge.

## References

- Shapes: [design: Frosty, task states and steps](../design/frosty.md#91-task-states-and-steps)
- Builds on: [ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md)
- Extended by: [ADR-0030](0030-set-the-draft-ci-wait-per-repository.md)
