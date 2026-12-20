# Agent-ready repository

Living document. Rationale: [ADR-0001](../adr/0001-record-architecture-decisions.md), [ADR-0002](../adr/0002-agent-portable-instruction-surface.md), [ADR-0003](../adr/0003-verify-gate-risk-paths-and-corrections.md), [core ADR-0081](https://github.com/frostyard/core/blob/main/docs/adr/0081-store-each-correction-in-a-file-of-its-own.md).  
Contracts: [repository baseline spec](https://github.com/frostyard/core/blob/main/docs/specs/repository-baseline.md), [README spec](https://github.com/frostyard/core/blob/main/docs/specs/readme.md).

## Overview

This repository uses the structure of [bketelsen/agentic-template](https://github.com/bketelsen/agentic-template): a portable instruction surface, category-based documentation, reusable skills, a verification gate and a corrections loop, for work that LLM agents build and maintain. The structure is extracted from [bespoke](https://github.com/bketelsen/bespoke), where it has held up across coding agents. In the template itself, this structure is the whole content: it has no application code. A repository made from the template keeps this document and updates it in place when its own structure changes, as it does for every design document.

## Design

Agents succeed when the repository answers their questions before they ask:

- **One law, every agent.** `AGENTS.md` is the canonical instruction file; `CLAUDE.md`, `GEMINI.md`, `.cursorrules`, and `.github/copilot-instructions.md` are symlinks to it, so Claude Code, Copilot, Gemini, Cursor, and whatever comes next all read the same rules. Skills live once in `.agents/skills/` (`.claude/skills` is a symlink). No drift, ever.
- **Docs split by the question they answer.** `docs/adr/` (why — immutable), `docs/design/` (how — living), `docs/specs/` (what exactly — testable contracts), `docs/plans/` (when — phases with "Done when" outcomes). An agent that needs rationale, mechanism, contract, or sequence knows exactly where to look — and where to write.
- **Templates as enforcement.** Every category has a `TEMPLATE.md`; every new doc starts from it. Structure you don't have to think about is structure that stays consistent.
- **Mandatory cross-linking.** ADRs link the designs they shape; designs link their ADRs, specs, and roadmap phase; specs link back. A doc without its links is defined as incomplete, so the graph stays navigable from any entry point.
- **Live conventions only.** AGENTS.md's code-conventions section describes the code *as it is* — rules graduate in when the enforcing code lands. Agents following stale rules produce broken work; this structure makes stale rules a category error.
- **Skills over improvisation.** Multi-step procedures that repeat become `.agents/skills/<name>/SKILL.md` files with a frontmatter description agents can select on. Explaining a procedure twice means it should become a skill.
- **A verify gate protects the template.** `make verify` checks the canonical surfaces, documentation index, risk paths, action pins, corrections inbox, root README and vendored copies. The risk-path list gives every path a level, and the caller labels pull requests with it; the corrections inbox turns blocking reviews into guards.

**Layout.** The parts that the template brings are:

| Path | What it is |
| --- | --- |
| `AGENTS.md` | Canonical agent instructions (the law) |
| `CLAUDE.md` → `AGENTS.md` | Symlink for Claude Code |
| `GEMINI.md` → `AGENTS.md` | Symlink for Gemini CLI |
| `.cursorrules` → `AGENTS.md` | Symlink for Cursor |
| `.github/copilot-instructions.md` → `AGENTS.md` | Symlink for Copilot |
| `.agents/skills/` | Canonical skills; copy `SKILL.template.md` to start one |
| `.claude/skills` → `.agents/skills` | Symlink |
| `docs/README.md` | Taxonomy and index; every doc gets a line |
| `docs/org-adrs.md` | Core ADRs that bind this repository |
| `docs/adr/` | Immutable decisions; why; also `TEMPLATE.md` |
| `docs/design/` | Living architecture documents; how; also `TEMPLATE.md` |
| `docs/specs/` | Testable contracts; what; also `TEMPLATE.md` |
| `docs/plans/` | Phased plans; when; also `TEMPLATE.md` |
| `Makefile` | Verify, check and CI triad |
| `mise.toml`, `mise.lock` | Tool pins; `mise install` provisions them |
| `LICENSE` | MIT license text |
| `SECURITY.md` | Private vulnerability reporting |
| `scripts/` | Template and corrections gates |
| `scripts/lib/risk-paths.mjs` | Pinned risk-path validator, matcher and levels |
| `scripts/lib/check-readme.mjs` | Pinned core README checker: baseline B17, rules R1 to R12 |
| `scripts/check-template.mjs` | Template verification entry point |
| `scripts/check-corrections.mjs` | Pinned corrections gate: 1 file for each record |
| `test/` | Node.js test fixtures and gate tests |
| `addons/` | Optional extras that run only after install: [changelog fragments](../../addons/changelog/README.md) |
| `.memory/` | Corrections inbox: 1 file for each record in `.memory/corrections/` |
| `.github/risk-paths.json` | High-risk repository paths, with a level for each |
| `.github/dependabot.yml` | Dependency update configuration |
| `.github/pull_request_template.md` | Risk tier and verification checklist |
| `.github/workflows/` | CI and PR triage caller workflows |

Frosty adds its own parts:

| Path | What it is |
| --- | --- |
| `cmd/frosty/` | The single binary's subcommands: `serve`, `webhook`, `stagehelper`, `app-setup`, `backup`, `caddy-ips` |
| `internal/` | One package per concern; see [design: Frosty](frosty.md) |
| `deploy/` | systemd units, the sudoers rule, the Stageflow drop-in and an example tailnet policy |
| `.golangci.yml` | golangci-lint configuration; `make verify` runs it |
| `docs/develop.md`, `docs/deploy.md`, `docs/verification.md` | Guides: build and run locally, deploy, check a real deployment |

## Operational notes

`mise install` provisions the pinned Node.js and golangci-lint, and Go from `go.mod`. The template part of `make verify` (`make template`) needs only Node.js 22 or later and `make`; it uses no package manager, `package.json`, install step or third-party dependency. The Go part runs `gofmt`, `go vet`, golangci-lint, the tests and a static build. Symlinks require Linux or macOS, or `core.symlinks=true` on Windows. GitHub's web renderer shows a symlink as its target path; this is cosmetic only.

`make verify` (also run by `make check` and `make ci`) checks root `README.md` against baseline B17, rules R1 to R12 of the [core README spec](https://github.com/frostyard/core/blob/main/docs/specs/readme.md). It runs an unchanged, hash-pinned copy of core's JavaScript checker in `scripts/lib/check-readme.mjs`; rule failures include the core rule ID and message. Copy the checker from core and update its source and hash in `scripts/check-template.mjs` to adopt a contract change. Subdirectory READMEs are outside B17.

The verify gate also checks canonical surfaces, the documentation index, risk paths, the corrections inbox and vendored copies. Its `action-pins` check reads every `uses:` line in `.github/workflows/` and `.github/actions/**/action.y{a,}ml` without a YAML library (ADR-0003): each external ref is a full commit SHA with a `# vX.Y.Z` or `# vX.Y` comment, each action has 1 SHA, and a `uses:` line it cannot read fails ([core ADR-0090](https://github.com/frostyard/core/blob/main/docs/adr/0090-scope-action-pins-and-check-them-repository-wide.md)). No test holds a live action SHA, so a Dependabot bump that keeps these properties passes ([core ADR-0088](https://github.com/frostyard/core/blob/main/docs/adr/0088-read-the-action-pin-in-workflow-tests-never-hard-code-it.md)). A pull request that touches `.github/risk-paths.json` gets 1 level label, and `risk:high` at L1 or L2; core takes the level from the matched globs, `default_level` and the org floors, and it never lowers a level label that the pull request already has. The same caller removes `ready-for-human` when the head moves after the label. Blocking reviews become targeted tests or `AGENTS.md` rules with a corrections record file.

## References

- Rationale: [ADR-0001](../adr/0001-record-architecture-decisions.md), [ADR-0002](../adr/0002-agent-portable-instruction-surface.md), [ADR-0003](../adr/0003-verify-gate-risk-paths-and-corrections.md), [core ADR-0081](https://github.com/frostyard/core/blob/main/docs/adr/0081-store-each-correction-in-a-file-of-its-own.md)
- Contracts: [repository baseline spec](https://github.com/frostyard/core/blob/main/docs/specs/repository-baseline.md), [README spec](https://github.com/frostyard/core/blob/main/docs/specs/readme.md)
