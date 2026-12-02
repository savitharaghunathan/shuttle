# Zero-touch repo discovery — Design

**Status:** Revised after lead-engineer review (2026-12-01). **Partly superseded by Multi-repo serve** (`docs/specs/2026-12-01-multi-repo-serve-design.md`): the API auto-import hook (`registerServedHook`, the served-directory registration and its `servedRepoLookup` wiring) was removed, and `auto_import: true` on `POST /v1/runs` now returns 400. The CLI auto-import behavior in this spec is unchanged.

## Problem

`run --issue <url>` (CLI) and `POST /v1/runs` with an issue URL fail with `RepoNotImportedError` when the repo is not in the registry. The user must run `shuttle import repo <url>` first. The roadmap asks that `run --issue` can resolve and register a repo the first time, while explicit import stays the default.

## Goal

When auto-import is enabled and permitted, an issue run for an unregistered repo is resolved without a separate import step:

- **CLI:** clone the repo, scaffold `shuttle.yaml`, register it, continue.
- **API:** register the served directory when its `origin` matches the issue's repo. No clone.

When disabled, behavior is unchanged.

Non-goals: scanning the disk for existing checkouts; cloning for non-issue runs; multi-repo serve (roadmap Future); non-GitHub hosts; SSH clone URLs; persisting credentials.

## Why the CLI and API differ

`shuttle serve` serves exactly one repo. `servedRepoLookup` (`internal/api/server.go`) rejects any repo whose registered path is not the served directory, because the engine's config, DB, and work root belong to that directory. A cloned checkout under `$SHUTTLE_HOME/repos/` can never match it, so API clone-on-create would clone and then reject the run. Until multi-repo serve exists, the API therefore only closes the "served directory is not registered yet" gap.

Parity is at the **decision** level (one setting, one precedence rule, same errors for the same conditions), not the mechanism. This is a deliberate, documented deviation from the "one create-run policy" rule for the clone step only.

## Behavior

| Auto-import effective | Repo registered | CLI | API |
|---|---|---|---|
| off | yes | unchanged | unchanged |
| off | no | `RepoNotImportedError` (unchanged) | `RepoNotImportedError` (unchanged) |
| on | yes | unchanged; no clone | unchanged; served-repo guard still applies |
| on, owner permitted | no | clone, scaffold, register, continue | if served dir's `origin` matches issue repo: register served dir (`ImportOpts{LocalPath: served}`), continue; otherwise existing served-repo mismatch error |
| on, owner not permitted | no | `RepoNotImportedError` with a hint naming the allowlist | n/a (no clone) |

Clone failure (CLI): the run fails with `ImportError` naming the repo and the credential sources tried. Nothing is registered and nothing is left on disk from this attempt.

## Settings, trust, and precedence

New file `$SHUTTLE_HOME/config.yaml` (global settings only; unrelated to the per-repo `shuttle.yaml`):

```yaml
auto_import: false          # master switch; default false
auto_import_owners: []      # GitHub owners/orgs permitted for config-driven clone; "*" allows any
```

Missing file or key means the defaults above. A malformed file is an error that names the path. Unknown keys are an error (catches typos in a security-relevant file). Owner matching is case-insensitive.

**Trust rationale.** A cloned repo can ship its own `shuttle.yaml`, whose `test`, `ship`, and `workers` entries are commands Shuttle runs. Previously the user's explicit `import repo` was the act of trust. Config-driven auto-import therefore requires both the master switch and an owner on the allowlist.

Effective setting, highest precedence first:

1. **CLI `run --import`**: this run only. An explicit human action, equivalent to running `shuttle import repo`, so it bypasses the owner allowlist.
2. **CLI `run --no-import`**: this run only; forces off.
3. **API request body `auto_import: false`**: may disable for this request. The API cannot enable what config leaves off.
4. **Config** `auto_import`, then `auto_import_owners` for clone.
5. Default off.

`--import` and `--no-import` are mutually exclusive. `--import` without `--issue` is an error.

The API reads the config file on each create request, so edits apply without restarting `serve`.

## Clone authentication (CLI)

The clone uses go-git over HTTPS to `github.com` only. Credential sources, in order:

1. `GH_TOKEN`, then `GITHUB_TOKEN` environment variables.
2. `gh auth token` (a hard dependency already: issue fetch and PR open call `gh`). Run with a short timeout; any failure falls through.
3. Anonymous.

The token is passed as go-git `http.BasicAuth`, only for `github.com`. It is never logged, never written into the remote URL or `.git/config`. If the clone fails, the error lists which sources were tried (names only, not values) and suggests `shuttle import repo` or setting `GH_TOKEN`.

## Clone atomicity and cleanup (CLI)

- Clone into a fresh temp directory `$SHUTTLE_HOME/repos/.tmp/<owner>-<name>-<random>/` (same filesystem as the destination), then `os.Rename` to `repos/<owner>/<name>`.
- If the destination already exists as a git repo (a concurrent create won the race, or an earlier unregistered clone), discard the temp directory and reuse the destination. Rename is the arbiter; no lock files.
- If the destination exists but is not a git repository, fail with a clear error and do **not** delete it.
- On any failure, remove only the temp directory this attempt created.

## Components

- **`internal/config` (global settings):** `LoadGlobal()` reads `$SHUTTLE_HOME/config.yaml` with defaults and strict keys. Pure settings plus `EffectiveAutoImport(global, override, owner, explicit)` encoding the precedence table.
- **`internal/runinput`:** `Options` gains an optional `AutoImport func(ctx context.Context, owner, name string) (localPath string, err error)`. `ResolveInput` calls it only when `LookupRepo` reports `registry.ErrNotFound`, then resolves with the returned path. No clone dependency in this package.
- **CLI hook:** clones via `repo.Import` with new auth and temp-dir behavior, wired in `resolveRunInput` (`internal/cli/root.go`).
- **API hook:** registers the served directory, wired in `createRun` / `servedRepoLookup` (`internal/api/server.go`). The served-repo guard is unchanged and still runs after.
- **`internal/repo`:** `ImportOpts` gains `Progress io.Writer` (nil discards) and `Token func() (string, error)` (nil means anonymous); `defaultClone` stops writing to `os.Stdout`. The `shuttle import repo` command passes `os.Stdout` explicitly so its output is unchanged. The auto-import CLI path passes stderr plus a one-line "cloning owner/name…" notice.
- **`internal/registry`:** add case-insensitive lookup (`GetFold`) because GitHub owner/name are case-insensitive but the primary key is not. `ResolveInput`'s lookup tries exact first, then folded. New clones keep the issue URL's casing, so later differently-cased URLs hit the existing entry.
- **Error type:** `ImportError{Owner, Name, Tried []string, Err}` in `runinput`. CLI exits non-zero with its message. If multi-repo serve later clones from the API, map it to 502 like `FetchError`.

## Data flow

1. Caller supplies an issue URL and optional override.
2. Effective setting is computed (`EffectiveAutoImport`).
3. `ResolveInput` looks up the repo (exact, then folded). On `ErrNotFound` and permitted auto-import, it calls the surface's hook, then continues with the returned path.
4. Issue body is fetched and the run is created as today.

## Risks and mitigations

- **Config-driven code execution from a cloned repo:** gated by master switch plus owner allowlist; API cannot enable; documented in README.
- **Blocking create (CLI):** the first run for a new repo waits for the clone. Acceptable; once per repo.
- **Authenticated clone reaches private repos:** intended; allowlist limits which owners.
- **Concurrent creates:** resolved by atomic rename; losers reuse the winner's checkout.

## Testing

- `runinput`: not-found with hook calls hook once and resolves; hook error surfaces as `ImportError`; nil hook preserves `RepoNotImportedError`; registered repo never calls hook; case-folded lookup hits an existing entry.
- Settings: missing file defaults; malformed file names the path; unknown key errors; precedence table, including "API cannot enable" and "`--import` bypasses allowlist"; owner match is case-insensitive; `"*"` allows any.
- Clone: fake `CloneFn` and fake `Token` source. Env token beats `gh`; `gh` failure falls through to anonymous; failure cleans only its temp dir; non-git destination is preserved; concurrent rename loser reuses the winner; token never appears in error text, `.git/config`, or remote URL.
- API: served directory with matching `origin` is registered and the run proceeds; mismatched `origin` yields the existing served-repo error; request `auto_import: false` disables; request cannot enable over config off.
- Flags: mutual exclusion; `--import` without `--issue` errors.
- No network in tests. Isolate with `t.Setenv("SHUTTLE_HOME", t.TempDir())`.

## Success criteria

- With config on and the owner allowlisted, `run --issue <url>` for an unregistered repo succeeds end to end with a fake clone in tests.
- With `serve` started in an unregistered checkout whose `origin` matches, `POST /v1/runs` with that repo's issue URL succeeds without a manual import.
- With auto-import off, existing tests and messages are unchanged; `shuttle import repo` output is unchanged.
- `go test ./internal/runinput/... ./internal/repo/... ./internal/registry/... ./internal/config/... ./internal/api/... ./internal/cli/...` passes.
