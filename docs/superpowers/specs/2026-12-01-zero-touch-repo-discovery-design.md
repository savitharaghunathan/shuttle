# Zero-touch repo discovery — Design

**Status:** Approved (2026-12-01). Next: writing-plans.

## Problem

`run --issue <url>` (CLI) and `POST /v1/runs` with an issue URL fail with `RepoNotImportedError` when the repo is not in the registry. The user must run `shuttle import repo <url>` first. The roadmap item asks that `run --issue` can resolve and register a repo the first time, while explicit import stays the default.

## Goal

When auto-import is enabled, an issue run for an unregistered repo clones it, scaffolds `shuttle.yaml`, registers it, and continues. When disabled, behavior is unchanged.

Non-goals: scanning the disk for existing checkouts; cloning for non-issue runs; private-repo credential management beyond what the existing clone path already does; multi-repo serve.

## Approach

Approach A: inject auto-import into the shared create policy. `runinput.ResolveInput` accepts an optional auto-import hook. On `registry.ErrNotFound`, it calls the hook, then resolves the repo again. The CLI and the API build `runinput.Options` through one shared helper, so the policy cannot drift between them (API/CLI run parity).

Rejected: a CLI-only wrapper that runs `import` before `run` (duplicates policy, no API parity). Deferred: scanning for existing local checkouts (can layer on top of A later).

## Behavior

| Auto-import | Repo registered | Result |
|---|---|---|
| off | yes | unchanged |
| off | no | `RepoNotImportedError` (unchanged message) |
| on | yes | unchanged; no clone |
| on | no | clone via `repo.Import` into `$SHUTTLE_HOME/repos/<owner>/<name>`, scaffold `shuttle.yaml`, register, resolve, continue |

Clone failure: the run fails with the clone error. Nothing is registered. Any partial clone directory created by this attempt is removed.

## Settings and precedence

- New file `$SHUTTLE_HOME/config.yaml`, read only for global settings:

  ```yaml
  auto_import: false   # default when file or key is absent
  ```

- Precedence, highest first:
  1. CLI `run --import` / `run --no-import` (one run)
  2. API create body `auto_import` boolean, when present (one run)
  3. `$SHUTTLE_HOME/config.yaml` `auto_import`
  4. Default `false`

- A missing config file is not an error. A malformed file is an error that names the path.

## Components

- **`internal/home` / config loader (new small unit):** `LoadGlobal()` returns global settings with defaults applied. It does not touch `shuttle.yaml` loading in `internal/config`.
- **`internal/runinput`:** `Options` gains `AutoImport func(ctx context.Context, owner, name, url string) (localPath string, err error)`. `ResolveInput` calls it only when `LookupRepo` reports `registry.ErrNotFound` and the hook is non-nil. It keeps no clone dependency; the hook is injected.
- **Shared create-policy helper:** builds `runinput.Options` for both CLI and API. It sets `AutoImport` from the effective setting, wires `repo.Import` with the registry, and returns a distinct error type for clone failures.
- **`internal/repo`:** unchanged behavior. `repo.Import` with `ImportOpts{}` is the clone path.
- **Error type:** `ImportError{Owner, Name, Err}`, wrapping the clone error. The CLI exits non-zero with its message. The API maps it to a clear client-visible error status and its message.

## Data flow

1. Caller sends issue URL plus optional override.
2. Shared helper computes effective `auto_import`.
3. `ResolveInput` looks up the repo. If not found and enabled, it calls `repo.Import`, then looks up again.
4. Issue body is fetched and the run is created as today.

## Risks and mitigations

- **API side effects:** the localhost API is unauthenticated, so a local caller with auto-import on can clone arbitrary GitHub repos into `SHUTTLE_HOME`. Mitigation: the API follows the same default for parity, and the risk is documented in the README. Stricter option (explicit `auto_import: true` per request) is not adopted.
- **Blocking create:** the first create for a new repo waits for the clone. Accepted for v1; clones happen once per repo.
- **Partial clones:** cleaned up on failure, so a retry starts from a clean state.

## Testing

- `runinput`: not-found with hook calls hook then resolves; hook error is returned as `ImportError`; hook nil preserves `RepoNotImportedError`; registered repo never calls hook.
- Config: missing file yields default `false`; malformed file names the path; CLI and API overrides beat file value.
- Clone failure: `CloneFn` returns an error; nothing registered; partial directory removed.
- Parity: CLI and API produce identical resolution results for the same inputs (shared helper test).
- No network in tests: `CloneFn` is a fake.

## Success criteria

- With `auto_import: true`, `run --issue <url>` for an unregistered repo succeeds end to end with a fake clone in tests.
- With auto-import off, existing tests and messages are unchanged.
- `go test ./internal/runinput/... ./internal/repo/... ./internal/api/... ./internal/cli/...` passes.
