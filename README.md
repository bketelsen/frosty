<!-- readme-kind: service -->
# Frosty

[![CI](https://github.com/bketelsen/frosty/actions/workflows/ci.yml/badge.svg)](https://github.com/bketelsen/frosty/actions/workflows/ci.yml)

**Hand work to agents, watch it run, merge what earns it.**

Frosty is a dashboard and MCP server for one person who hands coding work to AI agents. You draft tasks from Claude or Codex, approve them with a passkey, follow them through implementation, checks and review, and approve and merge the pull requests they produce.

**Status:** in production. One owner runs it on a private tailnet.

**Documentation:** [product vision](docs/design/vision.md), [design](docs/design/frosty.md) and [all documents](docs/README.md)

## What it does

- **Takes work from agents.** Claude or Codex drafts tasks and records memory over MCP; no agent can approve, merge or change settings ([design](docs/design/frosty.md)).
- **Runs every task through the same gates.** Stageflow implements it, your acceptance check runs on a clean checkout, and a second model reviews it before anything is published ([Stageflow contract](docs/specs/stageflow-integration.md)).
- **Opens pull requests as a GitHub App.** Each one is a draft with a Conventional Commits title, a bot-authored commit, and Frosty's checks on its head ([design](docs/design/frosty.md)).
- **Calls you when it is ready.** A pull request reaches **Needs you** only when CI on its exact head is green.
- **Lets you decide in one place.** Read the diff, then approve and merge, send it back with comments, or rerun CI; each action needs a passkey and applies only to the head you saw.
- **Keeps pull requests current.** When the base branch moves, Frosty replays the reviewed change, checks and reviews it again, and updates the pull request without losing other people's commits.
- **Remembers.** Findings, plans and typed memories (decisions, principles, goals, questions, aspirations and facts) scoped to the org, groups or repositories, and read-only GitHub inspection, for agents over MCP.
- **Stays on your tailnet.** Tailscale identity says who you are; only the webhook route is public, behind Caddy ([deploy guide](docs/deploy.md)).

## Interface

| Endpoint | What it does |
| --- | --- |
| `https://frosty.<tailnet>.ts.net/` | The dashboard: Needs you, Work, pull requests, memory and settings |
| `POST /mcp` on the same node | MCP for Claude and Codex, from the devices you allow |
| `POST /github/webhook` on the `frosty-hooks` node | GitHub webhooks, signature-checked, from your Caddy machine only |

## Deploy

Frosty runs as two systemd services on the machine that runs the Stageflow Host, each its own tagged node on your tailnet, and a Caddy machine forwards GitHub's webhooks to it over the tailnet. A change reaches production when it merges to `main`: CI publishes a build with signed provenance, and a timer on the server verifies and installs it, as the [deploy guide](docs/deploy.md) describes; the [verification checklist](docs/verification.md) lists the checks that need a real deployment.

## Develop

```sh
mise install   # Go, Node.js and golangci-lint, pinned
make ci        # what CI runs
```

The [develop guide](docs/develop.md) covers building and running a local development server.

## Where to go next

- [AGENTS.md](AGENTS.md): the rules for agents and contributors.
- [docs/README.md](docs/README.md): the decisions, designs, specs and plans.
- [SECURITY.md](SECURITY.md): report a vulnerability privately.
- [LICENSE](LICENSE): MIT.
