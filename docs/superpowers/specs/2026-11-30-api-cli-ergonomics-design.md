# API / CLI Ergonomics — Design

**Status:** Approved for planning (2026-11-30, rev 3 — second design review). Builds on shipped API/CLI run parity and local web dashboard. Closes follow-ups deferred from `docs/superpowers/specs/2026-10-16-api-cli-run-parity-design.md`.

## Amendments log

- **rev 3:** Second review — drive **acquire-before-schedule** protocol (no prepare-then-failed-acquire orphan); single-flight key is the run **being driven** (new id on retry); API returns **409** via typed/`ErrRunDriving` at the server layer (not stringly `recoveryHTTPStatus`); smoke polls until `blocked|succeeded|failed|cancelled` (not merely `!= running`); **API test helpers must default to `?wait=1`** so existing create/resume/retry assertions keep working, with dedicated async tests; pin OpenAPI `Content-Type: application/yaml`; note Cancel still works under detached drive ctx because stage cancels derive from that ctx.
- **rev 2:** Design review — reject any non-empty API `cwd`; Server single-flight; OpenAPI before SPA; artifacts `*` route; retry compact JSON; resume/approve **202**; smoke + dashboard timeouts in scope; panic-recover; shutdown stranding; prepare-then-drive.
- **rev 1:** Initial approved design.

## Problem

After run parity and the dashboard:

1. **`req.CWD` hole (spec-only path)** — a client can send `cwd` pointing at another checkout while the run still uses the served repo’s DB, `shuttle.yaml`, and work root.
2. **Blocking mutations** — `POST /v1/runs`, resume, retry, and approve call `RunUntilBlockOrDone` (directly or inside `ResumeRun` / `RetryRun`) on the request context, so HTTP can hang for minutes. The dashboard uses multi-minute timeouts; disconnect mid-wait leaves the engine mid-flight with no cleaner contract than “poll later.”
3. **Artifacts are CLI-only** — `shuttle artifacts` lists/prints `<runDir>/artifacts`; HTTP clients (and a future dashboard artifact view) have no equivalent.
4. **No OpenAPI** — `/v1` has no machine-readable contract.

Multi-repo serve (per-repo engine + long-lived registry) remains a separate follow-up and is **out of this epic**.

## Goal

Ship **API / CLI ergonomics** as the active ROADMAP Next item:

| Slice | Outcome |
|-------|---------|
| A — CWD trust | Create always binds the served cwd; any non-empty request `cwd` → 400 |
| B — Async mutations | Create / resume / approve / retry return promptly by default; engine continues in-process; `?wait=1` preserves blocking |
| C — Artifacts API | List + fetch by name under `/v1/runs/{id}/artifacts`, sandboxed like stage logs |
| D — OpenAPI | Checked-in YAML covering `/v1`, served from `shuttle serve` |
| E — Callers | Dashboard drops long mutation timeouts; smoke + API tests updated for async default |

**Delivery:** one branch (`feat/api-cli-ergonomics`) with **stacked commits** in order A → B → C → D → docs/callers (ROADMAP already updated on the branch; README + smoke + dashboard timeouts in the final stack).

## Non-goals

- Multi-repo / per-request engine binding / registry browser
- Explicit job resource (`/v1/jobs/...`)
- SSE / WebSocket streaming
- Spec body upload / paste API
- Dashboard artifact browser UI (HTTP endpoints only)
- Rewriting local CLI to speak HTTP (CLI still drives the engine in-process and always waits)
- Auth / multi-user
- OpenAPI codegen
- SDLC dogfood (parked on ROADMAP; not blocking this epic)
- Graceful drain of in-flight drives on `shuttle serve` shutdown (accepted localhost tradeoff; runs may strand mid-flight on process exit — same class of risk as killing a blocking curl today)

## Architecture

```
HTTP client / dashboard
        │
        ├─ POST /v1/runs[?wait=1]                 ──► StartRun + drive
        ├─ POST .../resume|retry|approve[?wait=1] ──► prepare + drive
        ├─ GET  /v1/runs/{id}                     (poll status)
        ├─ GET  /v1/runs/{id}/artifacts
        ├─ GET  /v1/runs/{id}/artifacts/*          (name may contain /)
        └─ GET  /openapi.yaml                     (registered before SPA Mount "/")
```

### Prepare then drive

Today `ResumeRun` and `RetryRun` call `RunUntilBlockOrDone` at the end. Async requires a **prepare** step that returns the run id (and retry warnings) without driving, then a **drive** step:

| Surface | Behavior |
|---------|----------|
| CLI | Unchanged: prepare + wait on request/`cmd` context (always block until gate/terminal) |
| API default | prepare → acquire → start drive on detached ctx → return |
| API `?wait=1` | prepare → acquire → drive on request ctx → return |

Prefer small engine helpers (e.g. `ResumePrepare` + existing `RunUntilBlockOrDone`, or an options flag) over duplicating reset/archive logic in the API package. CLI keeps a thin wrapper that always drives with wait.

### Single-flight drive (required)

`Engine.RunUntilBlockOrDone` / `Tick` have **no** mutual exclusion today. Two concurrent drivers on the same `runID` can corrupt stage state.

The **API Server** tracks in-flight drives keyed by the **run id being driven** (for retry: the **new** run id, not the parent):

```
prepare (StartRun / ResumePrepare / Approve / RetryPrepare)
acquire(runID)          // fail → 409 ErrRunDriving; run must not be left "running" without a driver
if wait:
  drive(req.Context()); release; return body with prior status codes
else:
  go func() { defer release; defer recover+log; drive(background) }()
  return 201/202 body    // slot owned by goroutine
```

Rules:

- **Acquire before scheduling drive**, after prepare that is safe to leave idle only if acquire cannot fail for a fresh id. For resume/approve (status already `running`), acquire **must** succeed before the handler returns; if acquire fails, return **409** and do **not** claim async success — prefer ordering so a just-prepared resume is the only candidate (existing “cannot resume” checks first). If a theoretical acquire failure happens after prepare left the run `running`, the handler must either drive synchronously on the request ctx or return 500 with a clear error after logging — never 202 with no driver. Practical approach: acquire immediately after prepare; conflicts are rare (double-submit while already driving) and map to 409 when the first driver still holds the slot (e.g. overlapping approve+resume should not both prepare).
- Release when `RunUntilBlockOrDone` returns (success or error), including after panic recover.
- Background goroutine must `recover`, log, and release.
- Return **409** with typed `ErrRunDriving` (or API-local equivalent) from the acquire path — wire explicitly in the handler; do **not** depend on `recoveryHTTPStatus` substring matching.
- Cancel is not a second driver: `Cancel` invokes the stage cancel func derived from the **drive** ctx (`context.WithCancel(ctx)` in `Tick`). Detached `context.Background()` (or server-lifetime ctx) as the drive parent is fine; Cancel keeps working.

## A — CWD trust

On `POST /v1/runs`:

1. If `req.CWD` is non-empty → **400** `cwd is not supported; runs use the served repository` (do not special-case “same path” via `SameFile`).
2. Always set create cwd to the server’s served cwd (`s.cwd` / `Options.CWD`), never `req.CWD`.
3. Empty or omitted `cwd` → OK.
4. Issue path keeps the existing served-repo `LookupRepo` check (unchanged).
5. Absolute `spec_path` rule unchanged.
6. CLI unchanged (process cwd).

## B — Async mutations

### Default (no `wait`)

After successful prepare + acquire:

- **Create / retry** → **201** with response body immediately (retry keeps today’s compact JSON: `id`, `parent_run_id`, `status`, `warnings` — not full `writeRun`)
- **Resume / approve** (after approve marks the gate and sets run running) → **202** with full run JSON via `writeRun`

Then drive under the single-flight slot on a detached context. Stage timeouts remain inside the engine.

Create’s initial persisted status is already `running` (`StartRun`); async responses may show `running` before the first Tick finishes — clients must poll.

**API break:** resume/approve success without `wait` changes from **200** to **202**. Clients that use `res.ok` (dashboard) keep working; clients that require exactly 200 must accept 202 or pass `wait=1`.

### `?wait=1` / `?wait=true`

Preserve today’s blocking behavior and status codes:

- Create / retry → **201** after drive returns  
- Resume / approve → **200** after drive returns  

Parse case-insensitively; only `1` / `true` enable wait; absent/other → async. Errors from `RunUntilBlockOrDone` still map to **500** when `wait` is set. On async default, drive errors are **not** returned on the POST (client polls).

### Other mutations

- **Reject** — sync; no drive; **200** as today  
- **Cancel** — unchanged (fast); stops in-flight stage work via existing Cancel  

### Failure surfacing

After an async return, progress and failures appear on subsequent `GET /v1/runs/{id}` (status, stages, logs).

### Callers (in scope)

- **Dashboard:** stop using `longTimeoutMs` for create / resume / retry / approve / reject; use the default ~30s client timeout. Keep detail polling. Treat 202 like success (`res.ok`).
- **`examples/scripts/smoke-test-app.sh`:** after create / resume / retry, **poll** `GET /v1/runs/{id}` until status is one of `blocked`, `succeeded`, `failed`, `cancelled` (with a timeout). Do **not** treat “not `running`” alone as done (`pending` is unused on create today but blocked is a success stop for the smoke gate path). Alternatively pass `wait=1`; prefer polling so default async is exercised.
- **API tests:** `createRun` helpers and any POST create/resume/retry/approve that assert completed stage outcomes must use **`?wait=1`** (or poll). Add separate tests for async return-before-completion and single-flight 409. Without this, most of `server_test.go` breaks when the default becomes async.

## C — Artifacts API

Mirror `shuttle artifacts <run-id> [name]`:

| Method | Path | Response |
|--------|------|----------|
| GET | `/v1/runs/{id}/artifacts` | `{ "artifacts": [ { "name": "plan/summary", "size": 123 } ] }` |
| GET | `/v1/runs/{id}/artifacts/*` | Raw body for wildcard name (e.g. `plan/summary`) |

Register list route before the wildcard route. Resolve name from chi’s `*` param (trim leading `/`).

Rules:

- Resolve files only under `<runDir>/artifacts`
- Apply the same absolute/clean/`Rel` + symlink evaluation escape checks as stage logs (`internal/api/log.go`)
- Cap bytes read (reuse `MaxLogBytes`); set `X-Shuttle-Truncated: true` when truncated
- **404** if run or artifact missing; **400** on empty name or escape
- Content-Type for get-by-name: **`application/octet-stream`** (no sniffing)

Extract list (+ path join for a named artifact) into `internal/artifact` (package already owns run artifact layout) for CLI and API. CLI `artifacts` command becomes a thin wrapper.

## D — OpenAPI

- Hand-written `api/openapi.yaml` describing `/v1` after this epic (runs, resume/retry/cancel/approve/reject, stage logs, artifacts, pipelines, `wait` query, error shape `{ "error": "..." }`, async status codes)
- Serve at **`GET /openapi.yaml`** registered on the chi router **before** `r.Mount("/", ui.Handler())` so the SPA fallback does not swallow it
- Content-Type: **`application/yaml`**
- No codegen
- README links the file path and `http://127.0.0.1:8080/openapi.yaml`
- Prefer writing the complete YAML in the OpenAPI stacked commit once routes exist

## Testing

- **CWD:** any non-empty `cwd` → 400; omitted → create uses served cwd; issue mismatch still 400 before fetch
- **Async:** without `wait`, handler returns while a slow stage is still running; poll/`GetRun` eventually shows expected status; with `wait=1`, response after block/gate; status codes 201/202/200 as specified
- **Single-flight:** overlapping drive → **409**, no panic, no dual Tick
- **Retry body:** async and wait both preserve warnings JSON shape
- **Artifacts:** list/get happy path; missing; `../` escape; truncation header; nested name via `*`
- **OpenAPI:** `GET /openapi.yaml` → 200 `application/yaml`; `GET /v1/runs` still JSON; SPA deep link still HTML
- **Regression:** existing API recovery/create tests pass via `wait=1` on helpers; dedicated async + 409 tests added
- **Dashboard / smoke:** timeouts and poll loop updated

## Documentation / ROADMAP

- ROADMAP on this branch already lists Ergonomics as active Next and parks SDLC; keep that aligned through merge
- README: drop “POSTs can take minutes”; document CWD rejection (not merely “ignored for issue runs”); async default + `wait`; artifacts routes; OpenAPI URL; resume/approve **202**
- After merge: dashboard shipped blurb can drop long-POST note

## Success criteria

1. Create cannot bind a foreign cwd; non-empty `cwd` → 400.  
2. Default create / resume / approve / retry return promptly under single-flight drive; `wait=1` preserves blocking + prior success status codes.  
3. Artifacts list/get match CLI naming and sandboxing.  
4. OpenAPI is checked in and served without SPA shadowing.  
5. Dashboard mutation timeouts are normal; smoke works with async default; API tests use `wait=1` where they assert completion.  
6. ROADMAP reflects Ergonomics as active Next; SDLC parked; multi-repo not in this epic.  
7. `make verify` passes.

## Stacked commit plan

1. `fix(api): reject non-empty cwd on create`  
2. `feat(api): async create/resume/approve/retry with wait and single-flight drive` (includes API test helper `wait=1` + async/409 tests)  
3. `feat(api): artifacts list and get endpoints`  
4. `docs(api): OpenAPI for /v1 and serve /openapi.yaml`  
5. `fix(web,scripts): async callers + README` (dashboard timeouts, smoke poll, README; ROADMAP already on branch)
)
