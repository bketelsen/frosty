# 0018 — Leave workflow changes to people

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

GitHub refuses a push from a GitHub App that creates, changes or deletes a
file under `.github/workflows` unless the App has the Workflows permission.
Frosty's Apps do not have it, so a task whose change touches a workflow was
refused at publish, after implementation and the independent review had spent
its budget. A batch of five tasks that each added a workflow went that way:
four were refused at publish and one used up its attempts.

GitHub checks the account or App that pushes, not the commit author, which is
free text. Push rulesets, which can restrict file paths and name accounts
that may bypass the restriction, are available only for private and internal
repositories. Every current target repository is public. The Workflows
permission applies to every repository an App installation covers.

A Frosty PR branch lives in the target repository. GitHub runs that branch's
own version of any workflow it changes, before anyone reviews it. Such a run
can read every secret the repository can see and can ask for a write token.
Several target repositories have secrets of their own, and the owner's
organization shares signing secrets with all of its repositories. The owner's
approval and merge decide what reaches `main`, not what runs before.

## Decision

Frosty's Apps keep no Workflows permission, and Frosty does not publish
workflow changes. People make them: the owner or the account they use for
machine-generated work.

The implement pipeline already lists the candidate's changes with
`git diff --name-status` against the approved base. Frosty records the paths
under `.github/workflows` from that list in the implementation receipt,
counting both sides of a rename and deletions. When there are any, the task
ends in `publish_refused` before the review stage, with a reason naming the
first file and how many more. The refusal GitHub gives at publish stays as a
backstop. Frosty's MCP instructions tell the drafting session that Frosty
does not change workflow files.

## Consequences

- A task that touches a workflow costs one implementation run, not a review
  and a refused publish.
- No unreviewed workflow from a Frosty branch can read a repository's secrets.
- Changes that need a workflow edit are split: Frosty does the code, and a
  person makes the workflow change, for example after the code lands.
- A receipt saved before this change has no workflow list. Such a task is
  still caught by GitHub's refusal at publish.

## Alternatives considered

- **Grant the Workflows permission and rely on the owner's passkey approval:**
  an approved plan says nothing about what the generated workflow does, and it
  runs with the repository's secrets before review. Acceptable only after the
  secrets move into environments that only `main` or release tags can use.
- **Publish workflow-touching PRs from forks owned by the machine account:**
  GitHub gives runs for PRs from forks no secrets and a read-only token, so
  this is the safe way for Frosty to make these changes. It needs cross-repo
  publishing, updates and merges and another App installation. Deferred until
  workflow changes are common enough to justify it.
- **Restrict by commit author:** GitHub cannot enforce it; the author is free
  text.

## References

- Shapes: [design/frosty.md](../design/frosty.md) §7.4
- Builds on: [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)
