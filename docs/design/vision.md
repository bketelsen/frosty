# Product vision

Status: Approved by the owner on 2026-12-19

## Who it serves

One owner who hands coding work to AI agents across their own repositories and
an organization's. They talk to agents in Claude or Codex, not in Frosty. They
want to ask for work, have it done without supervising each step, and spend
their own time only on decisions: which work runs, and which pull requests
merge.

## What they should be able to do

- Ask for work from an agent session and have it happen: the agent drafts the
  tasks, the owner approves the batch, and a fixed pipeline does the rest. How
  the pipeline runs is not the owner's concern.
- Open one dashboard, never the pipeline engine, and see everything that
  matters: the work queue, a progress bar for each running task, the pull
  requests that came out of it with links, and what Frosty remembers about each
  repository.
- Act on what they see in the same place: read a pull request's diff, approve
  and merge it, send it back with comments, or rerun its checks. A dashboard
  that only shows tables, with no action buttons, misses the point.
- Give agents the same view over MCP: the status of work they submitted and
  the whole memory layer, including GitHub inspection, so an agent session can
  plan, submit and follow work without the owner relaying it.
- Trust what lands: machine-written work comes from a bot account, approvals
  and merges come from the owner's own account, and the history on `main`
  reads like the owner's: Conventional Commits titles, no co-author lines.

## Scope

Agreed:

- **In:** the dashboard, MCP for agents, the memory layer and GitHub
  inspection, driving Stageflow, and publishing, approving and merging pull
  requests through GitHub Apps.
- **Out:** a chat interface (Claude and Codex are the chat front ends);
  more than one user; Stageflow's own pipeline engine, which Frosty treats as
  a black box.

Open questions for the owner: none recorded yet.

## References

- Approved by the owner on 2026-12-19, in the conversation that adopted the
  repository template.
- [Design: Frosty](frosty.md)
- [Roadmap](../plans/roadmap.md)
