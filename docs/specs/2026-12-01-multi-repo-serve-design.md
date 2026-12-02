# Multi-repo serve — Design

**Status:** Draft for review (2026-12-01). Re-ranks Multi-repo serve to the ROADMAP Next item. Builds on API / CLI ergonomics (async mutations, single-flight drive, artifacts, OpenAPI) and zero-touch repo discovery. Follow-up to `docs/specs/2026-11-30-api-cli-ergonomics-design.md`, which deferred this work.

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
| 3 | Can runs in different repos run concurrently? | Yes. Single-flight still applies per run id. Each repo has its own store and work root, so runs do not share state. |
| 4 | Shared ate client? | No sharing. Each engine enables remote mode from its own repo's `shuttle.yaml` `ate:` block. A create with a remote flag against a repo without `ate:` returns 400. |
| 5 | Repo added to the registry while serving? | Not visible until restart. Documented limitation. |

## Architecture

```
HTTP client
    │
    ├─ GET  /v1/repos                         ──► list loaded repos + load errors
    ├─ POST /v1/runs {repo, ...}              ──► repoEngines[repo].StartRun + drive
    ├─ GET|POST /v1/runs/{id}[/...]           ──► find run across repo stores → that engine
    └─ GET  /openapi.yaml                     (registered before SPA Mount "/")

Server
    repos map[key]*repoEngine   key = lowercase owner/name
    repoEngine { path, app (cfg, store, engine), remoteEnabled bool, loadErr error }
```

### Startup

1. Read the global registry.
2. For each registered repo, call `openAppInDir(path)` to build its engine and store.
3. A repo that fails to load is logged and kept in the map with `loadErr` set. It is not fatal. Create requests for it return 503 with the load error. `GET /v1/repos` reports it.
4. If no repos load, `shuttle serve` still starts and every create returns 503 with a clear message.

`shuttle serve` keeps its existing `127.0.0.1:8080` binding. The cwd-based `openApp()` call is replaced by the registry loop.

### Repo selection

- `POST /v1/runs` requires `repo` (`owner/name`) unless exactly one repo is loaded, in which case it defaults to that repo.
- Unknown repo → 404 `repo not registered: owner/name`.
- Repo present but failed to load → 503.
- Issue runs: the issue's `owner/name` must match the `repo` field when both are set; if `repo` is omitted, the issue's repo is used. Unregistered → 400, as today's served-repo mismatch.
- `spec_path` runs: `repo` is required when more than one repo is loaded.
- Any non-empty request `cwd` still returns 400.

### Run lookup

Run ids are not scoped to a repo in the URL, so the server resolves them across stores:

- `GET /v1/runs/{id}`, resume, retry, cancel, approve, reject, logs, and artifacts call `resolveRun(id)`.
- `resolveRun` resolves the id prefix in each loaded store. Exactly one match → that repo's engine. Zero → 404. More than one → 409 (ambiguous prefix).
- `GET /v1/runs` lists runs across all repos, each entry gaining a `repo` field. An optional `repo` query param filters to one repo.
- A run's repo is also returned in its JSON as `repo`.

Per-store reads are cheap (SQLite on local disk, one per repo). The cost of iterating stores is accepted for a single-user local server; an index is out of scope.

### Single-flight and concurrency

The existing single-flight map is already keyed by run id on the server. It stays server-wide, so two runs in different repos drive in parallel and two drivers on the same run still get 409 `ErrRunDriving`. No new locking is needed beyond that.

### Remote mode

`EnableRemote` becomes per engine. The ate client is created from the repo's own `ate:` config the first time a remote run is created for that repo, as today but scoped to the repo. Remote-enabled repos are tracked on the `repoEngine`.

### API surface changes

| Route | Change |
|-------|--------|
| `POST /v1/runs` | Accepts `repo`; returns the run's `repo` in the body |
| `GET /v1/runs` | Lists all repos; optional `repo` filter; each run carries `repo` |
| `GET /v1/repos` (new) | `[{ "repo": "owner/name", "path": "...", "status": "ready" | "error", "error": "..." }]` |
| All run-scoped routes | Resolved via `resolveRun`; same bodies and status codes as today |
| `GET /openapi.yaml` | Updated to describe `repo` and `GET /v1/repos` |

Async/`wait` semantics, artifacts sandboxing, and the 201/202/200 codes from the ergonomics epic are unchanged.

### CLI

Unchanged. The CLI still builds one engine for its cwd. Serving multiple repos is an API/server concern only.

## Error handling

| Case | Response |
|------|----------|
| `repo` missing, several loaded | 400 `repo is required when multiple repos are served` |
| `repo` not registered | 404 |
| `repo` registered but failed to load | 503 with load error |
| Run id ambiguous across stores | 409 |
| Run id not found | 404 (as today) |
| Remote requested, repo has no `ate:` | 400 |
| Store open fails at startup | Logged; repo marked error; server still starts |

## Testing

- **Startup:** two repos load; one with a broken `shuttle.yaml` is marked error and others still serve.
- **Routing:** create with `repo` lands in that repo's store; unknown repo → 404; missing `repo` with two repos → 400; single repo defaults.
- **Issue runs:** issue repo matches `repo` → ok; mismatch → 400; unregistered → 400.
- **Lookup:** run id resolves to its repo; ambiguous prefix → 409; list merges runs with `repo` field and filters.
- **Concurrency:** runs in two repos drive at the same time; overlapping drive on one run → 409.
- **Remote:** remote create against repo without `ate:` → 400.
- **Regression:** existing single-repo API tests pass with the default-to-only-repo rule.
- **OpenAPI:** `GET /openapi.yaml` describes `repo`, `GET /v1/repos`, and the 409 ambiguity case.

## Success criteria

1. One `shuttle serve` serves every registered repo; runs for each repo land in that repo's store.
2. Run-scoped routes work for any run id without the client knowing its repo.
3. A broken repo does not stop the server from serving the others.
4. Runs in different repos drive concurrently; single-flight still holds per run.
5. `make verify` passes.

## Documentation / ROADMAP

- ROADMAP: move Multi-repo serve from **Future** to **Next**, and park the SDLC pipeline per its existing note.
- README: document `repo` on create, `GET /v1/repos`, and the restart requirement for registry changes.
- After merge: move Multi-repo serve to **Shipped** and note clone-on-create is now unblocked.
