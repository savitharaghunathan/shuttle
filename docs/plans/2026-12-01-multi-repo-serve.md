# Multi-repo serve Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** One `shuttle serve` process serves every repo in the global registry. Run creation names the target repo, and run-scoped routes resolve the owning repo by run id.

**Architecture:** The API server holds a map of `RepoEngine` values, one per registered repo, built once at startup by the CLI. Each `RepoEngine` owns its engine, store, config, and cached ate client. Handlers resolve a repo from the request (`repo` field, issue URL, or the only loaded repo) or from a run id (fan-out across stores). Drive single-flight stays keyed by run id on the server.

**Tech Stack:** Go 1.27, chi, cobra, SQLite (`modernc.org/sqlite`), stdlib only. No new dependencies.

**Spec:** [`docs/specs/2026-12-01-multi-repo-serve-design.md`](../specs/2026-12-01-multi-repo-serve-design.md) (revised 2026-12-01; the spec is authoritative where this plan is terse).

## Global Constraints

- Errored repos (missing path, store open failure, shared DB) are kept in the map with `LoadErr` set. They are never silently dropped.
- Run-scoped resolution: prefixes under 8 characters → 400 (`store.ErrRunIDTooShort`); not found in a store → keep looking; ambiguous within a store or across stores → 409; not found anywhere → 404.
- `auto_import: true` on a create → 400. `auto_import: false` → accepted, no effect. The API never clones and never registers the served directory.
- Remote validation (`Config.Ate.Validate()`) runs at create, before `StartRun`. The ate client is created at most once per repo and closed on shutdown.
- No `Co-authored-by` trailers. After each commit, run the strip check in Task 0 if a hook re-adds one.
- Run `go test ./internal/api/... ./internal/cli/...` after each task. Run `make verify` before the final commit.

### Commit hygiene (after every commit)

```bash
git log -1 --format=%B | grep -v '^Co-authored-by: Cursor <cursoragent@cursor.com>$' | cat -s > /tmp/msg.txt
if ! cmp -s <(git log -1 --format=%B) /tmp/msg.txt; then git commit -q --amend -F /tmp/msg.txt; fi
rm -f /tmp/msg.txt; git log -1 --format='%h %B'
```

---

## File Map

| File | Responsibility |
|------|----------------|
| `internal/api/repos.go` (new) | `RepoEngine`, repo key, `repoSet` (lookup, default selection, run resolution, errored state) |
| `internal/api/repos_test.go` (new) | repo set unit tests |
| `internal/api/remote.go` (new) | per-repo cached `ensureRemote` |
| `internal/api/server.go` | `Options`, `Server`, handlers resolve per repo; create/list/get/write run JSON gains `repo` |
| `internal/api/drive.go` | `scheduleDrive` takes the owning `*pipeline.Engine` |
| `internal/api/artifacts.go`, `internal/api/log.go` | resolve run through `repoSet.resolveRun` |
| `internal/api/repos_handler.go` (new) | `GET /v1/repos` |
| `internal/api/autoimport.go`, `internal/api/autoimport_test.go` | deleted (API auto-import removed) |
| `internal/api/server_test.go` and other `_test.go` files | construct handlers via the new `NewHandler`; update expectations |
| `internal/cli/serve.go` (new) | `newServeCommand` moved here; registry load, path/DB checks, shutdown |
| `internal/cli/serve_test.go` (new) | loader tests |
| `internal/cli/root.go` | remove `newServeCommand` |
| `api/openapi.yaml` | `repo`, `GET /v1/repos`, new status codes, `auto_import` note |
| `README.md`, `docs/ROADMAP.md` | docs |

---

### Task 0: Verify baseline

**Files:** none

- [ ] **Step 1:** Run `go test ./internal/api/... ./internal/cli/...`
  Expected: `ok` for both packages (verified on 2026-12-01).

---

### Task 1: Repo set and run resolution

**Files:**
- Create: `internal/api/repos.go`
- Create: `internal/api/repos_test.go`

**Interfaces:**
- Produces:
  - `type RepoEngine struct { Owner, Name, Path string; Config *config.Config; Engine *pipeline.Engine; Store *store.Store; LoadErr error; EnableRemote func(ctx context.Context) error; Close func() }`
  - `func (r *RepoEngine) ID() string` → `owner/name`
  - `func (r *RepoEngine) Key() string` → lowercase `ID()`
  - `type repoSet struct { byKey map[string]*RepoEngine; order []string }`
  - `func newRepoSet(repos []*RepoEngine) *repoSet` (keeps input order; last wins on duplicate key, which the CLI prevents)
  - `func (rs *repoSet) get(owner, name string) (*RepoEngine, bool)` (case-insensitive)
  - `func (rs *repoSet) defaultRepo() (*RepoEngine, error)` → the only loaded repo, or 400 `repo is required when multiple repos are served`
  - `func (rs *repoSet) resolveRun(raw string) (*RepoEngine, string, error)` → returns `store.ErrRunIDTooShort`, `store.ErrRunIDNotFound`, `store.ErrRunIDAmbiguous` (wrapped), or the matched run id
  - `func (rs *repoSet) all() []*RepoEngine` (sorted by Key)

- [ ] **Step 1: Write the failing tests**

```go
// internal/api/repos_test.go
package api

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRepoSetLookupIsCaseInsensitive(t *testing.T) {
	rs := newRepoSet([]*RepoEngine{{Owner: "Acme", Name: "Demo"}})
	if _, ok := rs.get("acme", "DEMO"); !ok {
		t.Fatal("expected case-insensitive hit")
	}
	if _, ok := rs.get("acme", "other"); ok {
		t.Fatal("unexpected hit")
	}
}

func TestRepoSetDefaultRepo(t *testing.T) {
	one := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one"}})
	r, err := one.defaultRepo()
	if err != nil || r.ID() != "a/one" {
		t.Fatalf("single repo default: %v %v", r, err)
	}
	many := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one"}, {Owner: "a", Name: "two"}})
	if _, err := many.defaultRepo(); err == nil {
		t.Fatal("want error with multiple repos")
	}
}

func TestResolveRunAcrossStores(t *testing.T) {
	s1, s2 := openTestStore(t), openTestStore(t)
	if err := s2.CreateRun(store.Run{ID: "abcdef12-0000-4000-8000-000000000000", TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	rs := newRepoSet([]*RepoEngine{
		{Owner: "a", Name: "one", Store: s1},
		{Owner: "a", Name: "two", Store: s2},
	})
	repo, id, err := rs.resolveRun("abcdef12")
	if err != nil {
		t.Fatal(err)
	}
	if repo.ID() != "a/two" || id != "abcdef12-0000-4000-8000-000000000000" {
		t.Fatalf("got %s %s", repo.ID(), id)
	}
}

func TestResolveRunShortPrefixIs400Error(t *testing.T) {
	rs := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one", Store: openTestStore(t)}})
	_, _, err := rs.resolveRun("abc")
	if !errors.Is(err, store.ErrRunIDTooShort) {
		t.Fatalf("err=%v want ErrRunIDTooShort", err)
	}
}

func TestResolveRunAmbiguousAcrossStoresIs409Error(t *testing.T) {
	s1, s2 := openTestStore(t), openTestStore(t)
	for _, s := range []*store.Store{s1, s2} {
		if err := s.CreateRun(store.Run{ID: "abcdef12-" + s.Path() + "0000", TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
			t.Fatal(err)
		}
	}
	rs := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one", Store: s1}, {Owner: "a", Name: "two", Store: s2}})
	_, _, err := rs.resolveRun("abcdef12")
	if !errors.Is(err, store.ErrRunIDAmbiguous) {
		t.Fatalf("err=%v want ErrRunIDAmbiguous", err)
	}
}

func TestResolveRunNotFoundIs404Error(t *testing.T) {
	rs := newRepoSet([]*RepoEngine{{Owner: "a", Name: "one", Store: openTestStore(t)}})
	_, _, err := rs.resolveRun("deadbeef00")
	if !errors.Is(err, store.ErrRunIDNotFound) {
		t.Fatalf("err=%v want ErrRunIDNotFound", err)
	}
}

func TestRepoSetSkipsErroredRepoInResolution(t *testing.T) {
	s := openTestStore(t)
	if err := s.CreateRun(store.Run{ID: "abcdef12-0000-4000-8000-000000000000", TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	rs := newRepoSet([]*RepoEngine{
		{Owner: "a", Name: "broken", LoadErr: errors.New("path missing")},
		{Owner: "a", Name: "ok", Store: s},
	})
	repo, _, err := rs.resolveRun("abcdef12")
	if err != nil || repo.ID() != "a/ok" {
		t.Fatalf("repo=%v err=%v", repo, err)
	}
}
```

Note: `TestResolveRunAmbiguousAcrossStoresIs409Error` builds run ids from `s.Path()`, which does not exist yet. Replace that line with two fixed ids that share the 8-character prefix `abcdef12`, for example `abcdef12-1111-4111-8111-000000000000` and `abcdef12-2222-4222-8222-000000000000`, one per store. Use that form in the implementation.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/api/ -run 'RepoSet|ResolveRun' -v`
Expected: FAIL with `undefined: RepoEngine` / `undefined: newRepoSet`.

- [ ] **Step 3: Implement `repos.go`**

```go
// internal/api/repos.go
package api

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/store"
)

// RepoEngine is one registered repo served by the API: its engine, store, and
// config. Errored repos have LoadErr set and nil Engine/Store.
type RepoEngine struct {
	Owner, Name string
	Path        string
	Config      *config.Config
	Engine      *pipeline.Engine
	Store       *store.Store
	LoadErr     error
	// EnableRemote builds the ate client for this repo. The API calls it at
	// most once per repo (see remote.go). Nil when remote mode is unavailable.
	EnableRemote func(ctx context.Context) error
	// Close releases the engine's resources. Nil-safe.
	Close func()
}

// ID returns owner/name as registered.
func (r *RepoEngine) ID() string { return r.Owner + "/" + r.Name }

// Key returns the case-folded lookup key.
func (r *RepoEngine) Key() string { return strings.ToLower(r.ID()) }

type repoSet struct {
	byKey map[string]*RepoEngine
}

func newRepoSet(repos []*RepoEngine) *repoSet {
	rs := &repoSet{byKey: make(map[string]*RepoEngine, len(repos))}
	for _, r := range repos {
		rs.byKey[r.Key()] = r
	}
	return rs
}

func (rs *repoSet) get(owner, name string) (*RepoEngine, bool) {
	r, ok := rs.byKey[strings.ToLower(owner+"/"+name)]
	return r, ok
}

// all returns repos sorted by key so output is deterministic.
func (rs *repoSet) all() []*RepoEngine {
	keys := make([]string, 0, len(rs.byKey))
	for k := range rs.byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]*RepoEngine, 0, len(keys))
	for _, k := range keys {
		out = append(out, rs.byKey[k])
	}
	return out
}

// defaultRepo returns the only repo when exactly one is registered.
func (rs *repoSet) defaultRepo() (*RepoEngine, error) {
	if len(rs.byKey) == 1 {
		for _, r := range rs.byKey {
			return r, nil
		}
	}
	return nil, errors.New("repo is required when multiple repos are served")
}

// resolveRun finds the repo that owns a run id (or unique prefix).
func (rs *repoSet) resolveRun(raw string) (*RepoEngine, string, error) {
	var (
		foundRepo *RepoEngine
		foundID   string
		matches   int
	)
	for _, r := range rs.all() {
		if r.Store == nil {
			continue
		}
		id, err := r.Store.ResolveRunID(raw)
		switch {
		case err == nil:
			matches++
			foundRepo, foundID = r, id
		case errors.Is(err, store.ErrRunIDNotFound):
			continue
		case errors.Is(err, store.ErrRunIDTooShort):
			return nil, "", err
		case errors.Is(err, store.ErrRunIDAmbiguous):
			return nil, "", err
		default:
			return nil, "", fmt.Errorf("resolve run in %s: %w", r.ID(), err)
		}
	}
	switch matches {
	case 0:
		return nil, "", store.ErrRunIDNotFound
	case 1:
		return foundRepo, foundID, nil
	default:
		return nil, "", fmt.Errorf("%w: %q matches runs in multiple repos", store.ErrRunIDAmbiguous, raw)
	}
}
```

Note: `resolveRun` relies on `store.ErrRunIDTooShort` and `store.ErrRunIDAmbiguous` already being defined in `internal/store` (they are used by `ResolveRunID`). Confirm the names before building.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/api/ -run 'RepoSet|ResolveRun' -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/api/repos.go internal/api/repos_test.go
git commit -m "feat(api): add repo set and cross-store run resolution"
```

---

### Task 2: Cached remote client per repo

**Files:**
- Create: `internal/api/remote.go`
- Modify: `internal/api/repos.go` (add `remoteMu sync.Mutex` and `remoteReady bool` to `RepoEngine`)

**Interfaces:**
- Consumes: `RepoEngine.EnableRemote`, `RepoEngine.Config`
- Produces: `func (r *RepoEngine) ensureRemote(ctx context.Context) error`; `func (r *RepoEngine) validateRemote() error`

- [ ] **Step 1: Write the failing test** (`internal/api/remote_test.go`)

```go
package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/config"
)

func TestEnsureRemoteDialsOncePerRepo(t *testing.T) {
	var calls int32
	r := &RepoEngine{Owner: "a", Name: "one", Config: &config.Config{Ate: config.AteConfig{Endpoint: "x"}},
		EnableRemote: func(ctx context.Context) error {
			atomic.AddInt32(&calls, 1)
			return nil
		}}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = r.ensureRemote(context.Background()) }()
	}
	wg.Wait()
	if calls != 1 {
		t.Fatalf("EnableRemote called %d times, want 1", calls)
	}
}

func TestEnsureRemoteRetriesAfterFailure(t *testing.T) {
	fails := 1
	r := &RepoEngine{Owner: "a", Name: "one", Config: &config.Config{},
		EnableRemote: func(ctx context.Context) error {
			if fails > 0 {
				fails--
				return errors.New("dial failed")
			}
			return nil
		}}
	if err := r.ensureRemote(context.Background()); err == nil {
		t.Fatal("want first error")
	}
	if err := r.ensureRemote(context.Background()); err != nil {
		t.Fatalf("second call should retry and succeed: %v", err)
	}
}
```

Check `config.AteConfig` is the real type name in `internal/config/config.go` (it is `Ate` on `Config`); adjust the literal if the type is named differently.

- [ ] **Step 2: Run to verify failure** — `go test ./internal/api/ -run EnsureRemote -v` → FAIL `undefined: ensureRemote`.

- [ ] **Step 3: Implement** (`internal/api/remote.go`)

```go
package api

import (
	"context"
	"errors"
	"fmt"
)

// validateRemote checks the repo's ate config. Called at create time, before
// any run row is written.
func (r *RepoEngine) validateRemote() error {
	if r.EnableRemote == nil {
		return errors.New("remote mode is not configured on this server")
	}
	if r.Config == nil {
		return errors.New("remote mode: repo config is not loaded")
	}
	if err := r.Config.Ate.Validate(); err != nil {
		return fmt.Errorf("remote mode: %w", err)
	}
	return nil
}

// ensureRemote dials the repo's ate client once. A failed attempt is not
// cached, so the next remote run retries.
func (r *RepoEngine) ensureRemote(ctx context.Context) error {
	r.remoteMu.Lock()
	defer r.remoteMu.Unlock()
	if r.remoteReady {
		return nil
	}
	if err := r.validateRemote(); err != nil {
		return err
	}
	if err := r.EnableRemote(ctx); err != nil {
		return err
	}
	r.remoteReady = true
	return nil
}
```

Add to `RepoEngine` in `repos.go`: `remoteMu sync.Mutex` and `remoteReady bool`; add `"sync"` to imports.

- [ ] **Step 4: Run to verify pass** — `go test ./internal/api/ -run EnsureRemote -v` → PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/api/remote.go internal/api/remote_test.go internal/api/repos.go
git commit -m "feat(api): cache ate client per repo"
```

---

### Task 3: Server takes a repo set; handlers resolve per repo

**Files:**
- Modify: `internal/api/server.go`
- Modify: `internal/api/drive.go`
- Modify: `internal/api/artifacts.go`, `internal/api/log.go`
- Delete: `internal/api/autoimport.go`, `internal/api/autoimport_test.go`
- Modify: all `internal/api/*_test.go` that call `NewHandler` (see Step 6)

**Interfaces:**
- Consumes: `repoSet`, `RepoEngine`, `ensureRemote`, `validateRemote`
- Produces:
  - `type Options struct { PipelineIDs []string; FetchSpec func(ctx context.Context, owner, name string, number int) (string, error) }`
  - `func NewHandler(repos []*RepoEngine, opts Options) http.Handler`
  - `Server` fields: `repos *repoSet`, `pipelineIDs []string`, `fetchSpec`, `driveMu sync.Mutex`, `driving map[string]struct{}`
  - `func (s *Server) scheduleDrive(reqCtx context.Context, eng *pipeline.Engine, runID string, wait bool) error`
  - `func (s *Server) writeRun(w http.ResponseWriter, status int, repo *RepoEngine, runID string)`
  - `func (s *Server) ensureRemoteRun(ctx context.Context, repo *RepoEngine, runID string) error`

- [ ] **Step 1: Update `Options`, `Server`, and `NewHandler`**

Replace the `Options`, `Server`, and `NewHandler` block in `server.go` (lines 25–76) with:

```go
type Options struct {
	PipelineIDs []string
	// FetchSpec overrides the gh issue fetch. Leave nil in production.
	FetchSpec func(ctx context.Context, owner, name string, number int) (string, error)
}

type Server struct {
	repos       *repoSet
	pipelineIDs []string
	fetchSpec   func(ctx context.Context, owner, name string, number int) (string, error)
	driveMu     sync.Mutex
	driving     map[string]struct{}
}

// NewHandler serves every repo in repos. Errored repos stay in the set so
// they can be reported and return 503 on create.
func NewHandler(repos []*RepoEngine, opts Options) http.Handler {
	s := &Server{
		repos:       newRepoSet(repos),
		pipelineIDs: append([]string(nil), opts.PipelineIDs...),
		fetchSpec:   opts.FetchSpec,
	}

	r := chi.NewRouter()
	r.Get("/v1/repos", s.listRepos)
	r.Get("/v1/runs", s.listRuns)
	r.Post("/v1/runs", s.createRun)
	r.Get("/v1/runs/{id}", s.getRun)
	r.Post("/v1/runs/{id}/resume", s.resumeRun)
	r.Post("/v1/runs/{id}/retry", s.retryRun)
	r.Post("/v1/runs/{id}/cancel", s.cancelRun)
	r.Post("/v1/runs/{id}/approve", s.approveRun)
	r.Post("/v1/runs/{id}/reject", s.rejectRun)
	r.Get("/v1/runs/{id}/stages/{stage_id}/log", s.getStageLog)
	r.Get("/v1/runs/{id}/artifacts", s.listArtifacts)
	r.Get("/v1/runs/{id}/artifacts/*", s.getArtifact)
	r.Get("/v1/pipelines", s.listPipelines)
	r.Get("/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(shuttleapi.OpenAPI)
	})
	r.Mount("/", ui.Handler())
	return r
}
```

Remove the `registry` import and the `lookupRepo` / `enableRemote` / `cwd` fields. `createRunRequest` gains `Repo string \`json:"repo,omitempty"\`` and drops `AutoImport` doc comment (keep the field so `auto_import: true` can be rejected explicitly; the create handler in Task 4 reads it).

- [ ] **Step 2: Replace `ensureRemoteRun`, `getRun`, `resumeRun`, `retryRun`, `cancelRun`, `decideRun`, `listRuns`, `runsToJSON`, `writeRun` to use the owning repo.**

Shared helper to add in `repos.go`:

```go
// runRepo resolves a run id to its repo and engine. Errors map through
// httpStatusForError (404, 409 for ambiguous, 400 for short or other).
func (s *Server) runRepo(w http.ResponseWriter, raw string) (*RepoEngine, string, bool) {
	repo, id, err := s.repos.resolveRun(raw)
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return nil, "", false
	}
	return repo, id, true
}
```

Every handler then does:

```go
repo, id, ok := s.runRepo(w, chi.URLParam(r, "id"))
if !ok {
	return
}
// use repo.Engine, repo.Store, id
```

`writeRun` signature becomes `writeRun(w, status, repo, runID)`, reads from `repo.Store` / `repo.Engine`, and sets `Repo: repo.ID()` on `runResponse`. Add `Repo string \`json:"repo"\`` to `runResponse` and `runJSON` in `runsToJSON`.

`httpStatusForError` gains:

```go
if errors.Is(err, store.ErrRunIDAmbiguous) {
	return http.StatusConflict
}
```

`ensureRemoteRun` becomes:

```go
func (s *Server) ensureRemoteRun(ctx context.Context, repo *RepoEngine, runID string) error {
	run, err := repo.Store.GetRun(runID)
	if err != nil {
		return err
	}
	if !run.Remote {
		return nil
	}
	return repo.ensureRemote(ctx)
}
```

- [ ] **Step 3: Update `drive.go`**

```go
func (s *Server) scheduleDrive(reqCtx context.Context, eng *pipeline.Engine, runID string, wait bool) error {
	if err := s.beginDrive(runID); err != nil {
		return err
	}
	if wait {
		defer s.endDrive(runID)
		return eng.RunUntilBlockOrDone(reqCtx, runID)
	}
	go func() {
		defer s.endDrive(runID)
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("shuttle: drive panic run %s: %v", runID, rec)
			}
		}()
		_ = eng.RunUntilBlockOrDone(context.Background(), runID)
	}()
	return nil
}
```

Add `"github.com/savitharaghunathan/shuttle/internal/pipeline"` to imports.

- [ ] **Step 4: Update `artifacts.go` and `log.go`**

Replace `s.engine.Store.ResolveRunID(chi.URLParam(r, "id"))` followed by `s.engine.Store.GetRun` / `GetStageRuns` with `repo, runID, ok := s.runRepo(w, chi.URLParam(r, "id"))` then `repo.Store`. Keep the rest of each handler unchanged. Verify each handler's existing error handling still compiles.

- [ ] **Step 5: Delete the API auto-import**

```bash
git rm internal/api/autoimport.go internal/api/autoimport_test.go
```

`createRun` (Task 4) no longer references `registerServedHook`. Until Task 4 lands, the package will not compile; Tasks 3 and 4 are one commit. Do not commit between them.

- [ ] **Step 6: Update test call sites**

Replace every `api.NewHandler(eng, api.Options{CWD: dir, ...})` with `api.NewHandler(testRepos(eng, dir), api.Options{...})`, where `testRepos` is added to `server_test.go`:

```go
// testRepos wraps one engine as the single loaded repo. Owner and name are
// fixed so issue tests can target the same repo.
func testRepos(eng *pipeline.Engine, dir string) []*api.RepoEngine {
	return []*api.RepoEngine{{
		Owner:  "acme",
		Name:   "demo",
		Path:   dir,
		Config: eng.Cfg,
		Engine: eng,
		Store:  eng.Store,
	}}
}
```

Import `github.com/savitharaghunathan/shuttle/internal/pipeline` in that file if it is not already imported. Tests that passed `LookupRepo` now pass repos built from a registry-free set; issue tests that used `LookupRepo` must set the issue URL owner/name to `acme/demo`. Remove `LookupRepo`/`EnableRemote` from `Options` literals.

`TestRecoveryEndpointAmbiguousPrefix` expectation changes from 400 to 409, and its message changes to `ambiguous`.

- [ ] **Step 7: Compile check (expected to fail until Task 4)**

Run: `go vet ./internal/api/`
Expected: errors only in `createRun` and `listRuns`/`listRepos`, which Task 4 and Task 5 rewrite.

- [ ] **Step 8: Do not commit yet.** Continue to Task 4; commit Tasks 3–5 together as `feat(api): serve multiple repos with per-repo run resolution` after the package compiles and tests pass.

---

### Task 4: Create run resolves the target repo

**Files:**
- Modify: `internal/api/server.go` (`createRun`)
- Create: `internal/api/create_test.go`

**Rules (from the spec):**
- `auto_import: true` → 400 `auto_import is not supported by shuttle serve`.
- Non-empty `cwd` → 400 (unchanged).
- Target repo:
  - `repo` set → lookup; not registered → 404 `repo not registered: <repo>`.
  - Repo omitted and an issue URL is present → the issue's owner/name. Not registered → 400 with the import hint.
  - Repo omitted, no issue → `defaultRepo()`; multiple loaded → 400.
  - `repo` set and the issue URL names a different repo → 400 `issue repo X does not match repo Y`.
- Errored target → 503 with `LoadErr`.
- `req.Remote` → `repo.validateRemote()` before `StartRun`; failure → 400.
- Run cwd = target repo path. `FallbackCWD` = target path.

- [ ] **Step 1: Write failing tests** (`internal/api/create_test.go`)

Cover, using `testRepos` plus a second repo built with a second store:
1. `repo` omitted, one repo, spec path → 201 and run lands in that repo's store.
2. `repo` omitted, two repos, spec path → 400 `repo is required`.
3. `repo: "other/x"` unknown → 404.
4. `repo: "ACME/DEMO"` (case-insensitive) → 201.
5. Issue URL for `acme/demo` with no `repo` field → 201 (fetch stubbed via `Options.FetchSpec`).
6. Issue URL for `other/x` with no `repo`, single repo `acme/demo` → 400 with `shuttle import`.
7. `repo: "acme/demo"` plus issue URL for `other/x` → 400 mismatch.
8. Errored repo selected → 503 with the load error text.
9. `auto_import: true` → 400. `auto_import: false` → 201.
10. `remote: true` on a repo with empty `Config.Ate` → 400 and no run row created (`store.ListRuns` count unchanged).

- [ ] **Step 2: Run to verify failure** — `go test ./internal/api/ -run CreateRun -v`. Expected: FAIL (old createRun still wired to removed fields).

- [ ] **Step 3: Rewrite `createRun`**

```go
func (s *Server) createRun(w http.ResponseWriter, r *http.Request) {
	var req createRunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("decode request: %w", err))
		return
	}
	if req.TemplateID == "" {
		writeError(w, http.StatusBadRequest, errors.New("template_id is required"))
		return
	}
	if strings.TrimSpace(req.CWD) != "" {
		writeError(w, http.StatusBadRequest, errors.New("cwd is not supported; runs use the served repository"))
		return
	}
	if req.AutoImport != nil && *req.AutoImport {
		writeError(w, http.StatusBadRequest, errors.New("auto_import is not supported by shuttle serve"))
		return
	}
	if req.SpecPath != "" && !filepath.IsAbs(req.SpecPath) {
		writeError(w, http.StatusBadRequest, errors.New("spec_path must be an absolute path"))
		return
	}
	templateID, err := runinput.ResolveTemplate(req.TemplateID, req.Headless, req.IssueURL != "", req.SpecPath != "")
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	repo, err := s.targetRepo(req)
	if err != nil {
		writeError(w, inputErrorStatus(err), err)
		return
	}
	if repo.LoadErr != nil {
		writeError(w, http.StatusServiceUnavailable, repo.LoadErr)
		return
	}
	eng := repo.Engine
	if eng.TemplateLoader == nil {
		writeError(w, http.StatusInternalServerError, errors.New("template loader is not configured"))
		return
	}
	pl, err := eng.TemplateLoader(templateID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	opts := runinput.Options{
		FallbackCWD: repo.Path,
		FetchSpec:   s.fetchSpec,
		LookupRepo: func(owner, name string) (string, error) {
			return s.issueRepoPath(req.Repo, repo, owner, name)
		},
	}
	in, err := runinput.ResolveInput(r.Context(), req.IssueURL, opts)
	if err != nil {
		writeError(w, inputErrorStatus(err), err)
		return
	}

	if req.Remote {
		if err := repo.validateRemote(); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := repo.ensureRemote(r.Context()); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}

	runID, err := eng.StartRun(r.Context(), pipeline.StartParams{
		TemplateID:  templateID,
		Pipeline:    pl,
		CWD:         in.CWD,
		SpecPath:    req.SpecPath,
		SpecContent: in.SpecContent,
		Agent:       req.Agent,
		Model:       req.Model,
		IssueRef:    in.IssueRef,
		Remote:      req.Remote,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	wait := parseWait(r.URL.Query())
	if err := s.scheduleDrive(r.Context(), eng, runID, wait); err != nil {
		if errors.Is(err, ErrRunDriving) {
			writeError(w, http.StatusConflict, err)
			return
		}
		if wait {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
	}
	s.writeRun(w, http.StatusCreated, repo, runID)
}
```

Note: `ensureRemote` is called at create so the client exists before the run starts. The spec's "validate at create" is satisfied by `validateRemote`; `ensureRemote` also runs here, which replaces the per-run dial in `ensureRemoteRun` for creates. The `enableRemote` call previously ran only when `req.Remote` was true; keep that.

Add the helpers to `server.go`:

```go
// targetRepo picks the repo a create request runs against.
func (s *Server) targetRepo(req createRunRequest) (*RepoEngine, error) {
	if req.Repo != "" {
		owner, name, ok := splitRepoID(req.Repo)
		if !ok {
			return nil, fmt.Errorf("repo must be owner/name, got %q", req.Repo)
		}
		repo, found := s.repos.get(owner, name)
		if !found {
			return nil, &repoNotRegisteredError{ID: req.Repo}
		}
		return repo, nil
	}
	if req.IssueURL != "" {
		owner, name, err := issue.ParseURL(req.IssueURL)
		if err != nil {
			return nil, err
		}
		repo, found := s.repos.get(owner, name)
		if !found {
			return nil, &runinput.RepoNotImportedError{Owner: owner, Name: name}
		}
		return repo, nil
	}
	return s.repos.defaultRepo()
}

// issueRepoPath is the runinput LookupRepo for one request. It rejects an
// issue whose repo differs from an explicit repo field, and returns the
// target repo's path when the issue names it.
func (s *Server) issueRepoPath(explicit string, target *RepoEngine, owner, name string) (string, error) {
	if explicit != "" && !strings.EqualFold(explicit, target.ID()) {
		return "", fmt.Errorf("issue repo %s/%s does not match repo %s", owner, name, explicit)
	}
	if !strings.EqualFold(owner+"/"+name, target.ID()) {
		return "", &runinput.RepoNotImportedError{Owner: owner, Name: name}
	}
	return target.Path, nil
}
```

`splitRepoID` returns owner, name, ok for `owner/name` with exactly one slash and both parts non-empty. `issue.ParseURL` is the existing issue URL parser — confirm the exported name in `internal/issue/parse.go` (`validOwnerRe` lives there) and use the real function name. `repoNotRegisteredError` is a small type with `Error()` returning `repo not registered: <ID>` and it maps to 404 in `inputErrorStatus`. Add to `server.go`:

```go
type repoNotRegisteredError struct{ ID string }

func (e *repoNotRegisteredError) Error() string { return "repo not registered: " + e.ID }
```

Update `inputErrorStatus` to return 404 for `*repoNotRegisteredError` (use `errors.As`). Note the `RepoNotImportedError` case stays at 400 by default.

Also the issue-repo owner/name for the `LookupRepo` path: `runinput` calls `LookupRepo` with owner/name from the URL, which already equals the target when `targetRepo` picked by issue; the callback still checks the explicit repo field.

- [ ] **Step 4: Run tests to verify pass** — `go test ./internal/api/ -run CreateRun -v` → PASS.

- [ ] **Step 5: Do not commit yet** (Task 5 next; commit with Task 3).

---

### Task 5: List runs across repos, `repo` filter, `GET /v1/repos`

**Files:**
- Modify: `internal/api/server.go` (`listRuns`, `runsToJSON`)
- Create: `internal/api/repos_handler.go`
- Create: `internal/api/list_test.go`

**Rules:**
- `GET /v1/runs`: same filters as today. Each loaded store is queried with the same options and `Limit` = requested limit (default 20). Results are merged, sorted by `CreatedAt` descending, and trimmed to the limit. Each entry has `repo`.
- `repo` query filter: restrict to that repo's store. Unknown → 404. Errored → 503.
- `parent` query: `resolveRun` across stores; its repo scopes the query. Unresolvable parent → ignored, as today.
- `GET /v1/repos`: `{"repos":[{"repo":"owner/name","path":"...","status":"ready"|"error","error":"..."}]}` sorted by key.

- [ ] **Step 1: Write failing tests** (`internal/api/list_test.go`)
1. Two stores with two runs each → `GET /v1/runs?limit=3` returns 3 runs across both repos, newest first, each with `repo`.
2. `GET /v1/runs?repo=acme/two` → only that repo's runs.
3. `GET /v1/runs?repo=acme/missing` → 404.
4. `GET /v1/repos` with one ready and one errored repo → both listed with statuses.

- [ ] **Step 2: Run to verify failure.**

- [ ] **Step 3: Implement**

`listRuns` builds `store.ListRunsOpts` from query params exactly as today, but iterates repos:

```go
func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := listOptsFromQuery(q) // extract existing parsing unchanged
	targets, err := s.listTargets(q.Get("repo"))
	if err != nil {
		writeError(w, inputErrorStatus(err), err)
		return
	}
	type tagged struct {
		repo *RepoEngine
		run  store.Run
	}
	var merged []tagged
	for _, repo := range targets {
		local := opts
		if p := q.Get("parent"); p != "" {
			if pr, pid, err := s.repos.resolveRun(p); err == nil && pr == repo {
				local.ParentID = pid
			} else if err == nil {
				continue // parent lives in another repo, so this store has no children of it
			}
		}
		runs, err := repo.Store.ListRuns(local)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		for _, run := range runs {
			merged = append(merged, tagged{repo: repo, run: run})
		}
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].run.CreatedAt.After(merged[j].run.CreatedAt)
	})
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	if len(merged) > limit {
		merged = merged[:limit]
	}
	writeJSON(w, http.StatusOK, s.runsToJSON(merged))
}
```

Simplify as needed: `runsToJSON` takes `[]tagged`-like values. Define `type taggedRun struct { Repo *RepoEngine; Run store.Run }` at package level in `server.go` and have `runsToJSON(items []taggedRun)` use `item.Repo.Engine.TemplateLoader` and `item.Repo.Store` and set `Repo: item.Repo.ID()`. The `parent` branch above must compare repos by pointer identity (`pr == repo`).

`listTargets(filter string) ([]*RepoEngine, error)`:
- `filter == ""` → every repo with `LoadErr == nil` (errored repos are skipped in the list, not an error).
- `filter != ""` → `splitRepoID`; unknown → `&repoNotRegisteredError{ID: filter}` (404 via `inputErrorStatus`); errored → 503 wrapping `LoadErr`.

`repos_handler.go`:

```go
package api

import "net/http"

type repoStatus struct {
	Repo   string `json:"repo"`
	Path   string `json:"path"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

func (s *Server) listRepos(w http.ResponseWriter, _ *http.Request) {
	out := make([]repoStatus, 0)
	for _, repo := range s.repos.all() {
		st := repoStatus{Repo: repo.ID(), Path: repo.Path, Status: "ready"}
		if repo.LoadErr != nil {
			st.Status = "error"
			st.Error = repo.LoadErr.Error()
		}
		out = append(out, st)
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": out})
}
```

- [ ] **Step 4: Run tests to verify pass.**

- [ ] **Step 5: Commit Tasks 3–5 together**

```bash
go test ./internal/api/...
git add internal/api
git commit -m "feat(api): serve multiple repos with per-repo run resolution"
```

Expected: `ok` for `./internal/api/...`. The CLI package still builds against the old `NewHandler` signature until Task 6; if `go test ./internal/cli/...` fails here, that is expected and Task 6 fixes it in the next commit.

---

### Task 6: Serve command loads every registered repo

**Files:**
- Create: `internal/cli/serve.go` (moves `newServeCommand` out of `root.go`)
- Create: `internal/cli/serve_test.go`
- Modify: `internal/cli/root.go` (remove `newServeCommand` and its registration call stays)

**Interfaces:**
- Consumes: `registry.List`, `openAppInDir`, `api.RepoEngine`, `api.NewHandler`
- Produces:
  - `func loadServedRepos(entries []registry.Repo) []*api.RepoEngine`
  - `func newServeCommand(out io.Writer) *cobra.Command`

**Rules:**
- Entry path missing or not a directory → `LoadErr = fmt.Errorf("path missing: %s", path)`; `openAppInDir` is NOT called.
- `openAppInDir(path)` error → `LoadErr`; already-open stores are closed.
- Resolved DB path `<cfg.WorkRoot>/shuttle.db` already used by an earlier loaded repo → close the new app, `LoadErr = fmt.Errorf("shares store with %s", other.ID())`.
- `EnableRemote` = `func(ctx) error { return app.enableRemote(ctx, path) }` (existing `appContext.enableRemote`).
- `Close` = `app.close()`.
- Serve shutdown: close every loaded repo.
- Registry open: same as `api.openHomeRegistry` (`home.Dir()` MkdirAll + `registry.Open(home.RegistryDB())`). Duplicate that 6-line helper in `serve.go` rather than exporting from api.

- [ ] **Step 1: Write failing tests** (`internal/cli/serve_test.go`)

Use `t.Setenv("SHUTTLE_HOME", t.TempDir())`. Create entries via `registry.Open` + `reg.Upsert` (check the actual method name in `internal/registry/registry.go`) or construct `[]registry.Repo` directly since `loadServedRepos` takes entries, not a registry.

1. Two valid temp dirs with empty `shuttle.yaml` (or no file) → both `LoadErr == nil`, `Engine != nil`.
2. A path that does not exist → `LoadErr` contains `path missing`, and the path does not exist afterward (no `MkdirAll` side effect).
3. Two entries with the same absolute `work_root` in their `shuttle.yaml` → the second is errored with `shares store`.

Helper names must not clash with `integration_test.go` helpers (`writeFakeGH`, `registerImportedRepo`, `writeFile`). Use `writeServeRepoConfig`.

- [ ] **Step 2: Run to verify failure.**

- [ ] **Step 3: Implement `serve.go`**

```go
package cli

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/savitharaghunathan/shuttle/internal/api"
	"github.com/savitharaghunathan/shuttle/internal/home"
	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/templates"
	"github.com/spf13/cobra"
)

func openServeRegistry() (*registry.Registry, error) {
	if err := os.MkdirAll(home.Dir(), 0o755); err != nil {
		return nil, err
	}
	return registry.Open(home.RegistryDB())
}

// loadServedRepos builds one RepoEngine per registry entry. Failures are kept
// as errored entries, so one bad repo never stops the server.
func loadServedRepos(entries []registry.Repo) []*api.RepoEngine {
	out := make([]*api.RepoEngine, 0, len(entries))
	dbOwner := map[string]string{}
	for _, e := range entries {
		re := &api.RepoEngine{Owner: e.Owner, Name: e.Name, Path: e.Path}
		out = append(out, re)
		info, err := os.Stat(e.Path)
		if err != nil || !info.IsDir() {
			re.LoadErr = fmt.Errorf("path missing: %s", e.Path)
			continue
		}
		app, err := openAppInDir(e.Path)
		if err != nil {
			re.LoadErr = err
			continue
		}
		db := filepath.Join(app.cfg.WorkRoot, "shuttle.db")
		if other, ok := dbOwner[db]; ok {
			app.close()
			re.LoadErr = fmt.Errorf("shares store with %s", other)
			continue
		}
		dbOwner[db] = re.ID()
		re.Config = app.cfg
		re.Engine = app.engine
		re.Store = app.store
		re.EnableRemote = func(ctx context.Context) error {
			return app.enableRemote(ctx, e.Path)
		}
		re.Close = app.close
	}
	return out
}

func newServeCommand(out io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Start the Shuttle server",
		RunE: func(cmd *cobra.Command, args []string) error {
			reg, err := openServeRegistry()
			if err != nil {
				return err
			}
			entries, err := reg.List()
			_ = reg.Close()
			if err != nil {
				return err
			}
			repos := loadServedRepos(entries)
			defer func() {
				for _, r := range repos {
					if r.Close != nil {
						r.Close()
					}
				}
			}()
			srv := &http.Server{
				Addr: "127.0.0.1:8080",
				Handler: api.NewHandler(repos, api.Options{
					PipelineIDs: templates.IDs(),
				}),
			}
			fmt.Fprintln(out, "serving on http://127.0.0.1:8080")
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		},
	}
}
```

Notes for the implementer:
- Add `"errors"` to imports; `log` is only needed if you add a load log line (the spec asks for logging on load failures, so add `log.Printf("shuttle: repo %s: %v", re.ID(), re.LoadErr)` after the switch to each `LoadErr` assignment, via a small helper).
- `app.close()` closes the ate client and store. Errored repos have no app to close.
- `enableRemote` in `root.go` takes `(ctx, cwd)`; `e.Path` is the repo cwd. The closure captures `app` and `e` per loop iteration; Go 1.22+ per-iteration loop variables make `e` safe, but copy to a local var inside the loop to be explicit.
- `reg.List()` returns `[]registry.Repo` (confirm the signature in `internal/registry/registry.go:126`).
- Remove the old `newServeCommand` from `root.go` and keep the registration call site unchanged.

- [ ] **Step 4: Run tests to verify pass** — `go test ./internal/cli/... -run LoadServed -v`, then `go test ./internal/cli/...`.

- [ ] **Step 5: Commit**

```bash
git add internal/cli
git commit -m "feat(cli): serve every registered repo with per-repo engines"
```

Run the commit hygiene step after committing.

---

### Task 7: Docs and OpenAPI

**Files:**
- Modify: `api/openapi.yaml`
- Modify: `README.md`
- Modify: `docs/ROADMAP.md`

- [ ] **Step 1: `api/openapi.yaml`**
  - `CreateRunRequest`: add `repo` (string, `owner/name`); document `auto_import` as `false`-only (`true` → 400).
  - New path `/v1/repos` (GET) returning `repos` array with `repo`, `path`, `status` (`ready`|`error`), `error`.
  - `GET /v1/runs`: add `repo` query param; response items gain `repo`.
  - Responses: add `400` for short prefixes, `404` for unknown repo, `409` for ambiguous ids, `503` for errored repos.

- [ ] **Step 2: `README.md`**
  - Serve section: one server for all registered repos; `repo` on create; `GET /v1/repos`; registry changes need a restart; API auto-import removed (CLI `--import` still works).

- [ ] **Step 3: `docs/ROADMAP.md`**
  - Move **Multi-repo serve** from Future to Next, above the parked SDLC item. Follow the Next item format used for other items.
  - After merge, move to Shipped (done in the same PR only if the user asks; otherwise leave in Next).

- [ ] **Step 4: Verify** — `make verify`. Expected: build, lint, test, and ui-test pass.

- [ ] **Step 5: Commit**

```bash
git add api/openapi.yaml README.md docs/ROADMAP.md
git commit -m "docs: document multi-repo serve"
```

---

## Self-Review

- **Spec coverage:** Startup (Task 6), repo selection (Task 4), run lookup (Task 1 and Task 3), listing (Task 5), single-flight unchanged (Task 3 keeps `driving`), remote validation and cache (Tasks 2 and 4), API surface (Tasks 3–5), server options (Task 3), CLI unchanged except serve (Task 6), docs (Task 7). Auto-import removal is in Task 3 Step 5 and Task 4.
- **Placeholders:** none intended. Items that depend on exact existing names (`issue.ParseURL`, `reg.List`, `store.ErrRunIDAmbiguous`, `config.AteConfig` type) must be confirmed against source before use; the implementer should grep and adjust.
- **Type consistency:** `RepoEngine`, `repoSet`, `resolveRun`, `ensureRemote`, `validateRemote`, `scheduleDrive(ctx, eng, runID, wait)`, `writeRun(w, status, repo, runID)` are used consistently across tasks.
