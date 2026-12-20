# 0006 — Authenticate with Tailscale identity on tagged nodes

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

Frosty serves one owner. A server that joins Tailscale under the owner's
login carries that identity until tagged. Any process on that server could
reach the dashboard as the owner.

## Decision

Both Frosty processes join Tailscale through `tsnet`. Each refuses to start
its HTTPS listener if it cannot confirm that its own node is tagged.

Frosty calls `WhoIs` on the remote address of each incoming tailnet request.
It rejects failed or incomplete lookups. The dashboard admits only untagged
devices with the configured owner login. The `/mcp` endpoint applies the
same rule and also requires the device name to be on its allowlist.

Frosty keeps no user accounts or passwords.

## Consequences

- Tagged servers cannot use the dashboard or agent endpoint as the owner.
- A new agent device needs an allowlist entry. Both services depend on
  Tailscale for identity and HTTPS.
- A device identity alone cannot establish who initiated an action.

## Alternatives considered

- **Allow every tailnet peer:** This admits services that run untrusted code.
- **Maintain local accounts:** This adds password management and still
  requires a separate way to restrict access by device.

## References

- Shapes: [design: Frosty](../design/frosty.md)
- Builds on: [ADR-0004](0004-run-frosty-as-one-go-binary-with-two-processes.md)
