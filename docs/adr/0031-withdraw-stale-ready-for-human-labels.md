# 0031 — Withdraw stale ready-for-human labels

- **Status:** Proposed
- **Date:** 2026-12-22

## Context

Frosty used to stop looking at the checks once it added `ready-for-human`.
A rerun or a late report can invalidate that label without moving the head or
changing the task. Core's triage workflow checks on labelling and on a head
move, not whenever CI changes. Adding the label again can itself trigger jobs.

## Decision

The labeler checks the live open PR and its head before adding the label.
The first check of an issued label is on the next minute pass after an add,
or on the first pass after startup. In Your review and Approved, subsequent
probes run on the first minute pass at least five minutes after the last
probe. Failed operations also wait five minutes before retrying against the
same local state, including persistent read failures before an add. No
check-change webhook is needed.

Both core's triage rule and the CI watcher's PR check rules must pass.
Triage keeps the newest job per App and name across all events. Separately,
Frosty joins jobs to their Actions events and evaluates the uncollapsed jobs
under the PR rules. A newer successful push job cannot override a pending
or failed required PR job or stand in for a missing successful PR check.
Outside snosi the label also requires success in the newest PR job view:
a newer skipped required job does not carry forward an earlier success.

Outside snosi, Actions workflows supply event metadata, not overall
pass/fail or pending evidence. For snosi, the exact-head `pull_request`
workflow policy in [ADR-0029](0029-count-reported-snosi-pull-request-workflows.md)
also applies. An absent optional workflow is not proof of either success
or failure. An unreadable ruleset or branch protection response makes the
label probe unknown, even if the CI watcher passed with a warning.

A known non-green result or live head mismatch withdraws a tracked label.
A valid negative report still counts if another source or page fails; a
partial or unknown result never permits an add. One failed read does not
withdraw a confirmed label without negative evidence. Two consecutive
scheduled probes with unknown results withdraw it if
Frosty can still confirm that the PR is open and the label is present. If it
cannot read the PR it reports the error, waits and tries again; it makes no
blind delete. If deleting fails, the next probe reevaluates the current
label and evidence before attempting another write. Restart discards the
probe schedule and failure history.

The existing `pull_requests.ready_label` integer holds the add claim:

- `0` means unclaimed.
- `1` means issued for this ready period, not necessarily present now.
  Frosty leaves it set after withdrawal or owner/triage removal. It clears
  the claim when it sees the PR outside the ready states and the label is
  absent or has been removed. Successful pre-replay cleanup also clears it.
- `2` means unconfirmed. Frosty writes it before the POST, and changes it
  to `1` only after success with the original local snapshot still current.
  An explicit refusal can release the claim for retry. Replay cleanup cannot
  clear `2`: its DELETE may have beaten a POST whose effect or reply comes
  later. A later probe removes any label it finds under `2`, even on a green
  new head, then leaves the claim at `1` if ready or clears it otherwise. It
  keeps probing at five-minute intervals while absent, because absence does
  not prove an in-flight or ambiguous POST will never land.

An exit and return missed between passes without cleanup can leave the label
suppressed. An unconfirmed POST that never lands can suppress the label even
on a later head. There is no schema change.

The labeler does not change the recorded CI result, the approval, or any
merge wait. It does not continuously probe issued labels for check drift
while merging; the merge watcher owns that wait. An initial add while
merging still needs the live head and green checks. Unconfirmed adds are
still cleaned up. State exits, the pre-replay cleanup and
leaving closed and merged PRs alone follow
[ADR-0016](0016-label-pull-requests-ready-for-human-when-every-gate-has-passed.md).

## Consequences

- GitHub labels have no writer identity on the PR read. If someone else
  adds the label during an ambiguous POST, cleanup can remove their label
  and mistake it for the pending write. A still later POST could then land
  untracked outside a ready period. The label alone is never a gate.
- A partial read can show a failure whose replacement is on a missing page.
  This can withdraw a good label, but cannot justify adding one.
- Deploy and verify the compatibility build from PR #90 first. Its labeler
  skips `2` and its publisher preserves the claim, so a one-step fallback
  does not lose track of a possible late write. This build likewise leaves
  unknown values alone. Before reverting to a pre-#90 binary, check
  for unconfirmed adds. The old labeler does not understand `2`: it can
  reissue an add on a ready PR. A schema-compatible downgrade does not
  preserve suppression. Reconcile ambiguous writes before rollback.
- The label is a periodically verified signal, not an authority to approve or
  merge. GitHub does not make snapshots and label writes atomic; a report or
  head can change between reads or after verification.
- Once withdrawn it stays off until the ready period ends, even when checks
  recover. If an unconfirmed add never appears, the label can stay off
  for the rest of the PR's life, even across head changes. While that
  claim is outstanding the first label a person adds can be removed too.
  This favors a missing notification over repeated label writes.
- A suppressed label costs only one PR read per probe while absent. An open
  PR with the label also needs checks, statuses, branch requirements and
  workflow runs to identify job events. Outside snosi, a queued workflow
  with no reported job or status does not block the label.

## Alternatives considered

- **Restore when checks recover:** Adding the label may start another workflow
  and repeating the add would need separate suppression and loop guards.
- **Treat every read error as red:** A single GitHub or transport failure
  should not permanently suppress a valid label.
- **Mutate the CI decision on drift:** That would also change owner approval
  or merge behavior. This decision only corrects the GitHub label.

## References

- Shapes: [design: Frosty, task states and steps](../design/frosty.md#91-task-states-and-steps)
- Builds on: [ADR-0016](0016-label-pull-requests-ready-for-human-when-every-gate-has-passed.md), [ADR-0029](0029-count-reported-snosi-pull-request-workflows.md)
