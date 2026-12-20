# 0014 — Title commits and pull requests with the approved Conventional Commits header

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

The owner reviews a plan before a candidate exists. The published change
needs a recognizable title and a Git identity tied to the repository's App.

## Decision

Frosty requires a single-line Conventional Commits header of at most 72
characters when saving a draft and submitting a batch. The title cannot
end in a period. The plan includes the title, so changing it changes the
plan fingerprint and the batch fingerprint.

Frosty shell-quotes the approved title in the pipeline's `git commit-tree`
command. The publisher uses the same title when opening the draft PR.
For stored plans without a title, the commit message defaults to
`Frosty delivery candidate` and the PR title to `Frosty: <name>`.

Frosty resolves the installed App's bot name, `<slug>[bot]`, and its GitHub
noreply email. It passes both to Stageflow in `task.git_identity`.
Stageflow uses that identity for both author and committer.

For a squash merge of a titled task, Frosty sends `commitHeadline`
`<title> (#N)` and an empty `commitBody` with the merge. GitHub's default
squash message would add a `Co-authored-by` trailer for each commit author
other than the person merging, including the App bot. Merge and rebase
methods, and tasks without a title, keep GitHub's message.

## Consequences

- The owner sees the candidate message and initial PR title before work
  starts. Changing the plan title requires a new batch approval.
- A failed bot lookup blocks dispatch. The Host's default Git identity
  cannot silently replace the App bot.
- A squash commit on the base branch is exactly `<title> (#N)`, with no
  body and no trailers. Its headline uses the approved title, even if the
  PR title was edited on GitHub.

## Alternatives considered

- **Generate the title at publication:** The owner would approve a plan
  without seeing the message used for the commit and PR.
- **Use the stage account's Git identity:** Attribution would depend on
  local Git configuration instead of the installed App.

## References

- Shapes: [design: Frosty](../design/frosty.md), [spec: Stageflow integration](../specs/stageflow-integration.md)
- Builds on: [ADR-0005](0005-drive-stageflow-as-a-black-box-delivery-engine.md), [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md), [ADR-0012](0012-merge-only-after-a-head-bound-approval-and-green-checks.md)
- Extended by: [ADR-0019](0019-merge-other-pull-requests-after-an-approving-advisory-review.md)
