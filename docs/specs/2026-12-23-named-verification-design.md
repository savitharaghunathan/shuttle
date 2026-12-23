# Named Verification and Baseline Design

## Problem

A single `test.command` hides which kinds of verification failed. It also cannot distinguish a candidate regression from an existing failure on the pinned base. Reviewers need durable evidence tied to the exact base and candidate commits, plus visibility into protected-path and diff-limit policy.

## Configuration and compatibility

Add top-level `verification` configuration:

```yaml
verification:
  compare_base: true
  allow_preexisting_failures: false
  protected_paths: ["internal/auth/**", "go.mod"]
  max_changed_files: 200
  max_diff_lines: 20000
  checks:
    - name: unit
      command: ["go", "test", "./..."]
      policy: required # required or optional; required is the default
      timeout: 10m
    - name: lint
      command: ["golangci-lint", "run", "./..."]
      policy: optional
```

When named checks are configured, they replace the legacy `test.command` for the test stage. Otherwise `test.command` maps to one required check named `test`, preserving existing defaults and behavior. Named checks run sequentially in configuration order with an explicit timeout or the existing stage/default timeout.

`compare_base` defaults false. If true, run each check against both the exact candidate and the persisted `BaseSHA`, using the same argv and environment in the candidate worktree and a temporary detached base worktree. Failure to construct or run requested baseline evidence is `unavailable`, and blocks a required check. Temporary worktrees are removed on all outcomes.

## Outcomes and policy

Persist a candidate and optional baseline result per named check. Each result records the exact argv, SHA, outcome (`passed`, `failed`, `timed_out`, `skipped`, or `unavailable`), duration, nullable exit code, log path, and error detail. A comparison classification is derived:

- `passed`: candidate passed (including when a failing baseline was fixed).
- `new_regression`: baseline passed and candidate failed or timed out.
- `preexisting_failure`: baseline and candidate failed.
- `baseline_unavailable`: requested baseline evidence could not be produced.
- `skipped` or `unavailable`: required candidate evidence was not produced.

Required candidate failures, timeouts, skips, and unavailable evidence block delivery. A preexisting failure also blocks by default; `allow_preexisting_failures: true` explicitly permits that classification while retaining the failed evidence. Optional failures remain visible and do not block delivery. Baseline failures never count as candidate repairs by themselves; issue #31 consumes the classification.

Protected paths use repository-relative glob patterns. A candidate change matching a protected pattern blocks delivery. `max_changed_files` counts changed paths; `max_diff_lines` sums added and deleted lines from Git numstat (binary files contribute zero lines). A configured limit violation blocks delivery. Zero/unset limits are unlimited.

Diff evidence always includes changed paths, test-like paths, matching protected paths, changed-file count, and changed-line count. Test-like paths use the common `test`/`spec` filename and directory conventions; the complete changed-path list is authoritative.

## Persistence and exposure

Store normalized `verification_results` rows keyed by run, check, SHA, and phase (`candidate` or `base`). Store the command as JSON and a nullable exit code. Run details and `shuttle status --json` expose the check results and diff evidence. The test-stage summary remains readable and states why delivery is blocked.

## Risks and limits

- Baseline checks may be nondeterministic or depend on external services. They use the same command and environment, but the result remains evidence rather than proof of causal attribution.
- A base worktree may fail to build because of missing dependencies; report this as unavailable and block only when baseline comparison was requested for a required check.
- Existing runs without verification rows remain readable and keep their existing stage state.
- Patch/non-Git runs without a pinned base can run candidate checks, but requested baseline comparison is unavailable and blocks required checks.
