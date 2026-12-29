# Durable local queue design

## Goal

Accept work for several registered repositories, persist its place in line, enforce execution limits, and recover queued or abandoned work after a server restart without repeating delivery or bypassing approval.

## Scope

The first version provides explicit enqueue, list, pause, and drain operations. It does not poll GitHub for tasks. A queue entry refers to a run already created in its owning repository store; the queue database stores scheduling metadata and the `(repo, run_id)` pair, not a second copy of the run input.

## Ownership and persistence

- `shuttle serve` owns one scheduler for the process and opens one queue SQLite database under `SHUTTLE_HOME`.
- The scheduler is the only component that dispatches queued runs. Existing run creation can enqueue instead of starting an in-memory goroutine.
- Queue entries have stable IDs, repo key, run ID, priority, FIFO sequence, state, enqueue time, lease owner, lease expiry, heartbeat, and last error.
- A uniqueness constraint on `(repo, run_id)` makes enqueue idempotent. A run that is already active, blocked, or terminal cannot be enqueued again unless an explicit retry has created/reset an eligible run.
- Queue state changes use transactions. Run state continues to live in the repo store; queue and run transitions are reconciled by IDs on startup.

## States and recovery

Queue states are `queued`, `claimed`, `blocked`, `done`, `failed`, and `cancelled`. Claiming is atomic and records a process owner plus lease. A heartbeat extends the lease while the scheduler drives a run. On startup, unexpired claims remain owned until expiry; expired claims are reconciled against the repo run:

- `running`: mark the old claim abandoned, recover the run using existing pipeline recovery rules, then enqueue it once.
- `blocked`: mark the entry blocked and release its execution slot. Approval requeues the same entry.
- terminal run: mark the entry `done`, `failed`, or `cancelled` according to the persisted run status.
- missing run or repo: mark failed with an actionable reason; do not discard the row.

Publication remains guarded by the existing candidate and delivery evidence. Recovery must never call publication directly; it resumes the normal pipeline from persisted state.

## Scheduling policy

- Global, per-repository, and per-target-branch concurrency limits are configurable and default to one active run per branch, one active run per repo, and a small global limit.
- Eligible work is selected by descending priority, then FIFO sequence. Dependencies must be terminal-successful before a dependent entry is eligible; failed dependencies leave the entry queued with a visible blocked reason until an operator changes or cancels it.
- Pause prevents new claims but does not interrupt active runs. Drain prevents new claims and waits for active runs to finish; cancellation remains explicit.
- Synchronous CLI execution continues to bypass the queue by default. `--enqueue` opts into queueing; this avoids silently changing existing scripts. API create remains asynchronous and enqueues by default when the scheduler is enabled.
- Branch concurrency uses the run's reserved target branch, not issue text or a guessed branch name.

## Interfaces

- CLI: `shuttle queue list`, `shuttle queue pause`, `shuttle queue resume`, `shuttle queue drain`, and `shuttle run --enqueue`.
- API: `GET /v1/queue`, `POST /v1/queue/{id}/cancel`, and `POST /v1/queue/{id}/requeue`; pause/resume/drain are server-level actions.
- Queue responses include state, repo, run ID, priority, position when queued, active lease/heartbeat, and last error. They do not expose lease tokens.

## Failure and shutdown behavior

Graceful shutdown stops claims, waits for a bounded interval, then cancels local drive contexts. Claims remain leased until expiry and are reconciled on restart. A process that loses its lease must stop driving before any new owner is allowed to claim the entry. The scheduler never marks a blocked approval as failed merely because the server restarted.

## Verification

Use a temporary global queue database and multiple temporary repo stores. Cover concurrent claims, priority/FIFO order, duplicate enqueue, per-repo and per-branch limits, pause/drain, heartbeat renewal, expired lease recovery, blocked approval, cancellation, missing repo, and interruption around publication. Assert that a recovered run does not duplicate its delivered PR or patch.
