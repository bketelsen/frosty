# 0017 — Deploy main from a verified rolling dev release

- **Status:** Accepted
- **Date:** 2026-12-20

## Context

Frosty can deliver changes to its own repository. A merged change is only
useful once the server runs it, and a person copying a binary after each merge
is the step that gets skipped. The server holds the GitHub App private keys,
the owner's refresh tokens and the Stageflow drive token, so whatever it
installs runs with all of them.

The repository's GitHub App has `contents: write` on the repository it
publishes to. Frosty's own repository is one of them, so that App can create
releases and upload assets. A release asset alone therefore does not show
that CI built it from `main`. GitHub build-provenance attestations do: a
workflow signs them through GitHub's OIDC identity, and no token can forge
one.

frostyard/core publishes rolling builds as one `dev` prerelease, built only
from a commit whose tests passed (core ADR-0012, ADR-0034), and its consumers
verify build provenance before installing (core ADR-0082). The server has
`gh`, and GitHub serves attestations for public repositories without
authentication.

## Decision

- **Build:** the CI workflow's `release` job runs after `verify` passes on a
  push to `main`. It builds the static Linux binary with the commit in
  `frosty version`, attests its build provenance, and replaces the rolling
  `dev` prerelease with the binary and its checksum, targeting the commit.
  The job runs in the push's own workflow run, so the attestation names the
  commit it built. The workflow's concurrency group cancels a superseded
  run, and the newest run publishes the whole release again.
- **Install:** on the server, `frosty-update.timer` runs `frosty-update` as
  root every five minutes. When the release targets a commit other than the
  installed one, the script downloads the binary and fetches its attestation
  bundle from the public API. It runs
  `gh attestation verify --bundle` offline, requiring the repository's
  `.github/workflows/ci.yml` on `refs/heads/main` as the signer and a
  GitHub-hosted runner. It reads the
  commit from the verified provenance, and installs only when that commit is
  the release target and is ahead of the installed commit.
- **Restart:** it keeps the previous binary, replaces `/usr/local/bin/frosty`
  atomically, and restarts `frosty-serve` and `frosty-webhook`. If either is
  not active 20 seconds later, it puts the previous binary back, restarts
  both again, and records the commit so that it is not tried again.

## Consequences

- A change reaches the server within about five minutes of its release job,
  with no credentials on the server for GitHub and no inbound access for CI.
- An asset that CI on `main` did not build is refused, including one
  uploaded with the App's token or by hand. The integrity of `main` still
  matters: anything merged to `main` is installed.
- The server never moves to an older or unrelated commit, so a manual
  downgrade needs the timer stopped first.
- A restart interrupts running work the way any restart does; Frosty resumes
  it ([ADR-0005](0005-drive-stageflow-as-a-black-box-delivery-engine.md)).
- Rolling back the binary does not roll back a database migration that the
  new binary applied. A failed rollback leaves the services down, and the
  journal of `frosty-update` says why.
- Each check costs one unauthenticated API request when nothing changed,
  within GitHub's limit of 60 an hour per address.

## Alternatives considered

- **GoReleaser with svu tags:** Frosty has no versioned releases, and one
  rolling build needs neither a version scheme nor a release tool.
- **A separate release workflow started by `workflow_run`:** its
  attestation names the default branch's newest commit at the time it runs,
  which can differ from the commit it builds.
- **Pushing from CI to the server:** CI would need a credential and network
  access to the server.
- **Installing the asset after a checksum check:** the checksum comes from
  the same release as the asset, so it shows only that the download is
  complete.

## References

- Shapes: [design: Frosty](../design/frosty.md)
- Builds on: [ADR-0004](0004-run-frosty-as-one-go-binary-with-two-processes.md), [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [core ADR-0012](https://github.com/frostyard/core/blob/main/docs/adr/0012-svu-versioning-and-rolling-dev-prerelease.md), [core ADR-0082](https://github.com/frostyard/core/blob/main/docs/adr/0082-verify-the-build-provenance-of-omarchy-apps.md)
