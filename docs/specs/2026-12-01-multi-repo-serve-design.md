# Multi-repo serve — Design

**Status:** Implemented on `feat/multi-repo-serve` (2026-12-01); docs updated to match. Re-ranks Multi-repo serve to the ROADMAP Next item. Builds on API / CLI ergonomics (async mutations, single-flight drive, artifacts, OpenAPI) and zero-touch repo discovery. Follow-up to `docs/specs/2026-11-30-api-cli-ergonomics-design.md`, which deferred this work.

## Problem

`shuttle serve` binds one engine to one repo. `openAppInDir(cwd)` loads that repo's `shuttle.yaml` and its store at `<workRoot>/shuttle.db`, and the API rejects any request `cwd` and always runs against the served directory. A user with several registered repos needs one server per repo, and the API cannot route a run to any repo but the one the server was started in.

Multi-repo serve is also the prerequisite for API clone-on-create (zero-touch discovery, "Not included").

## Goal

One `shuttle serve` process serves every repo in the global registry (`$SHUTTLE_HOME`). Clients name the target repo on run creation. Run-scoped routes keep working by run id.

## Non-goals

- API clone-on-create or auto-import over HTTP (next item after this)
- Registering or removing repos while the server runs (requires restart)
- Per-request engine construction; engines are built once at startup
- Auth, multi-user, or non-localhost binding
- Changing the CLI, which still drives one engine in-process for its cwd
- Graceful drain on shutdown (same accepted localhost tradeoff as ergonomics)

## Decisions

| # | Question | Decision |
|---|----------|----------|
| 1 | How does a client choose a repo? | A `repo` field (`owner/name`, case-insensitive) on `POST /v1/runs`. Existing `/v1` paths are unchanged. |
| 2 | Which repos does the server expose? | Every repo in the global registry, loaded at startup. |
| 3 | Can runs in different repos run concurrently? | Yes. Single-flight still applies per run id. Each repo has its own store and work root, enforced at startup (see Startup). |
| 4 | Shared ate client? | No sharing. Each repo gets its own ate client from its own `shuttle.yaml` `ate:` block, created on the first remote run for that repo and cached. |
| 5 | Repo added to the registry while serving? | Not visible until restart. Documented limitation. |
| 6 | Auto-import on the API? | Dropped for this slice. Issue runs for an unregistered repo return 400 with a hint to run `shuttle import`. The served-directory auto-import hook (`registerServedHook`) is removed. |
| 7 | Run ids shorter than 8 characters? | 400 `ErrRunIDTooShort`, as in single-repo mode. Checked before fan-out across stores. |
| 8 | Roadmap placement? | Multi-repo serve goes in Next above the parked SDLC item. SDLC stays parked and does not block this item. |

## Architecture

```
HTTP client
    │
    ├─ GET  /v1/repos                         ──► list loaded repos + load errors
    ├─ POST /v1/runs {repo, ...}              ──► repos[repo].StartRun + drive
    ├─ GET|POST /v1/runs/{id}[/...]           ──► resolveRun across repo stores → that repo's engine
    └─ GET  /openapi.yaml                     (registered before SPA Mount "/")

Server
    repos map[key]*repoEngine   key = lowercase owner/name
    repoEngine { path, app (cfg, store, engine), ateClient (lazy, cached), loadErr error }
```

### Startup

1. Read the global registry.
2. For each registered repo:
   a. If the registered path does not exist or is not a directory, mark the repo errored (`path missing`) and skip it. Do not call `openAppInDir`, because it runs `os.MkdirAll` on the work root and would create directories for a moved or deleted repo.
   b. Otherwise call `openAppInDir(path)` to build its engine and store.
   c. If the resolved DB path (`<workRoot>/shuttle.db`) is already used by a loaded repo, close the new store and mark this repo errored (`shares store with owner/name`). Two repos may not share a store, because runs would then mix state.
   d. A repo that fails to load is logged and kept in the map with `loadErr` set. It is not fatal.
3. Create requests for an errored repo return 503 with the load error. `GET /v1/repos` reports it.
4. If no repos load, `shuttle serve` still starts and every create returns 503 with a clear message.

`shuttle serve` keeps its existing `127.0.0.1:8080` binding. The cwd-based `openApp()` call is replaced by the registry loop.

### Repo selection

- `POST /v1/runs` requires `repo` (`owner/name`) unless exactly one repo is loaded, in which case it defaults to that repo.
- Unknown repo → 404 `repo not registered: owner/name`.
- Repo present but errored → 503 with its load error.
- Issue runs: the issue's `owner/name` must match the `repo` field when both are set; if `repo` is omitted, the issue's repo is used. An issue repo that is not in the registry → 400 `repo owner/name not imported; run: shuttle import repo <url>`.
- `spec_path` runs: `repo` is required when more than one repo is loaded.
- Any non-empty request `cwd` still returns 400.
- Any request with `auto_import: true` returns 400 `auto_import is not supported by shuttle serve`. `auto_import: false` is accepted and has no effect.

### Run lookup

Run ids are not scoped to a repo in the URL, so the server resolves them across stores:

- `GET /v1/runs/{id}`, resume, retry, cancel, approve, reject, logs, and artifacts call `resolveRun(id)`.
- `resolveRun` trims and lower-cases the id, then calls `ResolveRunID` on each loaded store:
  - `ErrRunIDTooShort` (prefix under 8 characters, not an exact match) → 400 immediately. Single-repo behavior is kept.
  - `ErrRunIDNotFound` in a store → that store has no match; keep going.
  - `ErrRunIDAmbiguous` in a store → 409.
  - Any other error → 500.
- Exactly one match across all stores → that repo's engine. Zero → 404. More than one → 409 (ambiguous across repos).
- A run's repo is returned in its JSON as `repo`.

Per-store reads are cheap (SQLite on local disk, one per repo). The cost of iterating stores is accepted for a single-user local server; an index is out of scope.

### Listing runs

`GET /v1/runs` keeps every existing filter: `agent`, `template`, `issue`, `model`, `status`, `since`, `parent`, `limit`. The new `repo` filter is added.

- If `repo` is set, the query runs against that repo's store only. Unknown repo → 404; errored repo → 503.
- Otherwise the same filters are applied to every loaded store with `Limit` set to the requested limit (default 20). Results are merged, sorted newest first by creation time, and truncated to the limit.
- `parent` is resolved with `resolveRun` across stores. The parent's repo scopes the query.
- Each run in the response carries `repo`.

### Single-flight and concurrency

The existing single-flight map (`internal/api/drive.go`) is keyed by run id on the server. It stays server-wide, so two runs in different repos drive in parallel and two drivers on the same run still get 409 `ErrRunDriving`. No new locking is needed beyond that.

### Remote mode

- **Validation at create:** a create with remote mode against a repo whose config has no valid `ate:` block (`cfg.Ate.Validate()` fails) returns 400 `remote mode: ...` before `StartRun`. Today this check runs during the drive; moving it to create is a deliberate change.
- **Client cache:** each `repoEngine` holds its own ate client, created on the first remote run for that repo and reused for later remote runs. Creation is guarded by a per-repo mutex so two concurrent first-runs dial once. This replaces today's per-run dial in `ensureRemoteRun` / `enableRemote`.
- **Shutdown:** `close()` closes every repo's store and cached ate client, not just one.

### API surface changes

| Route | Change |
|-------|--------|
| `POST /v1/runs` | Accepts `repo`; returns the run's `repo` in the body; `auto_import: true` → 400 |
| `GET /v1/runs` | Lists all repos; `repo` filter; each run carries `repo` |
| `GET /v1/repos` (new) | `[{ "repo": "owner/name", "path": "...", "status": "ready" \| "error", "error": "..." }]` |
| All run-scoped routes | Resolved via `resolveRun`; same bodies and status codes as today, plus the 400 and 409 rules above |
| `GET /openapi.yaml` | Updated to describe `repo`, `GET /v1/repos`, and the new error cases |

Async/`wait` semantics, artifacts sandboxing, and the 201/202/200 codes from the ergonomics epic are unchanged.

### Server options

| Option | Change |
|--------|--------|
| `CWD` | Removed. The served directory no longer exists; non-empty request `cwd` is still rejected. |
| `EnableRemote` | Removed. Remote setup is per repo (see Remote mode). |
| `LookupRepo` / `servedRepoLookup` | Replaced by the in-memory repo map. |
| `AutoImport` / `registerServedHook` | Removed (see decision 6). |
| `PipelineIDs` | Unchanged. |
| `Repos` (new) | The loaded repo map, built by `shuttle serve` at startup. |

### CLI

Unchanged. The CLI still builds one engine for its cwd. Serving multiple repos is an API/server concern only.

## Error handling

| Case | Response |
|------|----------|
| `repo` missing, several loaded | 400 `repo is required when multiple repos are served` |
| `repo` not registered | 404 |
| `repo` registered but errored at startup | 503 with load error |
| Issue repo not registered | 400 with `shuttle import` hint |
| Run id shorter than 8 characters | 400 `ErrRunIDTooShort` |
| Run id ambiguous within a store or across stores | 409 |
| Run id not found in any store | 404 (as today) |
| `auto_import: true` | 400 |
| Remote requested, repo has no valid `ate:` | 400 at create |
| Registered path missing at startup | Repo marked errored; server still starts |
| Two repos resolve to the same DB | Later repo marked errored; server still starts |
| Store open fails at startup | Logged; repo marked errored; server still starts |

## Testing

- **Startup:** two repos load; one with a broken `shuttle.yaml` is errored and others still serve; a registered path that no longer exists is errored and no directory is created; two repos with the same absolute `work_root` → second one errored.
- **Routing:** create with `repo` lands in that repo's store; unknown repo → 404; missing `repo` with two repos → 400; single repo defaults.
- **Issue runs:** issue repo matches `repo` → ok; mismatch → 400; unregistered → 400 with import hint.
- **Auto-import:** `auto_import: true` → 400; `auto_import: false` → accepted.
- **Lookup:** run id resolves to its repo; short prefix → 400; ambiguous within one store → 409; match in two stores → 409; not found in any store → 404.
- **Listing:** merge of two stores sorted newest first and truncated to the limit; each existing filter still applies across stores; `repo` filter restricts to one store; `parent` scopes to the parent's repo.
- **Concurrency:** runs in two repos drive at the same time; overlapping drive on one run → 409.
- **Remote:** remote create against a repo without `ate:` → 400 at create; two concurrent first remote runs in one repo dial the ate client once; shutdown closes every cached client.
- **Regression:** existing single-repo API tests pass with the default-to-only-repo rule.
- **OpenAPI:** `GET /openapi.yaml` describes `repo`, `GET /v1/repos`, and the new 400, 404, and 409 cases.

## Success criteria

1. One `shuttle serve` serves every registered repo; runs for each repo land in that repo's store.
2. Run-scoped routes work for any run id without the client knowing its repo.
3. A broken, missing, or store-sharing repo does not stop the server from serving the others.
4. Runs in different repos drive concurrently; single-flight still holds per run.
5. `make verify` passes.

## Documentation / ROADMAP

- ROADMAP: move Multi-repo serve from **Future** to **Next**, above the parked SDLC item. SDLC stays parked.
- README: document `repo` on create, `GET /v1/repos`, `auto_import` behavior, and the restart requirement for registry changes.
- After merge: move Multi-repo serve to **Shipped** and note clone-on-create is now unblocked.
