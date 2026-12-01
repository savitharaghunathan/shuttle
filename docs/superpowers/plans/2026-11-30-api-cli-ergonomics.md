# API / CLI Ergonomics Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close localhost API trust/usability gaps: reject client `cwd`, make create/resume/approve/retry non-blocking by default with `?wait=1`, expose artifacts over HTTP, publish OpenAPI, and update dashboard/smoke callers.

**Architecture:** API Server owns single-flight drive scheduling after engine prepare helpers. Shared artifact listing moves into `internal/artifact`. OpenAPI is a checked-in YAML file served before the SPA mount. Callers (dashboard timeouts, smoke poll, API test `wait=1`) land with or right after async.

**Tech Stack:** Go 1.26, chi, `net/http`/`httptest`, existing `pipeline`/`store`/`artifact` packages, Vite/React dashboard (timeout-only change), bash smoke script.

**Spec:** [`docs/superpowers/specs/2026-11-30-api-cli-ergonomics-design.md`](../specs/2026-11-30-api-cli-ergonomics-design.md) (rev 3)

## Global Constraints

- Go module: `github.com/savitharaghunathan/shuttle`
- Prefer MIT / Apache-2.0 OSS; do not add GPL/proprietary deps
- Prefer go-git over git CLI (unchanged by this plan)
- Localhost API remains unauthenticated
- Do **not** add `Co-authored-by: Cursor` / `Assisted-by: Cursor`; ask the user for any attribution trailers before committing
- Stacked commits on `feat/api-cli-ergonomics` in task order; do not merge a half-stack that breaks `make verify`
- Tests that touch go-git or `$TMPDIR` may fail inside a sandbox; run Go suites unsandboxed when needed

---

## File Map

| File | Responsibility |
|------|----------------|
| `internal/api/server.go` | CWD reject; `wait` query; drive helper; route wiring; OpenAPI route |
| `internal/api/drive.go` | `ErrRunDriving`, acquire/release, `parseWait`, `driveRun` (wait vs async) |
| `internal/api/drive_test.go` | wait parse + single-flight unit tests if extracted |
| `internal/api/server_test.go` | CWD, async, wait=1 helpers, 409, artifacts, OpenAPI |
| `internal/api/artifacts.go` | list/get handlers + sandboxed read |
| `internal/pipeline/recovery.go` | `ResumePrepare`, `RetryPrepare` (no embedded drive); thin `ResumeRun`/`RetryRun` wrappers for CLI |
| `internal/pipeline/recovery_test.go` / engine tests | prepare-without-drive coverage |
| `internal/artifact/list.go` | `Entry`, `List`, `Find` moved from CLI |
| `internal/artifact/list_test.go` | list/find tests (moved/adapted from CLI) |
| `internal/cli/artifacts.go` | thin wrapper over `artifact.List` |
| `api/openapi.yaml` | hand-written OpenAPI 3 for `/v1` + `/openapi.yaml` |
| `web/src/api/client.ts` | drop `longTimeoutMs` usage (or delete export if unused) |
| `web/src/pages/NewRun.tsx` | default timeout on create |
| `web/src/components/ActionBar.tsx` | default timeouts on mutations |
| `examples/scripts/smoke-test-app.sh` | poll until gate/terminal |
| `README.md` | CWD, async/`wait`, artifacts, OpenAPI, 202 |

ROADMAP already updated on this branch in the design commit.

---

### Task 1: Reject non-empty `cwd` on create

**Files:**
- Modify: `internal/api/server.go` (`createRun`)
- Modify: `internal/api/server_test.go`

**Interfaces:**
- Produces: create always uses `s.cwd` for `StartRun` / `ResolveInput` fallback; non-empty `req.CWD` → 400

- [ ] **Step 1: Write the failing tests**

```go
func TestCreateRunRejectsNonEmptyCWD(t *testing.T) {
	env := newParityEnv(t) // use existing demo/create test harness in server_test.go
	resp := env.post("/v1/runs", `{"template_id":"demo","cwd":"/tmp/other"}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s want 400", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "cwd is not supported") {
		t.Fatalf("body=%s", resp.Body.String())
	}
}

func TestCreateRunOmitsCWDUsesServed(t *testing.T) {
	env := newParityEnv(t)
	resp := env.post("/v1/runs?wait=1", `{"template_id":"demo"}`)
	// After Task 1 only, wait may not exist yet — use blocking create as today.
	// Prefer asserting without wait in Task 1 (still blocking). In Task 2, switch helpers to wait=1.
	if resp.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	var got struct {
		CWD string `json:"cwd"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &got)
	if got.CWD != env.cwd { // harness must expose served cwd
		t.Fatalf("cwd=%q want served %q", got.CWD, env.cwd)
	}
}
```

Adapt to the actual test harness names in `server_test.go` (parity env or inline engine setup like `TestCreateRunAndGetStatus`). For Task 1, keep today’s blocking create (no `wait` yet).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/api/ -run 'TestCreateRunRejectsNonEmptyCWD|TestCreateRunOmitsCWDUsesServed' -count=1`

Expected: FAIL (reject test fails because cwd still accepted / used)

- [ ] **Step 3: Implement CWD reject + force served cwd**

In `createRun`, immediately after decode / template_id checks:

```go
if strings.TrimSpace(req.CWD) != "" {
	writeError(w, http.StatusBadRequest, errors.New("cwd is not supported; runs use the served repository"))
	return
}
```

Change resolve options to never use `req.CWD`:

```go
opts := runinput.Options{FallbackCWD: s.cwd, FetchSpec: s.fetchSpec}
```

And `StartRun` cwd remains `in.CWD` (which will be `s.cwd` on the spec-only path).

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/api/ -run 'TestCreateRunRejectsNonEmptyCWD|TestCreateRunOmitsCWDUsesServed|TestCreate' -count=1`

Expected: PASS for new tests; existing create tests still pass

- [ ] **Step 5: Commit**

```bash
git add internal/api/server.go internal/api/server_test.go
git commit -m "$(cat <<'EOF'
fix(api): reject non-empty cwd on create

EOF
)"
```

---

### Task 2: Async mutations + `wait` + single-flight + engine prepare

**Files:**
- Create: `internal/api/drive.go`
- Create: `internal/api/drive_test.go` (optional if covered in server_test)
- Modify: `internal/api/server.go` (create/resume/retry/approve)
- Modify: `internal/api/server_test.go` (helpers default `wait=1`; async + 409 tests)
- Modify: `internal/pipeline/recovery.go` (split prepare vs drive)
- Modify: `internal/cli/root.go` only if Resume/Retry wrappers change signatures (keep CLI waiting)
- Modify: pipeline recovery/engine tests as needed

**Interfaces:**
- Produces:
  - `var ErrRunDriving = errors.New("run is already driving")`
  - `func parseWait(q url.Values) bool` — true for `1`/`true` (case-insensitive)
  - `func (s *Server) beginDrive(runID string) error` — acquire or `ErrRunDriving`
  - `func (s *Server) drive(ctx context.Context, runID string, wait bool) error` — wait: run + release; async: goroutine + release on finish; recover panics
  - `func (e *Engine) ResumePrepare(ctx context.Context, runID string) error` — today’s ResumeRun without final `RunUntilBlockOrDone`
  - `func (e *Engine) RetryPrepare(ctx context.Context, runID string, p RetryParams) (RetryResult, error)` — StartRun + warnings, no drive
  - `ResumeRun` / `RetryRun` = prepare + `RunUntilBlockOrDone` (CLI unchanged behavior)

- [ ] **Step 1: Split engine prepare helpers (TDD)**

Add/adjust a recovery test that `ResumePrepare` sets stages ready and status running **without** completing the pipeline when the test does not call `RunUntilBlockOrDone`.

Refactor:

```go
func (e *Engine) ResumePrepare(ctx context.Context, runID string) error {
	// existing ResumeRun body through UpdateRunStatus(...Running)
	// do NOT call RunUntilBlockOrDone
	return nil
}

func (e *Engine) ResumeRun(ctx context.Context, runID string) error {
	if err := e.ResumePrepare(ctx, runID); err != nil {
		return err
	}
	return e.RunUntilBlockOrDone(ctx, runID)
}
```

Same pattern for `RetryPrepare` / `RetryRun` (move `RunUntilBlockOrDone` out of prepare).

Run: `go test ./internal/pipeline/ -count=1`  
Expected: PASS after refactor

- [ ] **Step 2: Write failing API async / wait / 409 tests**

Update `recoveryTestEnv.createRun` and any direct `POST /v1/runs` completion assertions to use `?wait=1`.

```go
func (e *recoveryTestEnv) createRun(body string) (id, status string) {
	e.t.Helper()
	resp := e.post("/v1/runs?wait=1", body)
	// ... unchanged assertions on 201
}

func TestCreateRunAsyncReturnsBeforeCompletion(t *testing.T) {
	// Register a fake worker that blocks until a channel is closed.
	// POST /v1/runs without wait → 201 quickly with status running.
	// Close channel; poll GET until succeeded.
}

func TestResumeApproveAsyncStatusCodes(t *testing.T) {
	// Gate template or demo+manual if available; without wait expect 202 on resume/approve success paths.
}

func TestDriveSingleFlightConflict(t *testing.T) {
	// Start async create with blocking worker holding drive slot.
	// Second resume/drive attempt on same id → 409 body contains "already driving".
}
```

Also add `TestParseWait` in `drive_test.go`:

```go
func TestParseWait(t *testing.T) {
	cases := map[string]bool{"": false, "1": true, "true": true, "TRUE": true, "0": false, "yes": false}
	for in, want := range cases {
		q := url.Values{}
		if in != "" {
			q.Set("wait", in)
		}
		if got := parseWait(q); got != want {
			t.Fatalf("wait=%q got %v want %v", in, got, want)
		}
	}
}
```

- [ ] **Step 3: Run async tests to verify they fail**

Run: `go test ./internal/api/ -run 'TestCreateRunAsync|TestDriveSingleFlight|TestParseWait|TestResumeApproveAsync' -count=1`

Expected: FAIL (async not implemented)

- [ ] **Step 4: Implement drive helper + wire handlers**

`internal/api/drive.go`:

```go
package api

import (
	"context"
	"errors"
	"log"
	"net/url"
	"strings"
	"sync"
)

var ErrRunDriving = errors.New("run is already driving")

func parseWait(q url.Values) bool {
	v := strings.ToLower(strings.TrimSpace(q.Get("wait")))
	return v == "1" || v == "true"
}

func (s *Server) beginDrive(runID string) error {
	s.driveMu.Lock()
	defer s.driveMu.Unlock()
	if s.driving == nil {
		s.driving = make(map[string]struct{})
	}
	if _, ok := s.driving[runID]; ok {
		return ErrRunDriving
	}
	s.driving[runID] = struct{}{}
	return nil
}

func (s *Server) endDrive(runID string) {
	s.driveMu.Lock()
	delete(s.driving, runID)
	s.driveMu.Unlock()
}

// scheduleDrive acquires the slot then waits or starts a goroutine.
// On ErrRunDriving, returns that error without driving.
func (s *Server) scheduleDrive(reqCtx context.Context, runID string, wait bool) error {
	if err := s.beginDrive(runID); err != nil {
		return err
	}
	if wait {
		defer s.endDrive(runID)
		return s.engine.RunUntilBlockOrDone(reqCtx, runID)
	}
	go func() {
		defer s.endDrive(runID)
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("shuttle: drive panic run %s: %v", runID, rec)
			}
		}()
		_ = s.engine.RunUntilBlockOrDone(context.Background(), runID)
	}()
	return nil
}
```

Add to `Server`:

```go
driveMu sync.Mutex
driving map[string]struct{}
```

**createRun:** after `StartRun`, `wait := parseWait(r.URL.Query())`; `scheduleDrive`; on `ErrRunDriving` → 409; on wait drive error → 500; then `writeRun` with 201. For async, writeRun **after** successful schedule (run exists, status running).

**resumeRun:** `ResumePrepare` then `scheduleDrive`; wait → 200 `writeRun`; async → 202 `writeRun`; prepare errors keep `recoveryHTTPStatus`.

**retryRun:** `RetryPrepare` then `scheduleDrive(newID)`; preserve compact JSON; wait vs async both 201; drive wait errors → 500 with warnings if partial (match today’s RetryRun error+id behavior as closely as practical).

**approve path in decideRun:** after successful `Approve`, `scheduleDrive`; wait → 200; async → 202.

Map `errors.Is(err, ErrRunDriving)` → 409 in those handlers.

- [ ] **Step 5: Run API + pipeline tests**

Run: `go test ./internal/api/ ./internal/pipeline/ -count=1`

Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add internal/api/drive.go internal/api/drive_test.go internal/api/server.go internal/api/server_test.go \
  internal/pipeline/recovery.go internal/pipeline/*.go internal/cli/root.go
git commit -m "$(cat <<'EOF'
feat(api): async create/resume/approve/retry with wait and single-flight

EOF
)"
```

---

### Task 3: Artifacts list + get endpoints

**Files:**
- Create: `internal/artifact/list.go`
- Create: `internal/artifact/list_test.go`
- Modify: `internal/cli/artifacts.go` (+ keep CLI tests working)
- Create: `internal/api/artifacts.go`
- Modify: `internal/api/server.go` (routes)
- Modify: `internal/api/server_test.go`

**Interfaces:**
- Produces:
  - `type Entry struct { Name string; Path string; Size int64 }`
  - `func List(runDir string) ([]Entry, error)`
  - `func Find(entries []Entry, name string) []Entry` — same match rules as today’s CLI `printArtifact`
  - `GET /v1/runs/{id}/artifacts`
  - `GET /v1/runs/{id}/artifacts/*`

- [ ] **Step 1: Move list logic with failing/adapted tests**

Port `TestListArtifactsFlattensStageDirs` to `internal/artifact/list_test.go` using `artifact.List`. Implement `List` by moving code from `cli.listArtifacts`. Update CLI to call `artifact.List` and map types.

Run: `go test ./internal/artifact/ ./internal/cli/ -run Artifact -count=1`  
Expected: PASS

- [ ] **Step 2: Write failing API artifact tests**

```go
func TestGetArtifactsListAndFile(t *testing.T) {
	// create run with wait=1 demo; write an extra file under runDir/artifacts/plan/summary if needed
	// GET /v1/runs/{id}/artifacts → 200 JSON names
	// GET /v1/runs/{id}/artifacts/plan/summary → 200, Content-Type application/octet-stream
}

func TestGetArtifactRejectsEscape(t *testing.T) {
	// GET .../artifacts/..%2F..%2Fetc/passwd or path with .. → 400
}
```

Reuse sandboxing patterns from `internal/api/log.go` (`readStageLog` relative checks). Prefer a shared internal helper or duplicate the abs/clean/EvalSymlinks checks against `filepath.Join(runDir, "artifacts")` as the root.

Cap with `MaxLogBytes`; set `X-Shuttle-Truncated: true` when truncated.

- [ ] **Step 3: Run API artifact tests to verify fail**

Run: `go test ./internal/api/ -run Artifact -count=1`  
Expected: FAIL (404 route)

- [ ] **Step 4: Implement handlers + routes**

Register **before** `{id}` conflicts are fine as more specific paths:

```go
r.Get("/v1/runs/{id}/artifacts", s.listArtifacts)
r.Get("/v1/runs/{id}/artifacts/*", s.getArtifact)
```

`getArtifact`: `name := strings.TrimPrefix(chi.URLParam(r, "*"), "/")`

- [ ] **Step 5: Run tests**

Run: `go test ./internal/api/ ./internal/artifact/ ./internal/cli/ -count=1`  
Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add internal/artifact/list.go internal/artifact/list_test.go internal/cli/artifacts.go internal/cli/artifacts_test.go \
  internal/api/artifacts.go internal/api/server.go internal/api/server_test.go
git commit -m "$(cat <<'EOF'
feat(api): artifacts list and get endpoints

EOF
)"
```

---

### Task 4: OpenAPI document + serve `/openapi.yaml`

**Files:**
- Create: `api/openapi.yaml`
- Modify: `internal/api/server.go` (embed or read; register route before SPA)
- Modify: `internal/api/server_test.go`

**Interfaces:**
- Produces: `GET /openapi.yaml` → 200, `Content-Type: application/yaml`, body from `api/openapi.yaml`

- [ ] **Step 1: Write failing serve test**

```go
func TestOpenAPIServed(t *testing.T) {
	handler := NewHandler(eng, Options{CWD: dir, PipelineIDs: []string{"demo"}})
	req := httptest.NewRequest(http.MethodGet, "/openapi.yaml", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/yaml") {
		t.Fatalf("Content-Type=%q", ct)
	}
	if !strings.Contains(rec.Body.String(), "openapi:") {
		t.Fatalf("body missing openapi doc")
	}
}
```

- [ ] **Step 2: Run test to verify fail**

Run: `go test ./internal/api/ -run TestOpenAPIServed -count=1`  
Expected: FAIL (SPA HTML or 404)

- [ ] **Step 3: Add `api/openapi.yaml` + serve it**

Use `//go:embed` from a tiny `internal/api/openapi_embed.go` pointing at `../../api/openapi.yaml`, **or** embed from `api/` via a file under `api` with embed in `internal/api` — Go embed cannot leave module path oddly; preferred:

```go
// internal/api/openapi_embed.go
package api

import _ "embed"

//go:embed openapi.yaml
var openAPIDoc []byte
```

Place the YAML at `internal/api/openapi.yaml` **or** keep `api/openapi.yaml` at repo root and embed via a copy — **spec says `api/openapi.yaml`**. Embed from `internal/api` with:

Option A (matches spec path): put the real file at `api/openapi.yaml` and in `server.go` read via `os.ReadFile` only in tests… better:

```go
//go:embed all:openapi
var openAPIFS embed.FS // internal/api/openapi/openapi.yaml copied
```

**Plan decision (lock it):** keep canonical file at **`api/openapi.yaml`**. Add generate-free embed bridge:

```go
// internal/api/doc.go
//go:embed ../../api/openapi.yaml
```

Go **forbids** `../` in embed paths. Therefore: canonical path `api/openapi.yaml` for humans/README, and **also** `internal/api/openapi.yaml` identical content embedded — OR only `api/openapi.yaml` served by reading from disk relative to executable (bad). **Chosen:** store the file at `api/openapi.yaml` and duplicate-embed by placing the same content at `internal/api/openapi.yaml` for `//go:embed openapi.yaml`, with a test that `bytes.Equal` both… Too heavy.

**Simpler locked choice:** single file `api/openapi.yaml`. Serve with:

```go
//go:embed openapi.yaml
```

and **put the file at `internal/api/openapi.yaml`**, while README documents it as the OpenAPI source path `internal/api/openapi.yaml` — **deviate from spec path** OR move to `api/openapi.yaml` and use a `//go:generate cp` — YAGNI.

**Final:** place OpenAPI at **`api/openapi.yaml`**. In `NewHandler`, register:

```go
r.Get("/openapi.yaml", func(w http.ResponseWriter, r *http.Request) {
	http.ServeFile(w, r, openAPIPath)
})
```

That’s fragile for installed binaries. **Use embed from `api` package:**

Create `api/doc.go`:

```go
package api

import _ "embed"

//go:embed openapi.yaml
var OpenAPI []byte
```

Module path: `github.com/savitharaghunathan/shuttle/api` — check if `api/` exists; if not, create it. Handler:

```go
import shuttleapi "github.com/savitharaghunathan/shuttle/api"

r.Get("/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(shuttleapi.OpenAPI)
})
```

Register **before** `r.Mount("/", ui.Handler())`.

YAML must document paths for runs, wait query, 201/202, artifacts, logs, pipelines, error object.

- [ ] **Step 4: Run tests + SPA shadow regression**

Run: `go test ./internal/api/ -run 'TestOpenAPIServed|TestSPADoesNotShadowAPI' -count=1`  
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add api/openapi.yaml api/doc.go internal/api/server.go internal/api/server_test.go
git commit -m "$(cat <<'EOF'
docs(api): OpenAPI for /v1 and serve /openapi.yaml

EOF
)"
```

---

### Task 5: Dashboard timeouts, smoke poll, README

**Files:**
- Modify: `web/src/pages/NewRun.tsx`
- Modify: `web/src/components/ActionBar.tsx`
- Modify: `web/src/api/client.ts` (remove `longTimeoutMs` if unused; update tests)
- Modify: `web/src/**/*.test.ts*` as needed
- Modify: `examples/scripts/smoke-test-app.sh`
- Modify: `README.md`

**Interfaces:**
- Produces: mutations use default ~30s timeout; smoke polls to `blocked|succeeded|failed|cancelled`

- [ ] **Step 1: Update dashboard to drop `longTimeoutMs` on mutations**

Remove `timeoutMs: longTimeoutMs` from create/resume/retry/approve/reject calls. Delete `longTimeoutMs` export if unused. Fix Vitest imports.

Run: `cd web && npm test -- --run` (or repo’s make target for UI tests)  
Expected: PASS

- [ ] **Step 2: Update smoke script to poll**

Add a helper:

```bash
wait_run_settle() {
  local id="$1" tries=0
  while (( tries < 180 )); do
    body=$(curl -s "$BASE/v1/runs/$id")
    st=$(printf '%s' "$body" | json_field status)
    case "$st" in
      blocked|succeeded|failed|cancelled) echo "$body"; return 0 ;;
    esac
    sleep 1
    tries=$((tries+1))
  done
  echo "ERROR: run $id did not settle" >&2
  return 1
}
```

After create/resume/retry, replace assumptions that the POST body is settled: `CREATE=$(wait_run_settle "$PREFIX")` (use full id or prefix consistently with existing script).

- [ ] **Step 3: Update README**

Replace “Create, resume, and approve POSTs can take minutes” with async default + `?wait=1`. Document:

- non-empty `cwd` → 400  
- artifacts routes  
- `/openapi.yaml`  
- resume/approve async **202**

- [ ] **Step 4: Verify**

Run: `make verify` (unsandboxed / full permissions as required by the repo)  
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add web/ examples/scripts/smoke-test-app.sh README.md
git commit -m "$(cat <<'EOF'
fix(web,scripts): async callers and README for API ergonomics

EOF
)"
```

---

## Spec coverage checklist

| Spec requirement | Task |
|------------------|------|
| Reject non-empty cwd; force served cwd | 1 |
| Async create/resume/approve/retry + wait=1 | 2 |
| Single-flight + 409 + panic recover | 2 |
| Engine prepare split; CLI still waits | 2 |
| API tests default wait=1; async tests | 2 |
| Artifacts list/get + sandbox + octet-stream | 3 |
| Shared list helper in `internal/artifact` | 3 |
| OpenAPI served before SPA, `application/yaml` | 4 |
| Dashboard timeouts + smoke poll + README | 5 |
| Multi-repo / jobs / SSE / SDLC dogfood | Non-goals (no task) |

## Self-review notes

- No TBD placeholders left for drive protocol or OpenAPI embed path (locked to `api` package embed).
- Retry drive key = new run id (Task 2).
- Smoke stop set matches rev 3 (`blocked|succeeded|failed|cancelled`).
