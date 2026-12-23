# 0007 — Require a passkey for every owner action

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

Any process on the owner's device can make requests with the owner's
Tailscale identity. Approvals and new instructions need evidence that the
owner authorized the specific action shown on the dashboard.

## Decision

The dashboard requires a fresh WebAuthn assertion with user verification
for each of these decisions. Frosty binds a single-use challenge to the
action, its target and the values below. It expires after two minutes.

- Batch approval binds the batch fingerprint.
- PR approval and approval with merge are separate actions. Each binds the
  head SHA shown to the owner.
- Sending work back binds the head SHA and a digest of the comments.
- Approving a CI rerun binds the repository, run, attempt and head SHA.
- Answering a stage question binds the prompt and exact answer. Frosty
  sends that answer through `answer_gate`.

With no passkey registered, `frosty serve` prints a one-time setup code to
the service journal. The first registration consumes it. Adding or removing
a passkey then requires an assertion from a registered key.

Denying a batch, withdrawing work, retrying an infrastructure failure and
requesting a rerun need no assertion. The settings pages cover passkeys
and GitHub account linking. Linking uses OAuth without a passkey assertion.

## Consequences

- One assertion cannot authorize a different action or a changed head.
- Frosty records the decision and outcome. The audit stores digests of
  comments and answers, leaving the text out of the approval record.
- The owner must protect access to the journal during setup and check the
  dashboard summary. The authenticator prompt alone omits the details.

## Alternatives considered

- **Tailscale identity alone:** An agent on the device could approve its
  own batch.
- **One passkey check per session:** Later requests could reuse that
  authority for work the owner has never seen.

## References

- Shapes: [design: Frosty](../design/frosty.md), [spec: Stageflow integration](../specs/stageflow-integration.md)
- Builds on: [ADR-0005](0005-drive-stageflow-as-a-black-box-delivery-engine.md), [ADR-0006](0006-authenticate-with-tailscale-identity-on-tagged-nodes.md)
- Extended by: [ADR-0019](0019-merge-other-pull-requests-after-an-approving-advisory-review.md)
- Amended by: [ADR-0024](0024-carry-a-merge-approval-across-a-same-patch-replay.md), [ADR-0032](0032-let-one-delegated-office-agent-send-a-frosty-pr-back.md) (send back only)
