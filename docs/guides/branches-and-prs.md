# Branches and PRs

Shuttle keeps branch and PR behavior stable across retries and re-runs.

| Run type | Branch |
|----------|--------|
| `run --issue` | `shuttle/issue-<N>` |
| `run --spec` (new run) | `shuttle/run-<run-id-prefix>` |
| `retry` of a spec run | Reuses the original root run branch via `parent_run_id` |

- Each run starts from a pinned base in its assigned worktree. `implement` prompts require using `{{.Branch}}` exactly.
- For PR delivery, Shuttle checks the candidate branch on the remote and records its candidate SHA. An inconclusive remote lookup (auth/network) is reported; a confirmed missing branch fails compliance.
- Named checks run against the pinned candidate. Before approval and delivery, Shuttle checks that the candidate has not moved. PR delivery succeeds only when the delivered PR head matches the verified candidate SHA.
- For `branch` and `patch` delivery, Shuttle checks the exact local candidate. Patch mode writes `artifacts/delivery.patch` and `artifacts/delivery.json`; neither local mode pushes nor opens a PR.
- Default `open_pr` runs `shuttle pr open`, which is idempotent:
  - existing open PR on the branch: prints `pr: <url>` and exits 0
  - no open PR: creates one
  - `gh pr list` failure: stage fails instead of silently creating

```mermaid
flowchart LR
    BASE["Pinned base SHA"] --> WT["Run worktree"]
    WT --> IMP["Implement on {{.Branch}}"]
    IMP --> CAND["Candidate SHA"]
    CAND --> CHECK["Checks and review"]
    CHECK --> GATE{"Approval required?"}
    GATE --> RECHECK["Verify candidate still matches"]
    RECHECK --> MODE{"Delivery mode"}
    MODE -->|"pr"| PR["Open or reuse PR; verify PR head"]
    MODE -->|"branch"| BR["Keep local verified branch"]
    MODE -->|"patch"| PATCH["Export verified patch + metadata"]
```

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
