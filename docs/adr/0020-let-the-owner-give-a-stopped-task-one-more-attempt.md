# 0020 — Let the owner give a stopped task one more attempt

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

Each approved task has one budget of implementation attempts. Repair
attempts, review corrections, replays that need corrections and send-backs
all spend it ([ADR-0015](0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md),
design §9.4). With no attempts left, a task stops at `budget_exhausted` or,
during an update, at `needs_scope`. The publication proof refuses a task that
used more attempts than its approved plan allows.

Some tasks stop for reasons outside their scope. A task approved on an old
base can pass review on its last attempt and then conflict with changes that
merged in the meantime. The conflict needs a correction, and no attempt is
left for it. A host failure can also spend an attempt. Until now the only
way on was a new draft, a new batch and a new approval, with the same spec.

## Decision

The owner decided on 2026-12-20: the owner can give a stopped task one more
attempt from the dashboard, with a passkey.

**Eligible.** A task that stopped only because it had no attempts left:
`budget_exhausted` after a review that asked for changes or after retired
tries spent the budget, or `needs_scope` because an update had no correction
attempts left (a conflict, a replay review that asked for changes, or a
send-back). Never a task whose reviewer said `needs_scope`, one whose
implementation failed verification, a task Frosty did not create, or a task
that has had 10 grants.

**How.** The task page and its row in Needs you show "Give 1 more attempt 🔑"
with a summary of the attempts used and allowed. The passkey assertion is
bound to the stopped state the owner saw: status, round and attempts. Frosty
records the decision in the approvals audit as `grant_attempt`. The store
records a `grant` step for the round in which the attempt becomes available,
adds one to the task's `granted` count, and puts the task back to work as
Retry does: `queued`, or `updating` if it has a replay. The approved plan,
its digest and its budget don't change.

**Counting.** A task may use its approved budget plus its granted attempts.
The runner, the updater and the publication proof each add a grant's attempt
when its round starts. The proof also requires the task's `granted` count to
equal the grant steps in its history. Agents have no tool for this.

## Consequences

- A task that only ran out of attempts goes on without a new batch.
- "The budget I approved" stays the plan's budget. Each extra attempt is a
  separate, audited owner decision.
- The bound the proof checks is no longer the plan's budget alone, so it
  depends on the grant history as well as the approved plan.
- A grant doesn't change the scope: the coder works from the same spec and
  the last review's feedback.

## Alternatives considered

- **A separate allowance for conflicts:** automatic, but it replaces
  ADR-0015's single budget and changes the proof's bound for every task.
- **A new -v2 draft for each stopped task:** what Frosty did before. It
  needs a batch approval for an unchanged spec and loses the PR's history.

## References

- Shapes: [design/frosty.md §9.4, §9.6, §11](../design/frosty.md)
- Builds on: [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0015](0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md)
