# Per-run worktree isolation and branch reservations

## Problem

Run workers currently use the registered repository checkout. Two runs can therefore modify the same files, and the registered checkout can contain uncommitted user changes. Branch conflict detection only emits a warning. A retry inherits the same checkout path, so separate attempts are not isolated.

## Goals

- Give each Git-backed run a clean workspace based on a persisted base commit.
- Keep the registered checkout and its worktree state untouched.
- Reserve deterministic target branches across CLI/API processes using the existing per-repository SQLite database.
- Keep reservations while a run is active, blocked, failed, or cancelled because each can still be resumed.
- Transfer a reservation to a retry child atomically; reject competing runs with the owner run ID and status.
- Reopen or reconstruct a missing run worktree safely during resume.
- Provide a dry-run cleanup command and only clean successful, expired runs.

## Non-goals

- No distributed lock service. The single-user SQLite store is the reservation authority.
- No time-based expiry of active, blocked, failed, or cancelled reservations. Age alone cannot distinguish a stale process from a long-running worker or a user waiting on approval.
- No cleanup of failed/cancelled work or branch reservations by default. These runs remain resumable.
- Non-Git directories retain current execution behavior for compatibility.

## Data model

Persist `repo_path`, `worktree_path`, and `reserved_branch` on each run. `cwd` remains the worker's execution directory: the run worktree for Git-backed runs, and the supplied path for non-Git runs.

Add a `branch_reservations` table with a unique branch key and current owning run ID. Reserve in the same transaction that inserts the run and stages. For retry creation, atomically transfer ownership from the parent run to the child. A successful terminal run releases its reservation. Failed, cancelled, blocked, and interrupted runs keep it for recovery. Conflicts include the existing run ID and status.

At store open, remove only reservation rows whose run no longer exists or is already succeeded. Do not expire reservations based on age.

## Workspace lifecycle

For a Git repository, resolve the absolute run data root from `work_root` and the registered repo path. Create `<work_root>/worktrees/<run-id>` as a detached Git worktree at the pinned base SHA. Persist the original repository path separately from the worker cwd. The worktree directory is new and owned by Shuttle; the registered checkout is never stashed, reset, checked out, or cleaned.

If run creation or branch reservation fails, remove only the newly created empty worktree and run directory. A retry creates a new worktree at the parent base SHA and transfers the target branch reservation. Resume keeps the saved path; if missing, recreate it at the verified candidate SHA when remote and local evidence agree, otherwise recreate it at base SHA, invalidate stale commit evidence, and restart at `implement`.

Use Git's worktree command through fixed argv (`git -C <repo> worktree add/remove`) because go-git does not manage linked worktree metadata. Never interpolate user strings into a shell.

## Cleanup

`shuttle clean` defaults to a dry run. It lists successful runs older than the configured retention period and the run worktrees, archived attempts, logs, and run data that would be removed. `--apply` performs the listed cleanup. Active, blocked, failed, cancelled, missing-run, and branch-reserved runs are protected. Cleanup uses `git worktree remove` without force; a dirty worktree is reported and retained.

## Failure handling

- Worktree creation failures reject the run before any worker starts.
- Branch conflicts reject the new run with the existing owner and state.
- Interrupted runs keep their worktree and reservation; resume reconstructs the workspace if needed.
- A successful run releases the branch reservation but retains its worktree and artifacts through the retention window.
- Cleanup never force-removes a dirty worktree.

## Verification

Use local repositories with bare remotes to cover separate issues concurrently, same-branch contention, retries, blocked reservations, dirty registered checkouts, missing worktree recovery, interrupted runs, cleanup preview/apply, dirty cleanup protection, and unchanged legacy behavior for non-Git paths. Run `go test -race ./internal/pipeline ./internal/store ./internal/api ./internal/cli` and `make verify`.
