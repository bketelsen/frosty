# 0005 — Drive Stageflow as a black-box delivery engine

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

Delivery needs disposable checkouts, acceptance checks, bounded repairs and
independent review. Stages can run model-written shell commands. The owner
needs assurance that the commit Frosty publishes is the one reviewed.

## Decision

The deployment pins the Stageflow engine build and requires a drive token.
The worker calls the Host's `/mcp` endpoint over Streamable HTTP. Frosty
renders embedded YAML templates and sends the pipelines inline with
`start_run`. The approved plan includes a digest of the implementation
and review pipelines.

The worker fetches a bare mirror and streams a Git bundle to
`frosty stagehelper` under `sudo` as the stage account. The helper creates
the checkout under the Host's project root. Frosty gives the stage account
no GitHub credential. Only the worker publishes.

Frosty reads each run's manifest with `get_run` and compares the pipeline
and task with the request. It checks the latest attempt's verification
and completion envelope with `get_stage`. It reads declared review summaries
with `run_files`.

The implementation stage runs the approved acceptance check in a clean
checkout. A different model must approve the candidate. The commit IDs
from the `candidate`, `checked` and `reviewed` checks must agree.

Before initial publication Frosty rechecks the run chain, verdict and attempt
budget. If the Host reports a run missing, Frosty requires a complete stored
receipt for that run.

## Consequences

- The owner and agents use Frosty without access to the drive token.
- The worker and Host need a shared checkout location and a narrow sudo rule.
- Missing evidence or a changed manifest can block publication.

## Alternatives considered

- **Build a runner into Frosty:** This duplicates Stageflow's execution,
  repair and verification machinery.
- **Let stages push:** A stage could publish an unreviewed commit with its
  GitHub credential.

## References

- Shapes: [design: Frosty](../design/frosty.md), [spec: Stageflow integration](../specs/stageflow-integration.md)
- Builds on: [ADR-0004](0004-run-frosty-as-one-go-binary-with-two-processes.md)
