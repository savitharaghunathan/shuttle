# Runs

Run modes, pipelines, gates, state and logs, and recovery. Configuration is in [configuration.md](configuration.md); the full SDLC pipeline is in [sdlc.md](sdlc.md).

## Run modes

### Issue-driven PR factory (headless)

```bash
shuttle run --issue https://github.com/org/repo/issues/1 \
            --agent cursor \
            --model claude-4-sonnet \
            --headless
```

- Fetches issue body via `gh issue view`
- Runs `pr-factory-headless`: intake → implement (agent) → test → open_pr
- No manual approval gate

### Spec file (local cwd)

```bash
cd /path/to/project
shuttle run -t pr-factory --spec specs/feature.md
```

Uses the current directory as the project checkout. Blocks at `approve_pr` unless you pass `--headless`.

### Full SDLC

`-t sdlc` runs the plan → PR pipeline. See [sdlc.md](sdlc.md).

### Dry run (no agents)

```bash
shuttle run -t pr-factory-dry --spec spec.md
```

## Pipelines

Embedded templates:

- `pr-factory`: intake → implement (agent) → test → **approve_pr** → open_pr
- `pr-factory-headless`: same without the manual gate
- `sdlc`: plan → design → implement → test → review → approve_ship → ship
- `sdlc-headless`: same without the manual gate

Local pipeline overlays can live in `pipelines/`. Local `pipelines/sdlc-*` overlays are bridge mode unless their template ID is exactly embedded `sdlc` or `sdlc-headless`; experimental overlays such as `sdlc-dry` or `sdlc-foo` do not get strict SDLC output or ship-guard behavior automatically.

## Gates

Manual stages block the run (unless `--headless`):

```bash
shuttle approve <run-id> approve_pr --message "approved"
shuttle reject <run-id> approve_pr --message "reason"
```

The stage id is optional when exactly one stage is waiting, so gated SDLC needs only `shuttle approve <run-id>`. Run ids accept an 8-character-or-longer prefix everywhere.

Before approving `approve_ship`, read what the agents produced:

```bash
shuttle artifacts <run-id>          # list deliverables with sizes and paths
shuttle artifacts <run-id> plan     # print one stage's deliverable
```

## Run state and logs

Per-repo run state: `<repo>/.shuttle/shuttle.db`

During `shuttle run`, progress streams to the terminal: stage start/complete lines plus live worker output (agent logs stream as they run). Stage logs are also saved under `.shuttle/runs/<run-id>/logs/`.

```bash
shuttle status <run-id>                    # stages plus branch, run dir, outputs mode
shuttle status <run-id> --json
shuttle logs <run-id>
shuttle logs <run-id> <stage-id>
shuttle logs <run-id> --stage implement --tail 50
shuttle artifacts <run-id>
shuttle cancel <run-id>
```

`status` reports `outputs: strict` for the embedded `sdlc` templates and `outputs: bridge` for overlays that declare stage outputs without strict enforcement, so a local `pipelines/sdlc-*.yaml` run is distinguishable from a real one.

## Listing runs

List persisted runs for the current repo:

```bash
shuttle runs list
shuttle runs list --agent cursor --status failed,running
shuttle runs list --since 7d --limit 50
shuttle runs list --model unset            # runs started without --model
shuttle runs list --json
```

Note: DURATION is wall-clock (updated_at - created_at) and therefore includes time spent blocked at approval gates; use stage logs for agent-active time. Short run IDs (first 8 chars) work anywhere a run ID is accepted.

## Resume and retry

```bash
shuttle resume <run-id>                 # continue a failed/cancelled run
shuttle retry <run-id> --agent claude   # new run, same spec, different agent
shuttle retry <run-id> --force          # retry a succeeded run (sharp edge)
```

- Resume is for terminal `failed`/`cancelled` only; use `approve`/`reject` for `blocked`.
- **Do not edit pipeline YAML for in-flight runs** — template drift blocks resume.
- Retry uses a **frozen spec** (`inputs/spec.md`); it does not re-fetch the issue — use `run --issue` for that.
- Retry does **not** clean git; inspect `git status` / open PRs first.
- `run` and retry print the same advisory git preflight: dirty tree, non-default branch, local leftover branch, open PR already exists.
- Resume skips those checks and continues the same run state.
- Retrying a succeeded run with `--force` can update the existing PR on that branch (it does not open a second PR).
- See [Branches and PRs](branches-and-prs.md) for branch naming, idempotent PR-open behavior, and migration.
- API resume/retry/approve default to async (poll or `?wait=1`); the CLI still waits for the full drive.
- Stale logs/artifacts for reset stages are archived under `<run-dir>/.recovery/` (not deleted; not auto-pruned).

```mermaid
flowchart TD
    STATE{"Current run state"}
    STATE -->|"blocked"| GATE["approve or reject the waiting stage"]
    STATE -->|"failed / cancelled"| CHOOSE{"Continue this run or start over?"}
    CHOOSE -->|"resume"| SAME["Same run ID; reset interrupted stages"]
    CHOOSE -->|"retry"| CHILD["New child run; frozen spec; new attempts"]
    STATE -->|"succeeded"| FORCE["retry --force creates a child run"]
```

Execution commands (`run`, `resume`, `retry`, and `approve`) print the final run status and return a nonzero process exit code when execution fails or is cancelled. A blocked run is a normal outcome while it waits for an approval gate; inspect `status` and use `approve` or `reject` to continue. API drives that fail asynchronously persist the failed stage and its reason in the run details, so poll `GET /v1/runs/{id}` rather than relying on server logs.

## Concurrency

Single writer per `.shuttle/shuttle.db`. Do not run multiple Shuttle processes against the same work root concurrently.

## Retention and cleanup

Successful run data is eligible for cleanup after `retention_days` (default: 30) in `shuttle.yaml`. Preview the expired run directories and worktrees for the current repo with:

```bash
shuttle clean
```

Remove the listed data with:

```bash
shuttle clean --apply
```

Cleanup only considers expired successful runs. It leaves failed, cancelled, blocked, and active runs available for recovery or inspection. If a worktree cannot be removed safely, Shuttle retains that run's data and reports the reason.
