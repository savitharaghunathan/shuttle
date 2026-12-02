# Branches and PRs

Shuttle keeps branch and PR behavior stable across retries and re-runs.

| Run type | Branch |
|----------|--------|
| `run --issue` | `shuttle/issue-<N>` |
| `run --spec` (new run) | `shuttle/run-<run-id-prefix>` |
| `retry` of a spec run | Reuses the original root run branch via `parent_run_id` |

- `implement` prompts require using `{{.Branch}}` exactly.
- After `implement`, Shuttle verifies `refs/heads/{{.Branch}}` exists on the remote.
- If remote verification is inconclusive (auth/network), Shuttle warns and continues.
- If remote verification succeeds and the branch is missing, `implement` fails compliance.
- Default `open_pr` runs `shuttle pr open`, which is idempotent:
  - existing open PR on the branch: prints `pr: <url>` and exits 0
  - no open PR: creates one
  - `gh pr list` failure: stage fails instead of silently creating

## `SHUTTLE_BIN` and wrappers

`{{.ShuttleBin}}` resolves to:

1. `SHUTTLE_BIN` if set
2. current executable path
3. fallback `shuttle` on `PATH`

Set `SHUTTLE_BIN` when using a wrapper script or non-standard install location.

## Migration for existing repos

`shuttle import repo` scaffolds new configs with idempotent PR commands, but existing repos keep their current `shuttle.yaml`. Embedded `sdlc` / `sdlc-headless` fail at **run start** (before any agent) on known placeholder echo `ship.command`:

```text
non-production ship command is not allowed for sdlc
```

Update old configs manually:

```yaml
open_pr:
  command: ["{{.ShuttleBin}}", "pr", "open", "--branch", "{{.Branch}}", "--issue", "{{.IssueRef}}"]
ship:
  command: ["{{.ShuttleBin}}", "pr", "open", "--branch", "{{.Branch}}", "--issue", "{{.IssueRef}}"]
```

You can still override `open_pr.command` with any custom workflow.
