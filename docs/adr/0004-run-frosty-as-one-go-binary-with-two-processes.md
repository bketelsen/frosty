# 0004 — Run Frosty as one Go binary with two processes

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

The owner wants a simple deployment. Frosty needs to accept deliveries from
GitHub while keeping the keys that can publish code out of the receiver.

## Decision

Build one static Go binary with `CGO_ENABLED=0`. Run two long-lived systemd
services under separate system users.

- `frosty serve` hosts the dashboard and MCP endpoint. It runs the worker
  and owns the SQLite database. It holds the App private keys and client
  secrets, the owner's GitHub refresh tokens and the Stageflow drive token.
- `frosty webhook` receives GitHub deliveries and forwards notices over a
  local Unix socket. Only this process receives the webhook secrets.

Each service has its own Tailscale identity and state. Each unit loads its
own credentials.

## Consequences

- Both services ship together. Frosty needs no Node.js runtime in production.
- A compromise of the receiver does not expose the App keys or database.
- The two services need separate permissions and access to the same socket.

## Alternatives considered

- **Node.js and TypeScript:** This adds a runtime to the Frosty deployment.
- **One process for everything:** The webhook receiver would hold the App
  keys and could publish code.

## References

- Shapes: [design: Frosty](../design/frosty.md)
- Builds on: [ADR-0001](0001-record-architecture-decisions.md)
