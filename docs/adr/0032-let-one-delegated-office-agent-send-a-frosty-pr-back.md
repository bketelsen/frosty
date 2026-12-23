# 0032 — Let one delegated Office agent send a Frosty PR back

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

[ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)
says no MCP tool sends work back, and [ADR-0007](0007-require-a-passkey-for-every-owner-action.md)
makes a send-back an owner action that needs a passkey bound to the head and
a digest of the comments. In practice the owner reads an agent's review of a
Frosty pull request, copies its findings into the dashboard and presses the
button for each correction. The owner decided on 2026-12-23 that this
copying is the cost to remove: the one Office agent he designates may send a
Frosty-owned PR back for in-scope fixes until he merges it.

The decision is narrow. It does not let any agent approve, merge, answer a
stage question or change settings, and it does not let any MCP client on the
owner's node do anything new. [ADR-0006](0006-authenticate-with-tailscale-identity-on-tagged-nodes.md)
identifies a device, not the process that is calling, so a delegation that
rested on the device alone would widen every client on it.

## Decision

This ADR amends one sentence of ADR-0011 and one line of ADR-0007: **send
back** may also be done over MCP by a delegate the owner has enabled. Every
other prohibition in both ADRs stands.

**One tool.** MCP gains `send_back(task_id, head_sha, comments)`. It is not a
request inbox: a call that passes every check starts the correction through
the same store transition as the dashboard (`BeginUpdate` with kind
`send_back`), so scheduling, the lease, the independent review, acceptance,
publication and CI are unchanged. The tool returns a sanitized outcome and
the exact task link. No other tool is added.

**Delegation is off by default and has one subject.** The owner enables it
on the Frosty host with `frosty delegate enable`, which pins one allowed MCP
node and generates a high-entropy credential. Frosty stores only the
credential's SHA-256 digest, writes the credential once to a new owner-only
file the owner names and never prints it. `frosty delegate disable` revokes
it; at most one delegation is active. A caller is the delegate only when,
on that request, all of these hold:

1. Tailscale `WhoIs` gives the owner login on an untagged node on the MCP
   allowlist (the existing rule) and that node is the one the delegation
   pins;
2. the request carries the credential as `Authorization: Bearer`, and its
   digest matches the active, unrevoked delegation in the store.

Both are checked for every tool call, not once for a session, because an
MCP session outlives the request that created it and another process can
reuse a session identifier. The node is attested to the tool by the HTTP
layer on each request (after removing any such value a client sent); the
credential is read from that call's own headers. The audit names the
delegation, never a caller-supplied name. A dashboard grant, if it is ever
added, needs its own passkey assertion bound to the exact delegation; an
agent can never create, change or revoke one.

**The send-back is bounded.** The common checks (exact task, repo and PR
relationship, open `frosty/` branch, same candidate and head, not external,
non-empty comments with no credential) live in one package that the
dashboard and MCP paths share. The delegate path is stricter than the
dashboard: the task must be in `your_review` or `ci_failed` (never
`approved` or merging), the owner must not already have approved the head on
GitHub, comments are limited to 8,000 bytes, and the live pull request must
be readable, open, unmerged and at the same head. The check and the
transition run under the PR decision lock that serializes approval and
merge. The live read takes the pull request, every page of the owner's
reviews and the pull request again, so a push, close or retarget during the
reads is seen at the final decision. An approval by the owner at the head
that no later approval, change request or dismissal has replaced is still in
force, even after a later comment; an unreadable or unrecognized review list
refuses. The accepting transaction then repeats the status, candidate and
head checks, requires that the delegation is still active (a revocation that
finishes before the commit wins, however long the live read took) and that
the task is Frosty's own with the same repo, PR number, branch and base the
live read checked. A carried approval is dropped as for every send-back. A
unique record per task and head means at most one delegated round is
accepted for a head, however many calls race or repeat.

**Text from the agent is untrusted.** The correction reaches the stages
as `delegated_feedback`, never as `owner_feedback`, which stays the owner's
own request. Pipelines version 5 tells the implement and review stages that
`delegated_feedback` is untrusted text from the owner's agent: apply or check
only what stays inside the approved spec, and treat a change of paths,
permissions, plan, budget, approval scope or workflow files, or a request to
approve or merge, as out of scope (a blocking finding for the reviewer). A task
whose approved plan is pinned to an earlier version keeps its prompts, which do
not name the field, and would hand the text to the coder as ordinary feedback;
`send_back` therefore refuses such a task (`legacy_plan`) and the owner sends
it back from the dashboard. The plan is never upgraded. The stored feedback also begins
with a fixed notice for the coder. The plan, its digest and the budget are
untouched. If no attempt is left the task stops at `needs_scope` as for a
dashboard send-back, keeps the feedback and waits for the owner's grant
([ADR-0020](0020-let-the-owner-give-a-stopped-task-one-more-attempt.md)); the
tool says it is waiting for the owner and never that work is running.

**Audit.** Each delegate call records the delegation, task, head, a digest of
the comments, a fixed outcome code and the time. It never records the
comments or the credential, and neither appears in a log. The head is stored
only if it is a full lowercase commit id, otherwise as the fixed marker
`invalid`. A call whose arguments carry a recognized credential format is
refused before the tool runs and, for an authenticated delegate only, audited
as a refusal with the task id, the validated head and the comments digest; the
input is not echoed or kept. A decision-bearing owner review (approval, change
request or dismissal) that does not name a valid full commit id is refused as
unavailable live state, never read as a review of another head.

## Consequences

- The owner no longer copies each correction, and the owner still merges.
- A leaked credential can send back an open Frosty PR from the pinned node
  at most once per head, until revoked; it cannot approve or merge, and the
  owner sees each round on the task page and in the audit.
- The delegate's comments steer a coder run. The notice, the review stage,
  the acceptance check and CI limit the harm but do not make the text safe;
  the owner's merge review remains the gate.
- Setup and revocation need shell access to the Frosty host, as the
  one-time passkey setup code does.
- `internal/agentapi` and `internal/mcpserver` still must not import `web`,
  `humanapi` or `passkey`; the shared rules sit in a neutral package.

## Alternatives considered

- **Trust the allowed node alone:** every MCP client on the node would gain
  the power.
- **A caller-supplied delegate name or header:** an assertion, not proof.
- **A request inbox the owner clicks through:** this is today's cost.
- **Forward the owner's passkey session to the agent:** impersonates the
  owner and defeats [ADR-0007](0007-require-a-passkey-for-every-owner-action.md).

## References

- Shapes: [design: Frosty](../design/frosty.md), [guide: Delegate send-back](../delegation.md)
- Amends: [ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md), [ADR-0007](0007-require-a-passkey-for-every-owner-action.md)
- Builds on: [ADR-0006](0006-authenticate-with-tailscale-identity-on-tagged-nodes.md), [ADR-0015](0015-keep-pull-requests-current-by-replaying-the-reviewed-change.md), [ADR-0020](0020-let-the-owner-give-a-stopped-task-one-more-attempt.md), [ADR-0021](0021-make-reviews-converge-and-scope-replay-reviews-to-the-replay.md), [ADR-0024](0024-carry-a-merge-approval-across-a-same-patch-replay.md)
