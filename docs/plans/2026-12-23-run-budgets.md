# Run Budgets Implementation Plan

**Goal:** Enforce per-run active-time, agent invocation, repair-run, and estimated-cost limits; persist attempt usage; expose budget state consistently through CLI and API.

**Design:** [Run Budgets and Usage](../specs/2026-12-23-run-budget-design.md)

## Work sequence

1. Add configuration types/defaults, validation, and migration-safe persisted budget groups/counters.
2. Add durable worker attempt records and optional usage metadata to worker results.
3. Reserve invocation/repair budget atomically before dispatch; enforce active-time deadline through the worker context and record approval wait separately.
4. Preserve budget identity and consumed amounts across process recovery and child retries.
5. Expose configured, used, remaining, and stop-reason fields in CLI status and API/OpenAPI.
6. Add deterministic tests for limits, concurrency, restart/retry continuity, fake clock durations, approval waits, and known/unknown usage.
7. Run targeted tests, race tests for concurrent budget reservation, `make verify`, and independent review against issue #30.

## Acceptance checklist

- [x] Limits persist across restarts, resume, stage retries, and child retry runs.
- [x] Agent calls cannot exceed the configured invocation or repair limit, including concurrent dispatch.
- [x] Active worker time excludes approval wait; cancellation at the budget boundary is recorded.
- [x] Unknown usage is explicit; a configured cost ceiling cannot be bypassed by an unmeasurable worker.
- [x] CLI and API expose remaining budget and a clear stop reason.
- [x] Fake-clock and workers with/without usage data cover the behavior.
