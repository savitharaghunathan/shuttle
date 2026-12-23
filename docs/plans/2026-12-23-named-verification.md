# Named Verification Implementation Plan

**Goal:** Run named required/optional checks, compare them to the pinned base when configured, persist structured evidence, and gate delivery on repository policy.

**Design:** [Named Verification and Baseline](../specs/2026-12-23-named-verification-design.md)

## Work sequence

1. Add verification config, validation, legacy `test.command` mapping, and config tests.
2. Add durable check result and diff evidence persistence with migration and store tests.
3. Add a focused test-stage runner for named candidate checks and optional baseline worktree checks; persist per-phase command, SHA, outcome, timing, exit code, and log reference.
4. Compute changed paths, test-like paths, protected path matches, and diff-size limits from the pinned base and candidate; make required policy failures fail the test stage and block delivery.
5. Expose results consistently in CLI status JSON, API run details, and OpenAPI; keep existing callers backward compatible.
6. Add regression tests for baseline failure, new regression, skipped required check, timeout, optional failure, and successful required checks; test protected paths and both diff limits.
7. Run focused suites, race tests for result storage, `make verify`, and independent review against issue #29.

## Acceptance checklist

- [ ] Named commands, required/optional policy, and per-check timeouts work; legacy `test.command` remains compatible.
- [ ] Optional baseline checks use the persisted base SHA and are distinguishable from candidate checks.
- [ ] Every outcome is persisted with command, SHA, duration, exit status, and log reference.
- [ ] Diff evidence surfaces test-like changes, protected paths, and configured diff-limit results.
- [ ] Required missing/failed evidence and policy violations block delivery.
- [ ] Tests cover baseline failure, regression, skip, timeout, optional failure, and success.
