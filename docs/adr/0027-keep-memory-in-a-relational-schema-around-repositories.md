# 0027 — Keep memory in a relational schema around repositories

- **Status:** Accepted
- **Date:** 2026-12-21

## Context

Frosty's memory began inside Stageflow as a loose graph. A repository was free text in twelve tables, notes carried a free-text `scope`, and links were pairs of strings that nothing checked. There were no groups of repositories and no memory that applies to the whole organization.

The owner wants Frosty to feed the delivery engine the right work at the right time. That needs memory a chief of staff can rely on:
- each repository's purpose, criticality, lifecycle and priority, set by the owner;
- groups of repositories (GUI apps, Go apps), where a repository can be in several;
- memories at three levels (organization, group, repository), in front of whoever plans work for a repository;
- a history that shows when a direction keeps changing.

## Decision

Memory is a relational schema with real foreign keys, built in phases.

1. **Repositories are the hub** (migration 0017). `repositories.full_name` is the key, and every table that names a repository references it. `webhook_deliveries` is the exception: it's a log of whatever arrived. A write that names an unregistered repository registers it with unset attributes instead of failing. Every migration run is preceded by an automatic backup of the database.
2. **The owner sets the attributes.** Purpose is free text. Criticality, lifecycle and priority take only the values in their lookup tables. The owner adds repositories and edits attributes and groups on the dashboard (§11.6 of the design). Like lowering a limit, this needs no passkey: it changes nothing that runs or ships. Each change writes an `events` row. Agents read attributes and groups with `get_repository`, and no MCP tool sets them.
3. **Groups** (migration 0019) are many-to-many with repositories.
4. **Typed memories** (migration 0020): decision, principle, goal, question, aspiration and fact. Each memory has scope rows for the org, groups or repositories; an org scope stands alone, and every memory has at least one scope. A memory is never deleted: it is retired, superseded by another memory, or promoted to an initiative. Decisions, principles and goals are recorded only from the owner's own words. The store answers "what applies to this repository?" with each memory's routes. Memories replace notes, and the MCP tools move to them, in one later change, so nothing writes to two places in between.
5. **Next phases:**
   - scope rows on findings and initiatives;
   - milestone dependencies as rows, which replace `links`.

## Consequences

- Queries can join on repositories, and the database enforces that names agree. Typed relations replace unchecked strings.
- Adding a constraint to an existing SQLite table means rebuilding it, so these migrations are larger and run with foreign keys off. The automatic pre-migration backup and the manual restore in docs/deploy.md §10 cover a failed deploy.
- A repository renamed on GitHub keeps its old name in Frosty until a deliberate migration renames it. Approved plans are never rewritten.
- Attributes start unset for every repository, and they stay unset until the owner fills them in. Nothing infers them.
- Agents can't correct a wrong attribute. They record a finding, and the owner changes it.

## Alternatives considered

- **One migration for everything:** a single huge change across the delivery tables, too large to review as one task, and the engine is down if any step is wrong.
- **New memory tables next to unchecked text:** less risk, but repository names would live in two places with nothing tying them together.
- **A polymorphic scope (`scope` plus `target_id`):** no foreign key can protect a key that points at different tables. Scope rows use one nullable reference column per kind instead.

## References

- Shapes: [design/frosty.md](../design/frosty.md) (§11.6 Repositories, §12 MCP surface)
- Builds on: [ADR-0009](0009-store-state-in-one-sqlite-database.md), [ADR-0007](0007-require-a-passkey-for-every-owner-action.md), [ADR-0011](0011-give-agents-drafting-memory-and-read-only-github-over-mcp.md)
