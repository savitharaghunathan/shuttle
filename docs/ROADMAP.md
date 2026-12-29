# Shuttle product roadmap

Shuttle is a local software factory: register repositories, run agent workflows, verify candidate changes, and deliver patches, branches, or pull requests. This roadmap tracks product capabilities. Implementation details live in [`docs/plans/`](README.md) and design decisions in [`docs/specs/`](README.md).

## Shipped

### Repository onboarding and discovery

Register a clone or an existing checkout. The global registry lives under `$SHUTTLE_HOME`; CLI issue runs can opt into first-use import. The API serves registered repositories and reports unavailable repositories without taking down the others.

### Pipeline control and recovery

Run DAG workflows from the CLI, API, or embedded dashboard. Runs and stages persist in per-repository SQLite stores. Resume continues a failed or cancelled run; retry creates a child run from frozen input. Human gates support approval and rejection.

### Local and remote workers

Use built-in Claude, Codex, Cursor, and OpenCode CLI presets, or define another command in `shuttle.yaml`. Optional Agent Substrate workers run agent stages remotely while local Shuttle retains control of verification and delivery.

### Isolated execution and local delivery

Runs can use dedicated Git worktrees, leaving the registered checkout untouched. Delivery modes include pull request, local branch, and patch. Worktree and branch reservations prevent overlapping runs from silently replacing one another's candidate.

### Verified changes and bounded review

Named checks record their command, base or candidate SHA, duration, outcome, exit status, and log. Optional baseline comparisons, protected paths, and diff limits add delivery policy. SDLC review can request bounded repair cycles; every changed candidate is checked again, and review does not bypass a human delivery gate.

### Run budgets and usage

Optional limits bound active worker time, invocations, repairs, and reported cost across recovery and child retries. Unknown usage remains explicit, and approval wait is tracked separately from active execution.

### Durable queue

API-created runs enter a global SQLite queue with priority, dependencies, pause and drain controls, leases, restart recovery, and global, per-repository, and per-branch concurrency limits. Existing CLI runs remain synchronous unless queued explicitly.

### Multi-repo API and dashboard

One `shuttle serve` process loads the registered repositories at startup. Create requests select a repository, run routes resolve IDs across stores, and the dashboard supports multi-repository run review and queue intervention.

### Repeatable workflow evaluation

Five versioned fixtures cover a bug fix, feature, refactor, failing test, and ambiguous request. Deterministic fake workers exercise the same fixtures through fast PR and full SDLC pipeline shapes. Evaluation records keep failures and unknown usage in their denominators. See the [evaluation guide](guides/evaluation.md).

## Next

### Pipeline engine maintenance

Simplify stage execution and make recovery robust to configuration drift. Snapshot the resolved pipeline and relevant execution settings, validate configuration before creating runs, and keep verbose worker output bounded in memory while retaining full logs on disk. Track: [issue #35](https://github.com/savitharaghunathan/shuttle/issues/35).

## Parked

### Full SDLC dogfood

The `sdlc` and `sdlc-headless` templates are implemented. Before treating the full SDLC path as a first-class default, dogfood a gated run in a real repository: inspect plan, design, implementation, and review evidence; exercise the `approve_ship` gate; and confirm idempotent PR delivery. Re-rank this work before it blocks the item above.

## Future

### API clone-on-create

Allow API run creation to clone and register an unregistered issue repository. This needs an explicit allowlist policy for HTTP-triggered clones.

### Team / shared factory

Multi-user registry, authentication, and shared run history, beyond Shuttle's current single-user local trust boundary.

### Pipeline marketplace

Share and overlay pipeline templates across repositories; today, `pipelines/` is local to each checkout.

## Out of scope for now

- Multi-tenant authentication and SSO
- Vendor SDKs in core; local agents remain CLI-invoked
- Concurrent writers to one `.shuttle/shuttle.db`

## Keeping this page current

Move a capability into **Shipped** when the implementation and its user-facing behavior are available on `main`. Keep dogfood or operational gaps visible under **Parked** or **Next**. Add ideas under **Future** until they have an agreed design and priority.
