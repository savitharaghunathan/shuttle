# Shuttle documentation

Start with the [roadmap](ROADMAP.md) for current capabilities and priorities, or the [architecture](ARCHITECTURE.md) for system structure and data flow.

## User guides

| Guide | Use it for |
|---|---|
| [Repos](guides/repos.md) | Import, register, and auto-import repositories |
| [Configuration](guides/configuration.md) | `shuttle.yaml`, workers, verification, review repair, budgets, and delivery modes |
| [Runs](guides/runs.md) | Run modes, gates, logs, status, resume, and retry |
| [Queue](guides/queue.md) | Queue entries, priorities, dependencies, concurrency, and pause/drain controls |
| [Evaluation](guides/evaluation.md) | Pinned fixtures, deterministic comparisons, records, and reports |
| [Full SDLC](guides/sdlc.md) | Planning, implementation, review, approval, and delivery stages |
| [Branches and PRs](guides/branches-and-prs.md) | Branch naming, preflight, and idempotent PR delivery |
| [Local worker permissions](guides/local-worker-permissions.md) | Sandbox behavior, consent, and worker trust boundaries |
| [Remote workers](guides/remote-workers.md) | Agent Substrate setup and local cluster verification |
| [HTTP API](guides/http-api.md) | `shuttle serve`, API routes, async behavior, and OpenAPI |
| [Development](guides/development.md) | Build, test, lint, and verification commands |
| [Project website](guides/website.md) | Preview and publish the static project site |

## Design and delivery history

Specs record design decisions. Plans break the work into implementation steps; older plans may retain their original checklists as historical records.

| Date | Feature | Spec | Plan |
|---|---|---|---|
| 2026-08-25 | Agent runtime and issue-driven runs | [spec](specs/2026-08-25-agent-runtime-design.md) | [plan](plans/2026-08-25-agent-runtime.md) |
| 2026-08-26 | Import existing checkout | [spec](specs/2026-08-26-import-existing-path-design.md) | [plan](plans/2026-08-26-import-existing-path.md) |
| 2026-08-26 | Run recovery and runs view | [recovery spec](specs/2026-08-26-run-recovery-design.md) | [recovery plan](plans/2026-08-26-run-recovery.md), [runs view plan](plans/2026-08-26-runs-view.md) |
| 2026-08-31 | Smarter PR lifecycle | [spec](specs/2026-08-31-smarter-pr-lifecycle-design.md) | [plan](plans/2026-08-31-smarter-pr-lifecycle.md) |
| 2026-09-01 | Full SDLC pipeline | [spec](specs/2026-09-01-sdlc-pipeline-design.md) | [plan](plans/2026-09-01-sdlc-pipeline.md) |
| 2026-10-16 | API / CLI run parity | [spec](specs/2026-10-16-api-cli-run-parity-design.md) | [plan](plans/2026-10-16-api-cli-run-parity.md) |
| 2026-11-17 | Remote workers | [spec](specs/2026-11-17-ate-remote-workers-design.md) | — |
| 2026-11-21 | Remote worker images and resume retries | [spec](specs/2026-11-21-ate-v101-prebuilt-and-retries-design.md) | [plan](plans/2026-11-21-ate-v101-prebuilt-and-retries.md) |
| 2026-11-22 | Local web dashboard | [spec](specs/2026-11-22-local-web-dashboard-design.md) | [plan](plans/2026-11-22-local-web-dashboard.md) |
| 2026-11-30 | API / CLI ergonomics | [spec](specs/2026-11-30-api-cli-ergonomics-design.md) | [plan](plans/2026-11-30-api-cli-ergonomics.md) |
| 2026-12-01 | Multi-repo serve | [spec](specs/2026-12-01-multi-repo-serve-design.md) | [plan](plans/2026-12-01-multi-repo-serve.md) |
| 2026-12-01 | Zero-touch repo discovery | [spec](specs/2026-12-01-zero-touch-repo-discovery-design.md) | [plan](plans/2026-12-01-zero-touch-repo-discovery.md) |
| 2026-12-23 | Isolated worktrees and local delivery | [spec](specs/2026-12-23-run-isolation-design.md) | [phase delivery plan](plans/2026-12-23-phase2-local-isolation-delivery.md) |
| 2026-12-23 | Named verification checks | [spec](specs/2026-12-23-named-verification-design.md) | [plan](plans/2026-12-23-named-verification.md) |
| 2026-12-23 | Run budgets | [spec](specs/2026-12-23-run-budget-design.md) | [plan](plans/2026-12-23-run-budgets.md) |
| 2026-12-23 | Bounded review and repair | [spec](specs/2026-12-23-bounded-review-repair-design.md) | [plan](plans/2026-12-23-bounded-review-repair.md) |
| 2026-12-28 | Durable local queue | [spec](specs/2026-12-28-durable-local-queue-design.md) | [plan](plans/2026-12-28-durable-local-queue.md) |
| 2026-12-28 | Repeatable agent evaluation | — | [plan](plans/2026-12-28-repeatable-agent-evaluation.md) |
| 2026-12-29 | Project website | — | [plan](plans/2026-12-29-github-pages-website.md) |

The original MVP plan is kept under [archive/initial-plan](archive/initial-plan/); it is historical and is not maintained as current guidance.
