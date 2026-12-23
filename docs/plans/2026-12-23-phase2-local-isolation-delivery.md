# Phase 2: Local isolation and delivery implementation plan

**Goal:** Implement issues #26–#28 on one branch with isolated workspaces, per-run permissions, and verified local patch/branch delivery while keeping PR delivery as the default.

**Architecture:** Add persistent worktree paths and SQLite branch reservations first (#26). Then add an opt-in local sandbox permission policy (#27). Finally add `patch`, `branch`, and `pr` delivery modes (#28), reusing Phase 1 candidate evidence and Phase 2 workspaces. Keep CLI and API semantics aligned and avoid external infrastructure.

**Design:** [Per-run worktree isolation and branch reservations](../specs/2026-12-23-run-isolation-design.md) (issue #26).

## Global constraints

- Base: `origin/main` at `7e86484`, including merged PR #38.
- Branch: `feat/phase2-isolation-delivery`.
- Worktree: `/Users/savee/local_dev/shuttle/.worktrees/phase2-isolation-delivery`.
- Preserve the main checkout's existing untracked `docs/plans/2026-12-22-local-factory.md`.
- Use incremental conventional commits with `git commit -s`; do not use `-S`; do not add co-author or AI attribution.
- Keep tests for concurrent reservation and worker behavior race-safe.
- No merge. Create one Phase 2 PR after issues #26–#28 are complete and independently reviewed.

## Issue #26: isolated worktrees and branch reservations

1. Add store fields/migration and branch reservation transactions. Cover conflicts, retry transfer, terminal release, and orphan cleanup.
2. Add a small Git worktree manager using safe fixed argv; pin worktrees to `BaseSHA` and preserve the registered checkout.
3. Persist repo root, worker cwd, worktree path, and target branch. Start workers only after reservation and workspace creation succeed.
4. Reconstruct missing worktrees and invalidate/restart stale candidate work during resume.
5. Add `shuttle clean` dry-run and `--apply`, with retention and protection for active/blocked/recoverable/dirty work.
6. Test concurrent different issues, same-branch collision, retries, blocked/cancelled reservation, dirty original checkout, interruption/recovery, and cleanup.

## Issue #27: local worker permissions

1. Define stage-level filesystem/environment/network policy and a read-only output location.
2. Implement an opt-in platform sandbox backend with explicit capability reporting; unsupported required enforcement fails before dispatch.
3. Preserve existing configs with a documented explicit unrestricted setting and consistent CLI/API behavior.
4. Test protected tracked files, allowed run outputs, unavailable backend, and consent/config validation.

## Issue #28: local delivery modes

1. Add `pr`, `branch`, and `patch` delivery selection to repo config and CLI/API, with `pr` as the backward-compatible default.
2. Skip origin/GitHub preflight and push instructions in local modes; continue validating candidate against the pinned base.
3. Persist and expose branch/patch outputs with base/candidate metadata; ensure output is reproducible and applicable.
4. Cover no-origin/no-gh, checks, retry, cancellation, failed checks, clean registered checkout, and existing idempotent PR behavior.

## Final verification and delivery

- Verify each acceptance criterion for #26, #27, #28 individually.
- Run `go test -race ./internal/pipeline ./internal/store ./internal/api ./internal/cli` and `make verify`.
- Review the complete branch diff independently against all three issues.
- Verify DCO sign-offs and absence of Co-authored-by trailers.
- Push `feat/phase2-isolation-delivery` and create one PR closing #26, #27, and #28. Inspect GitHub Actions.
