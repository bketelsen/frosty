# 0013 — Receive webhooks on a separate node behind Caddy

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

GitHub needs a public destination for deliveries. The dashboard, MCP,
database and publishing credentials must stay private. Deliveries can
arrive more than once or go missing.

## Decision

Caddy exposes only `POST /github/webhook` from GitHub's hook IP ranges.
A daily timer runs `frosty caddy-ips` to refresh the ranges from GitHub's
metadata. Caddy proxies the original body over tailnet HTTPS to the
separate `frosty-hooks` node.

`frosty webhook` checks the caller with `WhoIs` and admits only the
configured proxy node or tag. It selects the App's secret from the hook
target header. It verifies `X-Hub-Signature-256` over the raw body with
HMAC-SHA256 and a constant-time comparison before parsing JSON.

The receiver sends a compact notice over a local Unix socket to
`frosty serve`. The service deduplicates delivery IDs. It can apply PR
head, base and closure notices directly and revoke a stored account link.
Other notices trigger refreshes. The worker also polls GitHub for
installations, watched repositories, CI and base branch changes.

## Consequences

- Missed notices delay updates covered by polling. Merge decisions still
  require fresh GitHub reads.
- The proxy needs current source ranges. The receiver needs its own
  tagged identity and permission to connect to the socket.
- The socket carries state changes, so its access controls matter even
  after signature verification.

## Alternatives considered

- **Expose the main service through Caddy:** Public requests would reach
  the process that holds the App keys.
- **Poll exclusively:** The worker would learn of each change only on
  the next scheduled check.

## References

- Shapes: [design: Frosty](../design/frosty.md)
- Builds on: [ADR-0004](0004-run-frosty-as-one-go-binary-with-two-processes.md), [ADR-0006](0006-authenticate-with-tailscale-identity-on-tagged-nodes.md), [ADR-0008](0008-use-one-github-app-per-account-and-the-owners-token-to-approve.md), [ADR-0009](0009-store-state-in-one-sqlite-database.md)
