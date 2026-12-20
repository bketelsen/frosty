# 0008 — Use one GitHub App per account and the owner's token to approve

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

Frosty publishes to selected repositories in an organization and in the
owner's personal account. A private GitHub App can only be installed on
its own account. GitHub must attribute reviews and merges to the owner.

## Decision

Use one private App for each account. Both Apps share a webhook URL and
have separate webhook secrets. Frosty looks up the App and installation
for each repository and requests short-lived installation tokens by job.

- Read-only tokens cover contents, issues, pull requests, actions, checks,
  commit statuses and metadata for one repository. Frosty reads public
  repositories anonymously where no App is installed.
- Publication requests write access to `contents`, `pull_requests` and
  `checks` on one repository. Neither App requests `workflows`.
- An approved rerun uses a separate token with `actions: write` on one
  repository.

The owner links a GitHub account to each App through OAuth. Frosty checks
the login and uses that App's user token to approve, mark ready and merge.
The App bot publishes the work and never approves it.

## Consequences

- A read token cannot publish. A publish token cannot rerun jobs.
- The owner manages two sets of keys and two account links. An expired
  or revoked link can block approval and merge.
- Frosty keeps access tokens in memory and stores refresh tokens in SQLite.
  Backups therefore contain credentials.

## Alternatives considered

- **Personal access token:** Automated publication would use the owner's
  identity and share authority across jobs.
- **Machine user:** This adds another account and credentials to manage
  without providing a separate App identity for each account.

## References

- Shapes: [design: Frosty](../design/frosty.md), [spec: Stageflow integration](../specs/stageflow-integration.md)
- Builds on: [ADR-0004](0004-run-frosty-as-one-go-binary-with-two-processes.md), [ADR-0007](0007-require-a-passkey-for-every-owner-action.md)
- Extended by: [ADR-0019](0019-merge-other-pull-requests-after-an-approving-advisory-review.md)
