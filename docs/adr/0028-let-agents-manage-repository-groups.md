# 0028 — Let agents manage repository groups

- **Status:** Accepted
- **Date:** 2026-12-21

## Context

[ADR-0027](0027-keep-memory-in-a-relational-schema-around-repositories.md) made groups of repositories owner-only: the owner adds them on the dashboard, and no MCP tool sets them. Typed memories can be scoped to a group, so a group decides which repositories a memory applies to. With 40 or so repositories, keeping groups current by hand would leave the owner doing bookkeeping that his chief of staff (an agent) can do from conversation.

On 2026-12-21 the owner decided that agents should be able to create groups and set their members.

## Decision

Agents manage groups over MCP:
- `list_groups` lists groups with their members;
- `save_group` creates a group or changes its title and purpose;
- `set_group_members` replaces a group's members. A repository Frosty hasn't seen is registered with unset attributes, as other agent writes do.

Both record an `events` row, as the dashboard's group changes do. A repository's purpose, criticality, lifecycle and priority stay owner-only: no MCP tool sets them.

This supersedes the part of ADR-0027 that says no MCP tool sets groups. The rest of ADR-0027 stands.

## Consequences

- An agent can group repositories as it learns about them, and scope memories to those groups.
- A wrong grouping makes a memory apply to the wrong repositories. The owner sees each change in the activity log and on `/repos`, and can correct it there.
- Groups still start empty; nothing infers them.

## Alternatives considered

- **Keep groups owner-only:** safer against a careless agent, but every new repository or regrouping waits for the owner to open the dashboard.
- **Let agents set every attribute:** criticality, lifecycle and priority express the owner's judgment about where effort goes, so they stay his.

## References

- Shapes: [design/frosty.md](../design/frosty.md) (§11.6 Repositories, §12 MCP surface)
- Builds on: [ADR-0027](0027-keep-memory-in-a-relational-schema-around-repositories.md), [ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)
