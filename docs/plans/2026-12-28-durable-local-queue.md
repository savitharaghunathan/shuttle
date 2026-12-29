# Durable local queue implementation plan

Design: [durable local queue](../specs/2026-12-28-durable-local-queue-design.md). Tracks [issue #32](https://github.com/savitharaghunathan/shuttle/issues/32).

## Delivery order

- [x] Add a global queue store under `SHUTTLE_HOME`, schema migration, transactional enqueue/claim/heartbeat/finish operations, and duplicate protection.
- [x] Add scheduler policy for priority/FIFO selection, global/repo/branch limits, pause, drain, and dependency eligibility.
- [x] Integrate API run creation and approval/recovery with the scheduler while preserving the existing synchronous CLI default.
- [x] Add CLI enqueue/list/pause/resume/drain and API queue visibility/control endpoints with OpenAPI documentation.
- [x] Reclaim expired leases after restart through normal pipeline recovery; keep blocked approvals blocked and preserve delivery evidence.
- [x] Add multi-repo, contention, restart, cancellation, and publication-interruption coverage.
- [x] Run the affected Go suite and race checks; issue #32 is complete. Phase tracker #36 stays open for #34.

## Open implementation decision

The design places queue state in a single SQLite file under `SHUTTLE_HOME`, while run execution state remains in per-repo stores. Cross-database transitions therefore use startup reconciliation and idempotent operations rather than pretending they can share one SQLite transaction.
