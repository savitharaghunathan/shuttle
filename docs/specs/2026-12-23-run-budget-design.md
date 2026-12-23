# Run Budgets and Usage Design

## Problem

Shuttle records a run's wall duration and the current stage attempt count, but it cannot cap total agent calls or active work across retries. Approval waits inflate wall duration. Worker usage and cost are not represented, so unknown data can be mistaken for zero.

## Decisions

- Add optional per-run limits for cumulative active time, agent invocations, repair runs, and estimated cost. Zero/unset means no limit.
- Active time is the sum of persisted worker execution intervals. Time waiting for a human approval is recorded separately and does not consume active-time budget.
- Count one agent invocation immediately before each Shuttle `Worker.Execute` dispatch. Built-in shell, exec, intake, and manual stages do not consume this budget; configured/custom workers do. Provider-internal retries are part of that dispatch unless the worker reports them separately. Resuming a run keeps its group; a new retry run is a child repair and shares its parent's group.
- A repair is any child run with `parent_run_id`. Child runs inherit the root group's limits and counters; this version has no per-child override. Reserve the repair count before child creation and release it if creation fails. Stage retries consume invocation and active-time budgets but not the repair-run count.
- Reserve invocations transactionally before dispatch so concurrent stages cannot exceed the cap. Release no reservation after a worker starts; interrupted calls count as invocations.
- Worker usage is optional. Token and estimated-cost fields are nullable and remain unknown when a worker cannot report them. If a run configures a cost ceiling, Shuttle checks before dispatch that the selected worker implements the cost-reporting capability; otherwise it fails before starting the call with an explicit unmeasurable-cost reason. A reported zero is measured; an absent value is unknown. Any started call that then returns unknown cost stops the group instead of treating the value as zero.
- Persist attempt-level worker, resolved agent/model, timestamps, status, active duration, usage, and log reference. Keep stage rows as the current summary.
- Enforce active-time limits before dispatch and by bounding the execution context to the remaining budget. Persist UTC start, finish, and five-second heartbeat timestamps. Treat an attempt as interrupted only after its heartbeat has been absent for 30 seconds; charge its active interval through detection and reset only the matching stage attempt. Approval wait is a separate persisted interval from entering `waiting_approval` through approval/rejection; it survives process restart and never consumes active time. Parallel attempt active durations are summed and may exceed wall duration.
- Expose configured limits, consumed values, remaining values, and stop reason through status JSON and API run details.

## Storage and interfaces

- Add a run budget group ID and normalized budget limits to run persistence. Root runs get a new group; child retries share the root group.
- Add a `worker_attempts` table with a unique attempt ID and budget-group counters updated in SQLite transactions.
- Extend worker results with optional input/output token counts and estimated cost in integer micros; zero is a real measured value, nil is unknown.
- Add `budgets` configuration and expose snapshots in API run details. A child retry inherits the original limits and group; this version has no per-child API overrides.
- Use an injectable engine clock for deterministic duration and deadline tests.

## Risks

- Providers disagree on token and cost reporting; preserve unknown values and only claim measurements a worker supplies.
- Concurrent stages require atomic reservations to avoid budget races.
- SQLite migrations must preserve old runs by assigning unlimited budgets and a stable group per root run.
- A worker can overrun between cancellation and process exit; context cancellation is the enforcement boundary and the recorded active time may exceed the cap by shutdown latency.

## Out of scope

- Provider-specific billing APIs or token estimation.
- A global organization-level budget shared across unrelated runs.
- Automated repair orchestration, which is issue #31; this design makes child retry runs share budget state.
