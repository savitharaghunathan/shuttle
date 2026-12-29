# Workflow evaluation

Shuttle has a versioned fixture set for comparing workflow outcomes. It covers a bug fix, feature, refactor, failing test, and request that should stop for clarification.

```mermaid
flowchart LR
    FIX["Pinned fixture set"] --> EXEC["Executor"]
    EXEC --> FAST["fast-pr<br/>isolated workspace"]
    EXEC --> SDLC["full-sdlc<br/>isolated workspace"]
    FAST --> RECORDS["JSONL records<br/>successes + failures"]
    SDLC --> RECORDS
    RECORDS --> REPORT["shuttle eval report"]
    REPORT --> METRICS["acceptance, repair,<br/>time, cost, failures"]
```

```bash
shuttle eval fixtures
shuttle eval report results.jsonl
```

`fixtures` prints the pinned fixture manifest. `report` reads one JSON object per line and summarizes at least two workflows over the same fixture/version/revision set. It rejects mismatched fixture sets and records that enabled publication.

## What a report counts

Reports keep every attempted fixture in the denominator, including failures. They include:

- accepted runs and accepted runs without human repair
- first-pass success
- intervention count and fraction of runs with interventions
- repair attempts and median active time
- known cost and cost per accepted change when usage is available
- unknown-cost count and per-fixture failures

Approval waits are separate from active execution in run usage. Leave `cost_usd` null when a worker cannot report usage; do not fill unknown values with zero.

## Record format

Each line is one fixture attempt group. Keep the starting revision, workflow, model, budget, attempt count, acceptance outcome, and publication setting with the result:

```json
{"fixture_id":"bug-fix","fixture_version":1,"starting_revision":"fixture-v1","agent":"fake","model":"deterministic","workflow":"fast-pr","budget":4,"attempts":1,"accepted":true,"human_repair":false,"interventions":0,"active_seconds":12,"cost_usd":null,"publication":false}
```

Keep failed and abandoned attempts as records with `accepted: false` and a useful `failure` value. To compare workflows, use identical fixtures, revisions, and budgets. Do not publish from an evaluation workspace.

## Current scope

The checked-in pipeline comparison uses deterministic fake workers in isolated temporary workspaces. It verifies fixture plumbing and workflow behavior; its acceptance and timing results do not measure real agent quality.

The Go package exposes `eval.Compare` for an `eval.Executor` that runs fixtures through named workflows. There is no CLI command that launches live model comparisons. A paid or networked executor must use `CompareWithOptions` with explicit opt-in, must use isolated workspaces, and must keep publication disabled. The CLI currently prints fixtures and reports records produced elsewhere.

The built-in fixtures use the sentinel revision `fixture-v1`; they are not complete real-repository benchmark workspaces. A meaningful live comparison needs pinned starter repositories and independent acceptance checks for each task. See the [evaluation implementation plan](../plans/2026-12-28-repeatable-agent-evaluation.md).
