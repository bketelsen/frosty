# 0033 — Surface outside pull requests and vet Dependabot updates

- **Status:** Accepted
- **Date:** 2026-12-23

## Context

Frosty's dashboard shows only the PRs it tracks. A PR from a contributor, from
other automation or from Dependabot in a watched repository reaches the owner
only if he looks at GitHub, then asks for an advisory review by hand
([ADR-0019](0019-merge-other-pull-requests-after-an-approving-advisory-review.md)).
The watch loop's snapshot ([design §9.6](../design/frosty.md)) samples
`/issues`, which carries no PR author identity or head SHA, so it cannot tell
whose PR it is or which head a review would cover. Agents may read GitHub but
never approve or merge
([ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)),
and every owner decision needs a passkey
([ADR-0007](0007-require-a-passkey-for-every-owner-action.md)).

## Decision

**Observe in the existing watch loop.** After a successful watch collection of
an enabled watch, the collector reads `GET /pulls?state=open` (read-only
installation token, 100 per page, at most 5 pages) and stores one observation
per open PR: repository, number, author login, author type and ID, draft flag,
head SHA, base SHA, head repository, title, URL, GitHub timestamps and when
Frosty last saw it. There is no new daemon and no new GitHub permission.
Titles and other text are scrubbed before they are stored.

**Whose PR.** A PR is Frosty's own when a `pull_requests` row for the same
repository and number belongs to a task that is not `external`. A task marked
`external` (ADR-0019) is still a PR from outside. A title or a branch prefix
never decides ownership.

**Who wrote it.** From the trusted author record of the pull request list, not
from text: the authentic GitHub Dependabot is the user with login
`dependabot[bot]`, type `Bot` and GitHub user ID 49699333. Any other `Bot` is
"other automation". Everyone else, including a user whose title or branch says
"dependabot", is a contributor. A `dependabot[bot]` PR whose head is in a fork is
shown as Dependabot but is never vetted automatically.

**Partial reads.** A complete read (no further page within the bound, no error)
updates every observation it saw. An observation missing from a complete read
is not assumed closed: Frosty reads that PR (at most 20 per pass) and records
it closed only when GitHub says so. A read that fails or exceeds the page bound
updates what it did see, keeps every other open observation, and marks those
stale, with the scan error, until a later complete read. Check and review state
are not read from the list; the page shows them as unknown rather than guess.

**One automatic advisory review per Dependabot head.** For each open,
non-draft, authentic-Dependabot PR with a fresh observation in an enabled
watched repository that is a saved target, the collector queues one private
advisory review (the same `pr_reviews` row, scheduler and Stageflow pipeline as
`request_pr_review`) with a fixed static focus: read the actual package and
version changes, grouped and transitive updates, manifests against lock files,
runtime and toolchain pins, changes outside dependency files, test evidence and
unknowns; claim no bump is safe because of its author or its semver level; never
run the PR's code. Before queueing, Frosty reads the PR live and refuses unless
number, state, draft flag, author identity and head SHA still match; a moved
head is left for the next watch. A durable ledger row keyed by repository,
number and head, written in the same transaction as the review row, makes the
queue once-only across concurrent polls, restarts, cancellation, failure and
earlier manual reviews of that head (any status). There is no automatic retry:
a head that was ever reviewed is not queued again; a new head is a new key.
Capacity is the existing limit of five queued or running advisory reviews. A
candidate that finds no room is not recorded and is retried by the next watch;
one pass queues at most two per repository, oldest first, so one repository
does not take every slot.

**Showing it.** `/prs` gains "Outside pull requests": contributors first, then
other automation, then Dependabot grouped by repository, each row with
repository, PR, author, draft, head, age and freshness (stale rows are marked
with when they were last confirmed), check and review state or "unknown", a
GitHub link and the matching advisory for that head (older heads are labelled).
The Work page counts them and links there. A review verdict is labelled as an
advisory opinion; the decision path stays the advisory review page with the
owner's passkey (ADR-0019). Other PRs keep the manual review request.

**Out of scope, unchanged.** No approval, merge, comment, label, rerun or CI
dispatch; no MCP tool or schema change; no new decision endpoint; no change to
delegated send-back, the implementation pipeline or workflow-file rules
(ADR-0018).

## Refinements

- An advisory counts as current only for the observed head **and** base, and
  only while the row is confirmed. The owner's decision path (ADR-0019) also
  refuses an advisory whose recorded base differs from the live base. Manual
  review dedup includes the base, so a retargeted PR can be reviewed again; the
  automatic ledger stays once per head.
- A paused watch is scanned for display but never queues a review; the check is
  repeated inside the queueing transaction.
- Repository names compare case-insensitively; watches store them lowercase.
- Due watches are ordered by their latest automatic vet, oldest first, so one
  busy repository cannot keep claiming the free slot. One unreadable candidate
  is skipped (at most 10 live reads per pass). A truncated or interrupted read
  still vets the heads it confirmed; unseen and stale rows are never vetted.
- Read coverage is stored per watch, so a failed or missing read shows on `/prs`
  as incomplete rather than as an empty inbox. Pull discovery runs even when the
  legacy snapshot collection fails. Attention counts only non-owned PRs.

## Consequences

- The owner sees outside PRs on the page he already opens, and Dependabot heads
  arrive with a review already queued or finished.
- Watch collections make up to 5 more GitHub reads per repository per pass, plus
  at most 20 closure checks and a few live revalidations.
- An advisory review of a Dependabot head spends one of the five review slots
  and Stageflow time without the owner asking.
- A failed or cancelled automatic review is not retried; the owner requests a
  manual one.
- Check state is unknown on this page until a later change reads checks.

## Alternatives considered

- **Reuse the `/issues` snapshot:** no author identity or head, so identity and
  dedup would rest on guesses.
- **Classify by title or branch prefix:** trivially spoofed.
- **A separate polling daemon:** a second scheduler and token consumer for data
  the watch loop already fetches.
- **Retry failed automatic reviews:** an unbounded cost loop; the owner can ask.
- **Treat a missing PR as closed:** a failed or truncated read would hide PRs.

## References

- Shapes: [design: Frosty](../design/frosty.md) §9.6 and §11
- Builds on: [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md), [ADR-0018](0018-leave-workflow-changes-to-people.md), [ADR-0019](0019-merge-other-pull-requests-after-an-approving-advisory-review.md)
