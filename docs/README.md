# Shuttle docs

| Path | What it holds |
|------|---------------|
| [ARCHITECTURE.md](ARCHITECTURE.md) | System overview, storage layout, pipeline DAGs, state machines, and remote worker diagrams. |
| [ROADMAP.md](ROADMAP.md) | What is shipped, what is next, and what is parked. Start here. |
| [specs/](specs/) | Design specs. One per feature, dated by when it was written. |
| [plans/](plans/) | Implementation plans. Each names the spec it implements. |
| [guides/](guides/) | How-to guides for users: repos, configuration, runs, SDLC, branches and PRs, remote workers, HTTP API, development. The root README links here. |
| [archive/initial-plan/](archive/initial-plan/) | The original MVP planning docs. Historical; not kept in sync. |

Each plan links its spec in its header. The Features table below pairs them up.

## Features

| Date | Feature | Spec | Plan(s) |
|------|---------|------|---------|
| 2026-08-25 | Agent runtime and issue-driven runs | [spec](specs/2026-08-25-agent-runtime-design.md) | [plan](plans/2026-08-25-agent-runtime.md) |
| 2026-08-26 | Import existing repo path | [spec](specs/2026-08-26-import-existing-path-design.md) | [plan](plans/2026-08-26-import-existing-path.md) |
| 2026-08-26 | Runs view and recovery | [spec](specs/2026-08-26-run-recovery-design.md) | [runs view](plans/2026-08-26-runs-view.md), [recovery](plans/2026-08-26-run-recovery.md) |
| 2026-08-31 | Smarter PR lifecycle | [spec](specs/2026-08-31-smarter-pr-lifecycle-design.md) | [plan](plans/2026-08-31-smarter-pr-lifecycle.md) |
| 2026-09-01 | Full SDLC pipeline | [spec](specs/2026-09-01-sdlc-pipeline-design.md) | [plan](plans/2026-09-01-sdlc-pipeline.md) |
| 2026-10-16 | API / CLI run create parity | [spec](specs/2026-10-16-api-cli-run-parity-design.md) | [plan](plans/2026-10-16-api-cli-run-parity.md) |
| 2026-11-17 | Ate remote workers | [spec](specs/2026-11-17-ate-remote-workers-design.md) | none |
| 2026-11-21 | Ate v1.0.1 prebuilt install and resume retries | [spec](specs/2026-11-21-ate-v101-prebuilt-and-retries-design.md) | [plan](plans/2026-11-21-ate-v101-prebuilt-and-retries.md) |
| 2026-11-22 | Local web dashboard | [spec](specs/2026-11-22-local-web-dashboard-design.md) | [plan](plans/2026-11-22-local-web-dashboard.md) |
| 2026-11-30 | API / CLI ergonomics | [spec](specs/2026-11-30-api-cli-ergonomics-design.md) | [plan](plans/2026-11-30-api-cli-ergonomics.md) |
| 2026-12-01 | Zero-touch repo discovery | [spec](specs/2026-12-01-zero-touch-repo-discovery-design.md) | [plan](plans/2026-12-01-zero-touch-repo-discovery.md) |
| 2026-12-01 | Multi-repo serve | [spec](specs/2026-12-01-multi-repo-serve-design.md) | [plan](plans/2026-12-01-multi-repo-serve.md) |
