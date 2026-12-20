# 0010 — Render the dashboard on the server with Datastar

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

The owner needs to see progress and incoming decisions while work runs.
The dashboard must ship with the Go binary and show when a PR has changed
during review.

## Decision

Go handlers render HTML with `html/template`. The binary embeds templates,
CSS, Datastar and the browser code for passkeys. There is no separate
front-end build or client application framework.

Work, Memory and individual PR pages each open a Datastar server-sent
events stream. The server listens for store changes and sends HTML patches
for Work and Memory. Work also refreshes on a timer. The PR stream directs
the browser to reload when the PR state or head changes.

## Consequences

- The first response contains the page. The server uses the same templates
  for live fragments.
- Each open live page holds a connection. A broken stream can leave the
  displayed state stale until the browser reconnects or reloads.
- Updating embedded assets requires rebuilding the binary.

## Alternatives considered

- **htmx:** Live patches would require separate event-stream wiring.
  The owner prefers Datastar's built-in support.
- **Single-page application:** This adds a client rendering layer and a
  second place to manage the state of the queue.

## References

- Shapes: [design: Frosty](../design/frosty.md)
- Builds on: [ADR-0004](0004-run-frosty-as-one-go-binary-with-two-processes.md), [ADR-0009](0009-store-state-in-one-sqlite-database.md)
