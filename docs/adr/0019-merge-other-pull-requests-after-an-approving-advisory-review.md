# 0019 — Merge other pull requests after an approving advisory review

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

Frosty approves and merges only the pull requests it created. A dependency
bump from Dependabot, or a PR from another author, in a repository that is
a Frosty target has to be approved and merged on GitHub, away from the place
where the owner already reads Frosty's private advisory review of it
(`request_pr_review`, design §9.6).

The approval and merge rules were written for Frosty's own PRs: a passkey
assertion bound to what the owner saw ([ADR-0007](0007-require-a-passkey-for-every-owner-action.md)),
the owner's user token ([ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md)),
and a merge wait that checks the exact head and the required checks, then
merges with `expectedHeadOid` ([ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md)).
Those rules, the merge wait and the PR records are keyed by task. A PR from
elsewhere has no task. An advisory review is an opinion of an agent, and
agents must never approve or merge ([ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)).

## Decision

The owner decided on 2026-12-20: the owner may approve, and approve and
merge, a PR that Frosty did not create, only after an advisory review of the
same head approved it, with the same merge rules as Frosty's own PRs.

**Eligible.** The PR is open, in a repository that is a saved Frosty target,
from a branch in that repository or from a fork, and an advisory review of it
has finished with verdict `approve` and a head SHA equal to the PR's current
head on GitHub. Checks must be green on that head, by the rules the CI
watcher applies to Frosty's PRs. A new commit makes the PR ineligible until
a new review approves the new head. A review with any other verdict, or one
that has not finished, never makes a PR eligible.

**Where.** The advisory review page `/pr-reviews/{id}` has the action bar of
a Frosty PR page: "Approve as <login> 🔑" and "Approve and merge 🔑", with
the statement that the actions apply only to the head shown. The review
only decides who is eligible. It is never an approval itself. The owner's
passkey assertion is, and it is bound to the head, as before.

**How.** There is one approval and merge path. Frosty tracks the PR in a
task row marked `external`, in `your_review` with passed checks at the
reviewed head, and then `internal/humanapi` runs the same code as for its
own PRs: the passkey-bound action, the audit row, the user token, marking
ready, the merge wait and the checks in `internal/ci/merge.go`, and the merge
with `expectedHeadOid`. The `external` flag keeps such a task out of every
Frosty-only behaviour: it is never run, replayed, updated, sent back or
labelled `ready-for-human`. The branch is never pushed to. The base recorded
for the task is the PR's merge base, as the base a Frosty plan records.

**One door.** Such a task is decided only from its advisory review page. The
regular PR page offers no action for it, and `ApprovePR`, `ApproveAndMerge`
and `PRPreview` refuse it, so the review, workflow-file and base checks
cannot be skipped once the PR is tracked. The review path passes the base tip
it checked to the shared action, which refuses if the base is not that tip
when the approval is applied; the merge wait records that same tip.

**Workflow files.** When the PR changes any file under `.github/workflows/`,
including either side of a rename, Frosty does not offer "Approve and
merge". The page says the merge has to happen on GitHub, because neither
Frosty App has the `workflows` permission
([ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md),
[ADR-0018](0018-leave-workflow-changes-to-people.md)). A changed-file list
too long to check counts the same. "Approve" alone may still be offered.

**Squash headline.** [ADR-0014](0014-title-commits-and-pull-requests-with-the-approved-conventional-commits-header.md)
sends the approved task title as the headline. A PR from elsewhere has no
approved title, so the merge uses the PR's own title as GitHub shows it when
the owner approves, with GitHub's ` (#N)` suffix and an empty body. The title
is untrusted text: it is scrubbed and put on one line. It is not required to
be a Conventional Commits header, so a repository that wants one enforces it
on the PR. Merge and rebase methods keep GitHub's message.

**Agents.** No MCP tool and no `agentapi` call approves or merges, for these
PRs either.

## Consequences

- The owner can clear a Dependabot bump from the page where they read the
  review, with the same guarantees as for Frosty's own PRs.
- One path means one set of rules to review: a fix to the merge wait applies
  to both.
- An advisory review gains weight: an `approve` verdict now unlocks an
  owner action, though it never acts alone. A review reads untrusted PR
  content; the owner's passkey and the diff on GitHub remain the control.
- The dashboard has a task for a PR Frosty did not make. It appears in the
  PR list and in the Work page like any tracked PR; tests and code that list
  tasks have to expect `external` ones.
- A squash commit for such a PR carries a title Frosty did not approve.
- A bump that edits a workflow cannot be merged from Frosty until the
  `workflows` permission question is reopened.

## Alternatives considered

- **A second approval and merge path keyed by PR:** duplicates rules that
  ADR-0012 fixed after a security review, and invites them to drift.
- **Let the advisory review verdict approve for the owner:** an agent
  decision would approve a merge, which ADR-0011 forbids.
- **Approve without a review of the same head:** a new commit would reach
  the merge unseen by anyone.
- **Grant the `workflows` permission to merge workflow bumps:** see
  ADR-0018; the secrets exposure is the reason it was refused.

## References

- Shapes: [design: Frosty](../design/frosty.md) §9.6, §10 and §11.2
- Builds on: [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md), [ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md), [ADR-0014](0014-title-commits-and-pull-requests-with-the-approved-conventional-commits-header.md), [ADR-0018](0018-leave-workflow-changes-to-people.md)
