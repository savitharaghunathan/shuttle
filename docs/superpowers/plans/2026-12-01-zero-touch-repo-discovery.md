# Zero-touch Repo Discovery Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let `run --issue` (CLI) clone, scaffold, and register an unregistered repo on first use, and let `serve` register its own directory, when auto-import is enabled and permitted.

**Architecture:** `runinput.ResolveInput` gains an optional `AutoImport` hook called only when the registry lookup reports not-found. The CLI hook clones via `repo.Import` (atomic temp-dir clone, token auth). The API hook registers the served directory when its `origin` matches the issue's repo. A new global `$SHUTTLE_HOME/config.yaml` holds the master switch and owner allowlist.

**Tech Stack:** Go 1.26, go-git (Apache-2.0), cobra, chi, `yaml.v3`, SQLite registry (`modernc.org/sqlite`).

**Spec:** [`docs/superpowers/specs/2026-12-01-zero-touch-repo-discovery-design.md`](../specs/2026-12-01-zero-touch-repo-discovery-design.md)

## Global Constraints

- Go module: `github.com/savitharaghunathan/shuttle`. No new third-party dependencies; use go-git, `yaml.v3`, and stdlib only (MIT/Apache-2.0 rule).
- Global settings file: `$SHUTTLE_HOME/config.yaml`; keys `auto_import` (bool, default `false`) and `auto_import_owners` (list, default empty; `"*"` allows any; owner match case-insensitive). Unknown keys are an error. Missing or empty file means defaults. Malformed file is an error that names the path.
- Precedence: CLI `--import` (explicit, bypasses owner allowlist) > CLI `--no-import` (forces off) > API body `auto_import:false` (may disable only; can never enable) > config (`auto_import`, then `auto_import_owners` for clone) > default off. `--import` and `--no-import` are mutually exclusive; `--import` without `--issue` is an error.
- Clone credentials, in order: `GH_TOKEN`, `GITHUB_TOKEN`, `gh auth token --hostname github.com`, anonymous. Token goes only to `https://github.com` via go-git basic auth; it is never logged, never put in an error message, never written into `.git/config` or a remote URL. Error messages list source **names** only.
- Clone is atomic: clone into `$SHUTTLE_HOME/repos/.tmp/clone-*`, then `os.Rename` into `repos/<owner>/<name>`. A destination that is already a git repo is reused. A non-empty destination that is not a git repo is an error and is never deleted. On failure remove only this attempt's temp directory.
- The API never clones. It registers the served directory (`ImportOpts{LocalPath: served}`) only when its `origin` matches the issue's `owner/name` (case-insensitive). The served-repo guard in `servedRepoLookup` is unchanged.
- Registry lookups for issue runs are case-insensitive (exact match first, then case-folded).
- `ImportError` maps to HTTP 500 in the API for now (only local registration can fail there). If multi-repo serve later clones from the API, map it to 502.
- Do **not** add `Co-authored-by: Cursor` / `Assisted-by: Cursor` trailers to any commit. The sandboxed `git commit` may inject one; after each commit run the check in "Commit hygiene" below and strip it if present.
- Tests that touch go-git, `$TMPDIR` git inits, or the Go module cache may fail inside the sandbox with `operation not permitted`. Run Go suites unsandboxed when that happens.
- `internal/cli/integration_test.go` is behind `//go:build integration` (run with `go test -tags=integration ./internal/cli/...`); its helpers (`writeFakeGH`, `registerImportedRepo`, `writeFile`, ...) do not exist in the default build. New default-build tests must define their own helpers with different names.
- Work on branch `feat/zero-touch-repo-discovery`, one commit per task, in task order.

### Commit hygiene (after every commit)

```bash
git log -1 --format=%B | rg -q 'Co-authored-by' && {
  msg=$(git log -1 --format=%s)
  new=$(git commit-tree HEAD^{tree} -p HEAD~1 -m "$msg") && git update-ref -m "strip trailer" HEAD "$new"
}
git log -1 --format='%h %B'
```

Expected: the subject line only, no `Co-authored-by`.

---

## File Map

| File | Responsibility |
|------|----------------|
| `internal/config/global.go` | `Global`, `GlobalPath`, `LoadGlobal`, `OwnerPermitted` |
| `internal/config/global_test.go` | settings file tests |
| `internal/registry/registry.go` | add `Lookup` (exact, then case-folded); share a row scanner |
| `internal/registry/registry_test.go` | `Lookup` tests |
| `internal/runinput/errors.go` | `AutoImportSkippedError`, `ImportError`, `RepoNotImportedError.Hint` |
| `internal/runinput/input.go` | `Options.AutoImport`; hook call on not-found |
| `internal/runinput/input_test.go` | hook behavior tests |
| `internal/repo/auth.go` | `TokenSource`, `DefaultTokenSources`, `ResolveToken`, `cloneAuth` |
| `internal/repo/auth_test.go` | auth tests |
| `internal/repo/import.go` | `ImportOpts.Progress/Token`; atomic `ensureCheckout`; `plainClone` |
| `internal/repo/import_atomic_test.go` | atomic clone tests |
| `internal/cli/import.go` | pass `Progress: out` to `repo.Import` |
| `internal/cli/autoimport.go` | `autoImportFlags`, `newAutoImportHook`, test seams |
| `internal/cli/autoimport_test.go` | CLI hook + flag tests |
| `internal/cli/root.go` | `--import` / `--no-import` flags; `resolveRunInput` uses hook and `Lookup` |
| `internal/api/autoimport.go` | `registerServedHook`, `openHomeRegistry` |
| `internal/api/autoimport_test.go` | API tests |
| `internal/api/server.go` | `createRunRequest.AutoImport`; wire hook; `ImportError` → 500; use `Lookup` |
| `api/openapi.yaml` | `auto_import` on `CreateRunRequest` |
| `README.md` | auto-import docs |
| `docs/ROADMAP.md` | move item to Shipped |

---

### Task 1: Global settings file

**Files:**
- Create: `internal/config/global.go`
- Create: `internal/config/global_test.go`

**Interfaces:**
- Produces:
  - `type Global struct { AutoImport bool; AutoImportOwners []string }`
  - `func GlobalPath() string`
  - `func LoadGlobal() (Global, error)`
  - `func (g Global) OwnerPermitted(owner string) bool`

- [ ] **Step 1: Write the failing tests**

Create `internal/config/global_test.go`:

```go
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func useGlobalHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SHUTTLE_HOME", dir)
	return dir
}

func writeGlobalFile(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadGlobalMissingFileIsDefault(t *testing.T) {
	useGlobalHome(t)
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	if g.AutoImport || len(g.AutoImportOwners) != 0 {
		t.Fatalf("got %+v, want zero value", g)
	}
}

func TestLoadGlobalEmptyFileIsDefault(t *testing.T) {
	dir := useGlobalHome(t)
	writeGlobalFile(t, dir, "")
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	if g.AutoImport || len(g.AutoImportOwners) != 0 {
		t.Fatalf("got %+v, want zero value", g)
	}
}

func TestLoadGlobalReadsValues(t *testing.T) {
	dir := useGlobalHome(t)
	writeGlobalFile(t, dir, "auto_import: true\nauto_import_owners: [acme, Beta]\n")
	g, err := LoadGlobal()
	if err != nil {
		t.Fatal(err)
	}
	if !g.AutoImport || len(g.AutoImportOwners) != 2 {
		t.Fatalf("got %+v", g)
	}
}

func TestLoadGlobalUnknownKeyNamesPath(t *testing.T) {
	dir := useGlobalHome(t)
	path := writeGlobalFile(t, dir, "auto_imprt: true\n")
	_, err := LoadGlobal()
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("error = %v, want one naming %s", err, path)
	}
}

func TestLoadGlobalMalformedNamesPath(t *testing.T) {
	dir := useGlobalHome(t)
	path := writeGlobalFile(t, dir, "auto_import: [\n")
	_, err := LoadGlobal()
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("error = %v, want one naming %s", err, path)
	}
}

func TestGlobalPathUsesShuttleHome(t *testing.T) {
	dir := useGlobalHome(t)
	if got, want := GlobalPath(), filepath.Join(dir, "config.yaml"); got != want {
		t.Fatalf("GlobalPath() = %q, want %q", got, want)
	}
}

func TestOwnerPermitted(t *testing.T) {
	tests := []struct {
		name   string
		owners []string
		owner  string
		want   bool
	}{
		{"empty list denies", nil, "acme", false},
		{"exact", []string{"acme"}, "acme", true},
		{"case-insensitive", []string{"Acme"}, "aCME", true},
		{"other owner", []string{"beta"}, "acme", false},
		{"wildcard", []string{"*"}, "anyone", true},
		{"trims spaces", []string{" acme "}, "acme", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := Global{AutoImport: true, AutoImportOwners: tc.owners}
			if got := g.OwnerPermitted(tc.owner); got != tc.want {
				t.Fatalf("OwnerPermitted(%q) = %v, want %v", tc.owner, got, tc.want)
			}
		})
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/config/ -run 'Global|OwnerPermitted' -v`
Expected: FAIL to compile (`undefined: LoadGlobal`, `Global`, `GlobalPath`).

- [ ] **Step 3: Write the implementation**

Create `internal/config/global.go`:

```go
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/savitharaghunathan/shuttle/internal/home"
	"gopkg.in/yaml.v3"
)

// Global holds user-wide settings from $SHUTTLE_HOME/config.yaml. It is
// unrelated to the per-repo shuttle.yaml.
type Global struct {
	// AutoImport is the master switch for config-driven auto-import.
	AutoImport bool `yaml:"auto_import"`
	// AutoImportOwners lists GitHub owners permitted for config-driven clone.
	// "*" permits any owner.
	AutoImportOwners []string `yaml:"auto_import_owners"`
}

// GlobalPath returns the path of the global settings file.
func GlobalPath() string {
	return filepath.Join(home.Dir(), "config.yaml")
}

// LoadGlobal reads the global settings file. A missing or empty file yields
// the defaults. Unknown keys and malformed YAML are errors that name the path.
func LoadGlobal() (Global, error) {
	path := GlobalPath()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Global{}, nil
	}
	if err != nil {
		return Global{}, fmt.Errorf("read global config %s: %w", path, err)
	}

	var g Global
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&g); err != nil && !errors.Is(err, io.EOF) {
		return Global{}, fmt.Errorf("parse global config %s: %w", path, err)
	}
	return g, nil
}

// OwnerPermitted reports whether owner is on the auto-import allowlist.
func (g Global) OwnerPermitted(owner string) bool {
	for _, o := range g.AutoImportOwners {
		o = strings.TrimSpace(o)
		if o == "*" || strings.EqualFold(o, owner) {
			return true
		}
	}
	return false
}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/config/ -v`
Expected: PASS (all existing config tests plus the new ones).

- [ ] **Step 5: Commit**

```bash
git add internal/config/global.go internal/config/global_test.go
git commit -m "feat(config): add global settings file with auto_import controls"
```

Then run **Commit hygiene**.

---

### Task 2: Case-insensitive registry lookup

**Files:**
- Modify: `internal/registry/registry.go` (`Get`, new `Lookup`, new `scanRepo`)
- Modify: `internal/registry/registry_test.go`
- Modify: `internal/cli/root.go` (`resolveRunInput`: `reg.Get` → `reg.Lookup`)
- Modify: `internal/api/server.go` (`servedRepoLookup`: `reg.Get` → `reg.Lookup`)
- Test: `internal/api/autoimport_test.go` (created here; extended in Task 6)

**Interfaces:**
- Produces: `func (r *Registry) Lookup(owner, name string) (Repo, error)`: exact match first, then case-insensitive; returns `ErrNotFound` when neither matches. `Get` stays exact-only.

- [ ] **Step 1: Write the failing tests**

Append to `internal/registry/registry_test.go`:

```go
func TestRegistryLookupFoldsCase(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	if err := reg.Upsert(Repo{Owner: "Acme", Name: "Widget", URL: "https://github.com/Acme/Widget", Path: "/tmp/widget"}); err != nil {
		t.Fatal(err)
	}

	got, err := reg.Lookup("Acme", "Widget")
	if err != nil || got.Path != "/tmp/widget" {
		t.Fatalf("exact Lookup = %+v, %v", got, err)
	}
	got, err = reg.Lookup("acme", "widget")
	if err != nil || got.Path != "/tmp/widget" {
		t.Fatalf("folded Lookup = %+v, %v", got, err)
	}
	if _, err := reg.Lookup("acme", "other"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing Lookup err = %v, want ErrNotFound", err)
	}
	if _, err := reg.Get("acme", "widget"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get must stay exact-only, err = %v", err)
	}
}

func TestRegistryLookupPrefersExact(t *testing.T) {
	reg, err := Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	for _, r := range []Repo{
		{Owner: "Acme", Name: "Widget", URL: "u1", Path: "/tmp/upper"},
		{Owner: "acme", Name: "widget", URL: "u2", Path: "/tmp/lower"},
	} {
		if err := reg.Upsert(r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := reg.Lookup("acme", "widget")
	if err != nil || got.Path != "/tmp/lower" {
		t.Fatalf("Lookup = %+v, %v; want exact /tmp/lower", got, err)
	}
}
```

Add `"errors"` to that file's import block.

Create `internal/api/autoimport_test.go` with the registry-fold API test (the file is extended in Task 6):

```go
package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/registry"
)

func stubIssueFetch(context.Context, string, string, int) (string, error) {
	return "# Stub Issue\n\nbody\n", nil
}

func TestCreateRunIssueMatchesRegistryCaseInsensitively(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	reg, err := registry.Open(filepath.Join(os.Getenv("SHUTTLE_HOME"), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Repo{Owner: "Acme", Name: "Widget", URL: "https://github.com/Acme/Widget", Path: env.dir}); err != nil {
		t.Fatal(err)
	}
	_ = reg.Close()

	resp := env.post("/v1/runs?wait=1", `{"template_id":"sdlc","issue_url":"https://github.com/acme/widget/issues/7"}`)
	assertStatus(t, resp, http.StatusCreated, `"issue_ref":"acme/widget#7"`)
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/registry/ ./internal/api/ -run 'Lookup|CaseInsensitively' -v`
Expected: registry package fails to compile (`reg.Lookup undefined`); API test fails with 400 "not imported".

- [ ] **Step 3: Implement**

In `internal/registry/registry.go`, replace the whole `Get` function with:

```go
func (r *Registry) Get(owner, name string) (Repo, error) {
	row := r.db.QueryRow(`
SELECT owner, name, url, path, created_at, updated_at
FROM repos
WHERE owner = ? AND name = ?`, owner, name)

	repo, err := scanRepo(row)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Repo{}, fmt.Errorf("get repo %s/%s: %w", owner, name, err)
	}
	return repo, err
}

// Lookup finds a repo by owner/name: an exact match first, then a
// case-insensitive one, because GitHub owner and repo names are
// case-insensitive but the primary key is not.
func (r *Registry) Lookup(owner, name string) (Repo, error) {
	repo, err := r.Get(owner, name)
	if !errors.Is(err, ErrNotFound) {
		return repo, err
	}
	row := r.db.QueryRow(`
SELECT owner, name, url, path, created_at, updated_at
FROM repos
WHERE lower(owner) = lower(?) AND lower(name) = lower(?)
ORDER BY updated_at DESC
LIMIT 1`, owner, name)

	repo, err = scanRepo(row)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Repo{}, fmt.Errorf("lookup repo %s/%s: %w", owner, name, err)
	}
	return repo, err
}

func scanRepo(row *sql.Row) (Repo, error) {
	var repo Repo
	var createdAt, updatedAt string
	if err := row.Scan(&repo.Owner, &repo.Name, &repo.URL, &repo.Path, &createdAt, &updatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Repo{}, ErrNotFound
		}
		return Repo{}, err
	}
	repo.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdAt)
	repo.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedAt)
	return repo, nil
}
```

In `internal/cli/root.go` (`resolveRunInput`), change `entry, err := reg.Get(owner, name)` to `entry, err := reg.Lookup(owner, name)`.

In `internal/api/server.go` (`servedRepoLookup`), change `entry, err := reg.Get(owner, name)` to `entry, err := reg.Lookup(owner, name)`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/registry/ ./internal/api/ ./internal/cli/ -v 2>&1 | tail -30`
Expected: PASS. If go-git/tmp errors appear, rerun unsandboxed.

- [ ] **Step 5: Commit**

```bash
git add internal/registry internal/cli/root.go internal/api/server.go internal/api/autoimport_test.go
git commit -m "feat(registry): case-insensitive repo lookup for issue runs"
```

Then run **Commit hygiene**.

---

### Task 3: `runinput` auto-import hook and errors

**Files:**
- Modify: `internal/runinput/errors.go`
- Modify: `internal/runinput/input.go`
- Modify: `internal/runinput/input_test.go`

**Interfaces:**
- Produces:
  - `type AutoImportSkippedError struct{ Hint string }`: returned by a hook to decline; `ResolveInput` turns it into `RepoNotImportedError{Hint}`.
  - `type ImportError struct{ Owner, Name string; Tried []string; Err error }` with `Unwrap`.
  - `RepoNotImportedError` gains `Hint string`; its message appends ` (<hint>)` when non-empty.
  - `Options.AutoImport func(ctx context.Context, owner, name string) (localPath string, err error)`.

- [ ] **Step 1: Write the failing tests**

Append to `internal/runinput/input_test.go`:

```go
func notFoundLookup(string, string) (string, error) { return "", registry.ErrNotFound }

func TestResolveInputAutoImportResolvesMissingRepo(t *testing.T) {
	calls := 0
	in, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		FetchSpec:  fetchReturning("# T\n\nb"),
		AutoImport: func(_ context.Context, owner, name string) (string, error) {
			calls++
			if owner != "acme" || name != "widget" {
				t.Fatalf("hook got %s/%s, want acme/widget", owner, name)
			}
			return "/auto", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || in.CWD != "/auto" || in.IssueRef != "acme/widget#42" {
		t.Fatalf("calls=%d input=%+v", calls, in)
	}
}

func TestResolveInputAutoImportNotCalledWhenRegistered(t *testing.T) {
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: lookupAt("/imported"),
		FetchSpec:  fetchReturning("body"),
		AutoImport: func(context.Context, string, string) (string, error) {
			t.Fatal("hook must not run for a registered repo")
			return "", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestResolveInputAutoImportNotCalledOnOtherLookupErrors(t *testing.T) {
	boom := errors.New("registry offline")
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: func(string, string) (string, error) { return "", boom },
		AutoImport: func(context.Context, string, string) (string, error) {
			t.Fatal("hook must not run for non-not-found errors")
			return "", nil
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want %v", err, boom)
	}
}

func TestResolveInputAutoImportSkippedFallsBackToNotImported(t *testing.T) {
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		AutoImport: func(context.Context, string, string) (string, error) {
			return "", &AutoImportSkippedError{Hint: "owner not allowlisted"}
		},
	})
	var notImported *RepoNotImportedError
	if !errors.As(err, &notImported) {
		t.Fatalf("error = %v, want *RepoNotImportedError", err)
	}
	if notImported.Hint != "owner not allowlisted" || !strings.Contains(err.Error(), "(owner not allowlisted)") {
		t.Fatalf("hint not carried: %+v / %q", notImported, err.Error())
	}
}

func TestRepoNotImportedErrorWithoutHintIsUnchanged(t *testing.T) {
	err := &RepoNotImportedError{Owner: "acme", Name: "widget"}
	want := "repo acme/widget not imported; run: shuttle import repo https://github.com/acme/widget"
	if err.Error() != want {
		t.Fatalf("Error() = %q, want %q", err.Error(), want)
	}
}

func TestResolveInputAutoImportFailureIsImportError(t *testing.T) {
	cause := errors.New("clone failed")
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		AutoImport: func(context.Context, string, string) (string, error) { return "", cause },
	})
	var importErr *ImportError
	if !errors.As(err, &importErr) {
		t.Fatalf("error = %v, want *ImportError", err)
	}
	if importErr.Owner != "acme" || importErr.Name != "widget" || !errors.Is(err, cause) {
		t.Fatalf("ImportError = %+v", importErr)
	}
}

func TestResolveInputAutoImportKeepsExistingImportError(t *testing.T) {
	want := &ImportError{Owner: "acme", Name: "widget", Tried: []string{"GH_TOKEN", "anonymous"}, Err: errors.New("denied")}
	_, err := ResolveInput(context.Background(), issueURL, Options{
		LookupRepo: notFoundLookup,
		AutoImport: func(context.Context, string, string) (string, error) { return "", want },
	})
	var got *ImportError
	if !errors.As(err, &got) || got != want {
		t.Fatalf("error = %v, want the hook's *ImportError unchanged", err)
	}
	msg := err.Error()
	for _, frag := range []string{"auto-import acme/widget", "denied", "GH_TOKEN, anonymous", "shuttle import repo https://github.com/acme/widget"} {
		if !strings.Contains(msg, frag) {
			t.Fatalf("message %q missing %q", msg, frag)
		}
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/runinput/ -v 2>&1 | tail -20`
Expected: FAIL to compile (`unknown field AutoImport`, `undefined: AutoImportSkippedError`, `ImportError`, `Hint`).

- [ ] **Step 3: Implement**

In `internal/runinput/errors.go`, add `"strings"` to the imports and replace the `RepoNotImportedError` block with:

```go
// RepoNotImportedError reports an issue whose repo is missing from the registry.
// Hint, when set, explains why auto-import did not apply.
type RepoNotImportedError struct{ Owner, Name, Hint string }

func (e *RepoNotImportedError) Error() string {
	msg := fmt.Sprintf("repo %s/%s not imported; run: shuttle import repo https://github.com/%s/%s", e.Owner, e.Name, e.Owner, e.Name)
	if e.Hint != "" {
		msg += " (" + e.Hint + ")"
	}
	return msg
}

// AutoImportSkippedError is returned by an AutoImport hook that declines to
// act. ResolveInput reports it as a RepoNotImportedError carrying Hint.
type AutoImportSkippedError struct{ Hint string }

func (e *AutoImportSkippedError) Error() string { return "auto-import skipped" }

// ImportError reports a failed auto-import. Tried lists credential source
// names (never values).
type ImportError struct {
	Owner, Name string
	Tried       []string
	Err         error
}

func (e *ImportError) Error() string {
	msg := fmt.Sprintf("auto-import %s/%s: %v", e.Owner, e.Name, e.Err)
	if len(e.Tried) > 0 {
		msg += " (credentials tried: " + strings.Join(e.Tried, ", ") + ")"
	}
	msg += fmt.Sprintf("; import it manually with: shuttle import repo https://github.com/%s/%s", e.Owner, e.Name)
	return msg
}

func (e *ImportError) Unwrap() error { return e.Err }
```

In `internal/runinput/input.go`, replace the `Options` struct and the lookup block of `ResolveInput`.

New `Options`:

```go
// Options supplies the environment ResolveInput needs. LookupRepo is required
// when an issue URL is given; FetchSpec defaults to issue.FetchSpec.
type Options struct {
	FallbackCWD string
	LookupRepo  func(owner, name string) (localPath string, err error)
	FetchSpec   func(ctx context.Context, owner, name string, number int) (string, error)
	// AutoImport, when set, is called once if LookupRepo reports
	// registry.ErrNotFound. It returns the local checkout path, an
	// *AutoImportSkippedError to decline, or any other error on failure.
	AutoImport func(ctx context.Context, owner, name string) (localPath string, err error)
}
```

Replace this existing block:

```go
	path, err := opts.LookupRepo(owner, name)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			return Input{}, &RepoNotImportedError{Owner: owner, Name: name}
		}
		return Input{}, err
	}
```

with:

```go
	path, err := opts.LookupRepo(owner, name)
	if err != nil {
		if !errors.Is(err, registry.ErrNotFound) {
			return Input{}, err
		}
		if opts.AutoImport == nil {
			return Input{}, &RepoNotImportedError{Owner: owner, Name: name}
		}
		path, err = opts.AutoImport(ctx, owner, name)
		if err != nil {
			var skipped *AutoImportSkippedError
			if errors.As(err, &skipped) {
				return Input{}, &RepoNotImportedError{Owner: owner, Name: name, Hint: skipped.Hint}
			}
			var importErr *ImportError
			if errors.As(err, &importErr) {
				return Input{}, err
			}
			return Input{}, &ImportError{Owner: owner, Name: name, Err: err}
		}
	}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/runinput/ ./internal/api/ ./internal/cli/ -v 2>&1 | tail -20`
Expected: PASS (existing `RepoNotImportedError` messages unchanged).

- [ ] **Step 5: Commit**

```bash
git add internal/runinput
git commit -m "feat(runinput): add optional auto-import hook and error types"
```

Then run **Commit hygiene**.

---

### Task 4: Atomic clone with token auth in `repo.Import`

**Files:**
- Create: `internal/repo/auth.go`
- Create: `internal/repo/auth_test.go`
- Create: `internal/repo/import_atomic_test.go`
- Modify: `internal/repo/import.go`
- Modify: `internal/cli/import.go`

**Interfaces:**
- Produces:
  - `type TokenSource struct { Name string; Get func(ctx context.Context) string }`
  - `func DefaultTokenSources() []TokenSource` (`GH_TOKEN`, `GITHUB_TOKEN`, `gh auth token`)
  - `func ResolveToken(ctx context.Context, sources []TokenSource) (token string, tried []string)`: `tried` holds source names consulted, plus `"anonymous"` when no token was found
  - `ImportOpts` gains `Progress io.Writer` (nil discards) and `Token string` (empty means anonymous)
  - `Import` clones atomically via a temp directory under `$SHUTTLE_HOME/repos/.tmp/`

- [ ] **Step 1: Write the failing tests**

Create `internal/repo/auth_test.go`:

```go
package repo

import (
	"context"
	"slices"
	"testing"

	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

func TestResolveTokenFirstAvailable(t *testing.T) {
	sources := []TokenSource{
		{Name: "A", Get: func(context.Context) string { return "" }},
		{Name: "B", Get: func(context.Context) string { return "tok-b" }},
		{Name: "C", Get: func(context.Context) string {
			t.Fatal("C must not be consulted after B succeeds")
			return ""
		}},
	}
	token, tried := ResolveToken(context.Background(), sources)
	if token != "tok-b" || !slices.Equal(tried, []string{"A", "B"}) {
		t.Fatalf("token=%q tried=%v", token, tried)
	}
}

func TestResolveTokenFallsBackToAnonymous(t *testing.T) {
	sources := []TokenSource{{Name: "A", Get: func(context.Context) string { return "" }}}
	token, tried := ResolveToken(context.Background(), sources)
	if token != "" || !slices.Equal(tried, []string{"A", "anonymous"}) {
		t.Fatalf("token=%q tried=%v", token, tried)
	}
}

func TestResolveTokenNoSources(t *testing.T) {
	token, tried := ResolveToken(context.Background(), nil)
	if token != "" || !slices.Equal(tried, []string{"anonymous"}) {
		t.Fatalf("token=%q tried=%v", token, tried)
	}
}

func TestDefaultTokenSourcesOrderAndNames(t *testing.T) {
	t.Setenv("GH_TOKEN", "from-gh-token")
	t.Setenv("GITHUB_TOKEN", "from-github-token")
	sources := DefaultTokenSources()
	names := []string{sources[0].Name, sources[1].Name, sources[2].Name}
	if !slices.Equal(names, []string{"GH_TOKEN", "GITHUB_TOKEN", "gh auth token"}) {
		t.Fatalf("names = %v", names)
	}
	if got := sources[0].Get(context.Background()); got != "from-gh-token" {
		t.Fatalf("GH_TOKEN source = %q", got)
	}
	t.Setenv("GH_TOKEN", "")
	if got := sources[1].Get(context.Background()); got != "from-github-token" {
		t.Fatalf("GITHUB_TOKEN source = %q", got)
	}
}

func TestCloneAuthOnlyForGitHubHTTPS(t *testing.T) {
	if _, ok := cloneAuth("https://github.com/org/demo.git", "tok").(*githttp.BasicAuth); !ok {
		t.Fatal("github https with token must use basic auth")
	}
	for _, tc := range []struct{ name, url, token string }{
		{"empty token", "https://github.com/org/demo.git", ""},
		{"ssh url", "git@github.com:org/demo.git", "tok"},
		{"other host", "https://example.com/org/demo.git", "tok"},
		{"plain http", "http://github.com/org/demo.git", "tok"},
		{"bad url", "://nope", "tok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cloneAuth(tc.url, tc.token); got != nil {
				t.Fatalf("cloneAuth(%q) = %v, want nil", tc.url, got)
			}
		})
	}
}
```

Create `internal/repo/import_atomic_test.go`:

```go
package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/home"
	"github.com/savitharaghunathan/shuttle/internal/registry"
)

func writeFileAll(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func openAtomicRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	return reg
}

func TestImportCloneFailureLeavesNothingBehind(t *testing.T) {
	shuttleHome := t.TempDir()
	t.Setenv("SHUTTLE_HOME", shuttleHome)
	reg := openAtomicRegistry(t)

	boom := errors.New("boom")
	_, err := Import(context.Background(), "org/demo", reg, ImportOpts{
		CloneFn: func(ctx context.Context, url, dest string) error {
			writeFileAll(t, filepath.Join(dest, "partial.txt"), "x")
			return boom
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want wrapping %v", err, boom)
	}
	if _, statErr := os.Stat(home.RepoPath("org", "demo")); !os.IsNotExist(statErr) {
		t.Fatalf("destination exists after failed clone: %v", statErr)
	}
	entries, _ := os.ReadDir(filepath.Join(shuttleHome, "repos", ".tmp"))
	if len(entries) != 0 {
		t.Fatalf("temp clone dirs left behind: %v", entries)
	}
	if _, err := reg.Get("org", "demo"); !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("registry entry after failed clone: %v", err)
	}
}

func TestImportRefusesNonGitDestinationAndKeepsIt(t *testing.T) {
	shuttleHome := t.TempDir()
	t.Setenv("SHUTTLE_HOME", shuttleHome)
	reg := openAtomicRegistry(t)

	dest := home.RepoPath("org", "demo")
	writeFileAll(t, filepath.Join(dest, "precious.txt"), "keep me")

	called := false
	_, err := Import(context.Background(), "org/demo", reg, ImportOpts{
		CloneFn: func(context.Context, string, string) error {
			called = true
			return nil
		},
	})
	if err == nil {
		t.Fatal("Import over a non-git directory succeeded, want error")
	}
	if called {
		t.Fatal("clone must not run when the destination is a non-git directory")
	}
	if _, statErr := os.Stat(filepath.Join(dest, "precious.txt")); statErr != nil {
		t.Fatalf("existing destination was modified: %v", statErr)
	}
}

func TestImportConcurrentWinnerIsReused(t *testing.T) {
	shuttleHome := t.TempDir()
	t.Setenv("SHUTTLE_HOME", shuttleHome)
	reg := openAtomicRegistry(t)

	dest := home.RepoPath("org", "demo")
	got, err := Import(context.Background(), "org/demo", reg, ImportOpts{
		CloneFn: func(ctx context.Context, url, tmp string) error {
			writeFileAll(t, filepath.Join(tmp, ".git", "HEAD"), "loser")
			// A concurrent import lands its checkout while ours is cloning.
			writeFileAll(t, filepath.Join(dest, ".git", "HEAD"), "winner")
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Path != dest {
		t.Fatalf("Path = %q, want %q", got.Path, dest)
	}
	data, _ := os.ReadFile(filepath.Join(dest, ".git", "HEAD"))
	if string(data) != "winner" {
		t.Fatalf("destination HEAD = %q, want the winner's checkout kept", data)
	}
	entries, _ := os.ReadDir(filepath.Join(shuttleHome, "repos", ".tmp"))
	if len(entries) != 0 {
		t.Fatalf("temp clone dirs left behind: %v", entries)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/repo/ -run 'ResolveToken|DefaultTokenSources|CloneAuth|CloneFailure|NonGit|ConcurrentWinner' -v 2>&1 | tail -20`
Expected: FAIL to compile (`undefined: TokenSource`, `ResolveToken`, `cloneAuth`, ...).

- [ ] **Step 3: Implement auth**

Create `internal/repo/auth.go`:

```go
package repo

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// TokenSource is one place a GitHub token can come from. Get returns "" when
// the source has no token.
type TokenSource struct {
	Name string
	Get  func(ctx context.Context) string
}

// DefaultTokenSources returns the credential order for auto-import clones:
// GH_TOKEN, GITHUB_TOKEN, then `gh auth token`.
func DefaultTokenSources() []TokenSource {
	return []TokenSource{
		{Name: "GH_TOKEN", Get: func(context.Context) string { return strings.TrimSpace(os.Getenv("GH_TOKEN")) }},
		{Name: "GITHUB_TOKEN", Get: func(context.Context) string { return strings.TrimSpace(os.Getenv("GITHUB_TOKEN")) }},
		{Name: "gh auth token", Get: ghAuthToken},
	}
}

func ghAuthToken(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ResolveToken returns the first available token and the names of the sources
// consulted, plus "anonymous" when none produced a token. Names only; token
// values never appear in tried.
func ResolveToken(ctx context.Context, sources []TokenSource) (token string, tried []string) {
	for _, s := range sources {
		tried = append(tried, s.Name)
		if t := s.Get(ctx); t != "" {
			return t, tried
		}
	}
	return "", append(tried, "anonymous")
}

// cloneAuth returns go-git auth for an HTTPS github.com clone URL, or nil.
// The token is held in memory only; go-git does not write it to .git/config.
func cloneAuth(rawURL, token string) transport.AuthMethod {
	if token == "" {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" {
		return nil
	}
	return &githttp.BasicAuth{Username: "x-access-token", Password: token}
}
```

- [ ] **Step 4: Implement atomic clone**

In `internal/repo/import.go`:

Add `"io"` to the import block (keep the others).

Replace the `ImportOpts` struct with:

```go
type ImportOpts struct {
	// LocalPath, when set, registers an existing checkout and never clones.
	LocalPath string
	CloneFn   func(ctx context.Context, url, dest string) error
	// Progress receives clone progress output; nil discards it.
	Progress io.Writer
	// Token authenticates HTTPS clones of github.com; empty means anonymous.
	Token string
}
```

Replace everything from `func importClone(` to the end of the file (this removes `defaultClone`) with:

```go
func importClone(ctx context.Context, rawURL string, reg *registry.Registry, opts ImportOpts) (registry.Repo, error) {
	owner, name, err := ParseGitHubURL(rawURL)
	if err != nil {
		return registry.Repo{}, err
	}

	dest := home.RepoPath(owner, name)
	if err := ensureCheckout(ctx, CloneURLFromImport(rawURL, owner, name), dest, owner+"/"+name, opts); err != nil {
		return registry.Repo{}, err
	}

	testCmd := DetectTestCommand(dest)
	if err := WriteShuttleYAMLIfAbsent(dest, testCmd); err != nil {
		return registry.Repo{}, err
	}

	entry := registry.Repo{
		Owner: owner,
		Name:  name,
		URL:   NormalizeRemoteURL(owner, name),
		Path:  dest,
	}
	if err := reg.Upsert(entry); err != nil {
		return registry.Repo{}, err
	}
	return reg.Get(owner, name)
}

// ensureCheckout makes dest a git checkout of cloneURL without ever leaving a
// partial clone at dest. An existing git checkout is reused; a non-empty
// non-git directory is an error and is never modified.
func ensureCheckout(ctx context.Context, cloneURL, dest, label string, opts ImportOpts) error {
	if IsGitRepo(dest) {
		return nil
	}
	if entries, err := os.ReadDir(dest); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s exists but is not a git repository; remove it or import a different path", dest)
	}

	tmpRoot := filepath.Join(home.ReposDir(), ".tmp")
	if err := os.MkdirAll(tmpRoot, 0o755); err != nil {
		return fmt.Errorf("create repos dir: %w", err)
	}
	tmp, err := os.MkdirTemp(tmpRoot, "clone-")
	if err != nil {
		return fmt.Errorf("create temp clone dir: %w", err)
	}
	defer os.RemoveAll(tmp)

	clone := opts.CloneFn
	if clone == nil {
		clone = func(ctx context.Context, url, d string) error {
			return plainClone(ctx, url, d, opts.Progress, opts.Token)
		}
	}
	if err := clone(ctx, cloneURL, tmp); err != nil {
		return fmt.Errorf("clone %s: %w", label, err)
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create repos dir: %w", err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		if IsGitRepo(dest) {
			return nil // a concurrent import won the race; reuse its checkout
		}
		return fmt.Errorf("move clone into place: %w", err)
	}
	return nil
}

func plainClone(ctx context.Context, url, dest string, progress io.Writer, token string) error {
	_, err := git.PlainCloneContext(ctx, dest, false, &git.CloneOptions{
		URL:      url,
		Progress: progress,
		Auth:     cloneAuth(url, token),
	})
	return err
}
```

In `internal/cli/import.go`, change `opts := repo.ImportOpts{}` to:

```go
			opts := repo.ImportOpts{Progress: out}
```

(Previously clone progress went to `os.Stdout`; `out` is the command's stdout writer, so `shuttle import repo` output is unchanged.)

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/repo/ ./internal/cli/ -v 2>&1 | tail -30`
Expected: PASS, including the pre-existing `TestImport*` tests (they exercise the new `ensureCheckout` through `CloneFn`). Rerun unsandboxed if go-git temp-dir errors appear.

- [ ] **Step 6: Commit**

```bash
git add internal/repo internal/cli/import.go
git commit -m "feat(repo): atomic temp-dir clone and token auth for imports"
```

Then run **Commit hygiene**.

---

### Task 5: CLI flags and auto-import hook

**Files:**
- Create: `internal/cli/autoimport.go`
- Create: `internal/cli/autoimport_test.go`
- Modify: `internal/cli/root.go` (`newRunCommand`, `resolveRunInput`)

**Interfaces:**
- Consumes: `config.LoadGlobal`, `Global.OwnerPermitted`, `repo.ResolveToken`, `repo.DefaultTokenSources`, `repo.Import`, `runinput.AutoImportSkippedError`, `runinput.ImportError`, `Registry.Lookup`.
- Produces:
  - `type autoImportFlags struct{ Import, NoImport bool }`
  - `func newAutoImportHook(errOut io.Writer, flags autoImportFlags, getReg func() (*registry.Registry, error)) func(ctx context.Context, owner, name string) (string, error)`
  - `func resolveRunInput(ctx context.Context, issueURL string, flags autoImportFlags, errOut io.Writer) (cwd, specContent, issueRef string, err error)`
  - Test seams: `var autoImportCloneFn func(ctx context.Context, url, dest string) error` (nil means real clone), `var autoImportTokenSources = repo.DefaultTokenSources`

- [ ] **Step 1: Write the failing tests**

Create `internal/cli/autoimport_test.go`:

```go
package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/repo"
	"github.com/savitharaghunathan/shuttle/internal/runinput"
)

const autoImportIssueURL = "https://github.com/acme/widget/issues/42"

type autoImportEnv struct {
	home       string
	cloneCalls int
	errOut     bytes.Buffer
}

func newAutoImportEnv(t *testing.T) *autoImportEnv {
	t.Helper()
	env := &autoImportEnv{home: t.TempDir()}
	t.Setenv("SHUTTLE_HOME", env.home)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	fakeBin := filepath.Join(t.TempDir(), "bin")
	writeStubGH(t, fakeBin)
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	autoImportCloneFn = func(ctx context.Context, url, dest string) error {
		env.cloneCalls++
		if err := os.MkdirAll(filepath.Join(dest, ".git"), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dest, "go.mod"), []byte("module widget\n"), 0o644)
	}
	autoImportTokenSources = func() []repo.TokenSource { return nil }
	t.Cleanup(func() {
		autoImportCloneFn = nil
		autoImportTokenSources = repo.DefaultTokenSources
	})
	return env
}

// writeStubGH installs a fake `gh` that answers only `gh issue view`. The
// helpers in integration_test.go are behind //go:build integration, so this
// file defines its own.
func writeStubGH(t *testing.T, binDir string) {
	t.Helper()
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"issue\" ] && [ \"$2\" = \"view\" ]; then\n" +
		"  echo '{\"title\":\"Stub Issue\",\"body\":\"Stub issue body\"}'\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (e *autoImportEnv) writeConfig(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.home, "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (e *autoImportEnv) resolve(flags autoImportFlags) (cwd, spec, ref string, err error) {
	return resolveRunInput(context.Background(), autoImportIssueURL, flags, &e.errOut)
}

func (e *autoImportEnv) wantPath() string {
	return filepath.Join(e.home, "repos", "acme", "widget")
}

func (e *autoImportEnv) registryEntry(t *testing.T) (registry.Repo, error) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(e.home, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	return reg.Get("acme", "widget")
}

func TestAutoImportFlagClonesAndRegisters(t *testing.T) {
	env := newAutoImportEnv(t)
	cwd, spec, ref, err := env.resolve(autoImportFlags{Import: true})
	if err != nil {
		t.Fatal(err)
	}
	if cwd != env.wantPath() || ref != "acme/widget#42" || !strings.Contains(spec, "Stub Issue") {
		t.Fatalf("cwd=%q ref=%q spec=%q", cwd, ref, spec)
	}
	if env.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want 1", env.cloneCalls)
	}
	entry, err := env.registryEntry(t)
	if err != nil || entry.Path != env.wantPath() {
		t.Fatalf("registry entry = %+v, %v", entry, err)
	}
	if !strings.Contains(env.errOut.String(), "auto-import: importing acme/widget") {
		t.Fatalf("stderr %q missing import notice", env.errOut.String())
	}
}

func TestAutoImportConfigAllowlistedOwnerClones(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: true\nauto_import_owners: [Acme]\n")
	if _, _, _, err := env.resolve(autoImportFlags{}); err != nil {
		t.Fatal(err)
	}
	if env.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want 1", env.cloneCalls)
	}
}

func TestAutoImportConfigWildcardClones(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: true\nauto_import_owners: ['*']\n")
	if _, _, _, err := env.resolve(autoImportFlags{}); err != nil {
		t.Fatal(err)
	}
	if env.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want 1", env.cloneCalls)
	}
}

func TestAutoImportConfigOwnerNotAllowlisted(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: true\nauto_import_owners: [other]\n")
	_, _, _, err := env.resolve(autoImportFlags{})
	var notImported *runinput.RepoNotImportedError
	if !errors.As(err, &notImported) {
		t.Fatalf("error = %v, want *RepoNotImportedError", err)
	}
	if !strings.Contains(notImported.Hint, "auto_import_owners") {
		t.Fatalf("hint %q should name auto_import_owners", notImported.Hint)
	}
	if env.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0", env.cloneCalls)
	}
}

func TestAutoImportOffByDefault(t *testing.T) {
	env := newAutoImportEnv(t)
	_, _, _, err := env.resolve(autoImportFlags{})
	var notImported *runinput.RepoNotImportedError
	if !errors.As(err, &notImported) || notImported.Hint != "" {
		t.Fatalf("error = %v, want *RepoNotImportedError with no hint", err)
	}
	if env.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0", env.cloneCalls)
	}
}

func TestAutoImportNoImportFlagOverridesConfig(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: true\nauto_import_owners: ['*']\n")
	_, _, _, err := env.resolve(autoImportFlags{NoImport: true})
	var notImported *runinput.RepoNotImportedError
	if !errors.As(err, &notImported) {
		t.Fatalf("error = %v, want *RepoNotImportedError", err)
	}
	if env.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0", env.cloneCalls)
	}
}

func TestAutoImportFlagBypassesAllowlistAndConfig(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: false\nauto_import_owners: [other]\n")
	if _, _, _, err := env.resolve(autoImportFlags{Import: true}); err != nil {
		t.Fatal(err)
	}
	if env.cloneCalls != 1 {
		t.Fatalf("clone calls = %d, want 1", env.cloneCalls)
	}
}

func TestAutoImportImportFlagIgnoresMalformedConfig(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: [\n")
	if _, _, _, err := env.resolve(autoImportFlags{Import: true}); err != nil {
		t.Fatalf("--import must not depend on config.yaml: %v", err)
	}
}

func TestAutoImportMalformedConfigIsError(t *testing.T) {
	env := newAutoImportEnv(t)
	env.writeConfig(t, "auto_import: [\n")
	_, _, _, err := env.resolve(autoImportFlags{})
	if err == nil || !strings.Contains(err.Error(), "config.yaml") {
		t.Fatalf("error = %v, want one naming config.yaml", err)
	}
	if env.cloneCalls != 0 {
		t.Fatalf("clone calls = %d, want 0", env.cloneCalls)
	}
}

func TestAutoImportSkipsRegisteredRepo(t *testing.T) {
	env := newAutoImportEnv(t)
	existing := t.TempDir()
	reg, err := registry.Open(filepath.Join(env.home, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Repo{Owner: "acme", Name: "widget", URL: "https://github.com/acme/widget", Path: existing}); err != nil {
		t.Fatal(err)
	}
	_ = reg.Close()

	cwd, _, _, err := env.resolve(autoImportFlags{Import: true})
	if err != nil {
		t.Fatal(err)
	}
	if cwd != existing || env.cloneCalls != 0 {
		t.Fatalf("cwd=%q clone calls=%d, want %q and 0", cwd, env.cloneCalls, existing)
	}
}

func TestAutoImportCloneFailureLeavesNothingAndHidesToken(t *testing.T) {
	env := newAutoImportEnv(t)
	autoImportTokenSources = func() []repo.TokenSource {
		return []repo.TokenSource{{Name: "GH_TOKEN", Get: func(context.Context) string { return "s3cret-token" }}}
	}
	autoImportCloneFn = func(ctx context.Context, url, dest string) error {
		_ = os.WriteFile(filepath.Join(dest, "partial.txt"), []byte("x"), 0o644)
		return errors.New("authentication required")
	}

	_, _, _, err := env.resolve(autoImportFlags{Import: true})
	var importErr *runinput.ImportError
	if !errors.As(err, &importErr) {
		t.Fatalf("error = %v, want *runinput.ImportError", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "GH_TOKEN") || strings.Contains(msg, "s3cret-token") {
		t.Fatalf("message %q must name the source and never the token value", msg)
	}
	if _, statErr := os.Stat(env.wantPath()); !os.IsNotExist(statErr) {
		t.Fatalf("destination exists after failed clone: %v", statErr)
	}
	entries, _ := os.ReadDir(filepath.Join(env.home, "repos", ".tmp"))
	if len(entries) != 0 {
		t.Fatalf("temp clone dirs left behind: %v", entries)
	}
	if _, regErr := env.registryEntry(t); !errors.Is(regErr, registry.ErrNotFound) {
		t.Fatalf("registry entry after failed clone: %v", regErr)
	}
}

func TestRunImportFlagsAreMutuallyExclusive(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := NewRootCommand(&out, &errOut)
	cmd.SetArgs([]string{"run", "-t", "pr-factory", "--issue", autoImportIssueURL, "--import", "--no-import"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "no-import") {
		t.Fatalf("error = %v, want a mutual-exclusion error naming the flags", err)
	}
}

func TestRunImportRequiresIssue(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := NewRootCommand(&out, &errOut)
	cmd.SetArgs([]string{"run", "-t", "pr-factory", "--spec", "spec.md", "--import"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--import requires --issue") {
		t.Fatalf("error = %v, want %q", err, "--import requires --issue")
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/cli/ -run 'AutoImport|RunImport' -v 2>&1 | tail -20`
Expected: FAIL to compile (`undefined: autoImportFlags`, `autoImportCloneFn`, `resolveRunInput` signature).

- [ ] **Step 3: Implement the hook**

Create `internal/cli/autoimport.go`:

```go
package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/repo"
	"github.com/savitharaghunathan/shuttle/internal/runinput"
)

// autoImportFlags are the per-run overrides from --import / --no-import.
type autoImportFlags struct{ Import, NoImport bool }

// Test seams. A nil autoImportCloneFn means the real go-git clone.
var (
	autoImportCloneFn      func(ctx context.Context, url, dest string) error
	autoImportTokenSources = repo.DefaultTokenSources
)

// newAutoImportHook returns the runinput.Options.AutoImport hook for the CLI.
//
// Precedence: --no-import forces off; --import forces on and bypasses the
// owner allowlist (an explicit act, like `shuttle import repo`); otherwise
// $SHUTTLE_HOME/config.yaml decides (auto_import plus auto_import_owners).
func newAutoImportHook(errOut io.Writer, flags autoImportFlags, getReg func() (*registry.Registry, error)) func(ctx context.Context, owner, name string) (string, error) {
	return func(ctx context.Context, owner, name string) (string, error) {
		if flags.NoImport {
			return "", &runinput.AutoImportSkippedError{}
		}
		if !flags.Import {
			g, err := config.LoadGlobal()
			if err != nil {
				return "", err
			}
			if !g.AutoImport {
				return "", &runinput.AutoImportSkippedError{}
			}
			if !g.OwnerPermitted(owner) {
				return "", &runinput.AutoImportSkippedError{
					Hint: fmt.Sprintf("auto_import is on but %q is not in auto_import_owners in %s", owner, config.GlobalPath()),
				}
			}
		}

		reg, err := getReg()
		if err != nil {
			return "", err
		}
		token, tried := repo.ResolveToken(ctx, autoImportTokenSources())

		fmt.Fprintf(errOut, "auto-import: importing %s/%s\n", owner, name)
		entry, err := repo.Import(ctx, fmt.Sprintf("https://github.com/%s/%s", owner, name), reg, repo.ImportOpts{
			CloneFn:  autoImportCloneFn,
			Progress: errOut,
			Token:    token,
		})
		if err != nil {
			return "", &runinput.ImportError{Owner: owner, Name: name, Tried: tried, Err: err}
		}
		fmt.Fprintf(errOut, "auto-import: registered %s/%s at %s\n", entry.Owner, entry.Name, entry.Path)
		return entry.Path, nil
	}
}
```

- [ ] **Step 4: Wire flags and `resolveRunInput`**

In `internal/cli/root.go`, `newRunCommand`:

Add variables next to the others:

```go
	var importFlag bool
	var noImportFlag bool
```

At the very top of `RunE` (before `runinput.ResolveTemplate`) add:

```go
			if importFlag && issueURL == "" {
				return errors.New("--import requires --issue")
			}
```

Change the `resolveRunInput` call to:

```go
			cwd, specContent, issueRef, err := resolveRunInput(cmd.Context(), issueURL, autoImportFlags{Import: importFlag, NoImport: noImportFlag}, errOut)
```

After the existing `cmd.Flags()` lines (before `return cmd`) add:

```go
	cmd.Flags().BoolVar(&importFlag, "import", false, "clone and register the issue's repo if it is not imported (overrides config.yaml; bypasses auto_import_owners)")
	cmd.Flags().BoolVar(&noImportFlag, "no-import", false, "never auto-import, even if config.yaml enables it")
	cmd.MarkFlagsMutuallyExclusive("import", "no-import")
```

Change the `--issue` flag help text to `"GitHub issue URL (repo must be imported, or enable auto-import)"`.

Replace the whole `resolveRunInput` function with:

```go
func resolveRunInput(ctx context.Context, issueURL string, flags autoImportFlags, errOut io.Writer) (cwd, specContent, issueRef string, err error) {
	var reg *registry.Registry
	defer func() {
		if reg != nil {
			_ = reg.Close()
		}
	}()
	getReg := func() (*registry.Registry, error) {
		if reg == nil {
			opened, err := openRegistry()
			if err != nil {
				return nil, err
			}
			reg = opened
		}
		return reg, nil
	}
	opts := runinput.Options{
		LookupRepo: func(owner, name string) (string, error) {
			r, err := getReg()
			if err != nil {
				return "", err
			}
			entry, err := r.Lookup(owner, name)
			if err != nil {
				return "", err
			}
			return entry.Path, nil
		},
		AutoImport: newAutoImportHook(errOut, flags, getReg),
	}
	in, err := runinput.ResolveInput(ctx, issueURL, opts)
	if err != nil {
		return "", "", "", err
	}
	return in.CWD, in.SpecContent, in.IssueRef, nil
}
```

Run `rg -n 'resolveRunInput\(' internal` and confirm the only call sites are the one in `newRunCommand` and the tests in `autoimport_test.go`.

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/cli/ -v 2>&1 | tail -40`
Expected: PASS (default build; the new tests are self-contained and do not need the `integration` tag).

Then run the tagged e2e suite, which exercises `resolveRunInput` through real `run --issue` flows: `go test -tags=integration -count=1 ./internal/cli/... 2>&1 | tail -30`
Expected: PASS. Rerun unsandboxed if go-git / temp-dir errors appear.

- [ ] **Step 6: Commit**

```bash
git add internal/cli
git commit -m "feat(cli): auto-import repos on run --issue with --import/--no-import"
```

Then run **Commit hygiene**.

---

### Task 6: API registers the served directory

**Files:**
- Create: `internal/api/autoimport.go`
- Modify: `internal/api/autoimport_test.go` (created in Task 2)
- Modify: `internal/api/server.go`

**Interfaces:**
- Consumes: `config.LoadGlobal`, `repo.OriginRemoteURL`, `repo.ParseGitHubURL`, `repo.Import`, `runinput.AutoImportSkippedError`.
- Produces:
  - `createRunRequest.AutoImport *bool` (`json:"auto_import,omitempty"`): may disable, never enable
  - `func (s *Server) registerServedHook(g config.Global, override *bool) func(ctx context.Context, owner, name string) (string, error)`
  - `func openHomeRegistry() (*registry.Registry, error)`

- [ ] **Step 1: Write the failing tests**

Replace the import block of `internal/api/autoimport_test.go` with:

```go
import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	gogitconfig "github.com/go-git/go-git/v5/config"
	"github.com/savitharaghunathan/shuttle/internal/registry"
)
```

Append:

```go
func initServedRepo(t *testing.T, dir, origin string) {
	t.Helper()
	r, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatalf("PlainInit: %v", err)
	}
	if _, err := r.CreateRemote(&gogitconfig.RemoteConfig{Name: "origin", URLs: []string{origin}}); err != nil {
		t.Fatalf("CreateRemote: %v", err)
	}
}

func writeGlobalConfig(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(os.Getenv("SHUTTLE_HOME"), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func registryEntry(t *testing.T, owner, name string) (registry.Repo, error) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(os.Getenv("SHUTTLE_HOME"), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	return reg.Get(owner, name)
}

const autoImportCreate = `{"template_id":"sdlc","issue_url":"https://github.com/acme/widget/issues/7"}`

func TestCreateRunAutoImportRegistersServedDir(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	initServedRepo(t, env.dir, "https://github.com/acme/widget.git")
	writeGlobalConfig(t, "auto_import: true\n")

	resp := env.post("/v1/runs?wait=1", autoImportCreate)
	assertStatus(t, resp, http.StatusCreated, `"issue_ref":"acme/widget#7"`)

	entry, err := registryEntry(t, "acme", "widget")
	if err != nil || entry.Path != env.dir {
		t.Fatalf("registry entry = %+v, %v; want path %q", entry, err, env.dir)
	}
}

func TestCreateRunAutoImportOffByDefault(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	initServedRepo(t, env.dir, "https://github.com/acme/widget.git")

	assertStatus(t, env.post("/v1/runs", autoImportCreate), http.StatusBadRequest, "not imported")
	if _, err := registryEntry(t, "acme", "widget"); err == nil {
		t.Fatal("repo registered although auto-import is off")
	}
}

func TestCreateRunAutoImportRequestCanDisable(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	initServedRepo(t, env.dir, "https://github.com/acme/widget.git")
	writeGlobalConfig(t, "auto_import: true\n")

	resp := env.post("/v1/runs", `{"template_id":"sdlc","auto_import":false,"issue_url":"https://github.com/acme/widget/issues/7"}`)
	assertStatus(t, resp, http.StatusBadRequest, "not imported")
	if _, err := registryEntry(t, "acme", "widget"); err == nil {
		t.Fatal("repo registered although the request disabled auto-import")
	}
}

func TestCreateRunAutoImportRequestCannotEnable(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	initServedRepo(t, env.dir, "https://github.com/acme/widget.git")

	resp := env.post("/v1/runs", `{"template_id":"sdlc","auto_import":true,"issue_url":"https://github.com/acme/widget/issues/7"}`)
	assertStatus(t, resp, http.StatusBadRequest, "not imported")
	if _, err := registryEntry(t, "acme", "widget"); err == nil {
		t.Fatal("request enabled auto-import over config")
	}
}

func TestCreateRunAutoImportOriginMismatchStaysNotImported(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	initServedRepo(t, env.dir, "https://github.com/other/thing.git")
	writeGlobalConfig(t, "auto_import: true\n")

	resp := env.post("/v1/runs", autoImportCreate)
	assertStatus(t, resp, http.StatusBadRequest, "not imported")
	if _, err := registryEntry(t, "acme", "widget"); err == nil {
		t.Fatal("served dir registered under a repo its origin does not match")
	}
}

func TestCreateRunAutoImportMatchesOriginCaseInsensitively(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	initServedRepo(t, env.dir, "https://github.com/Acme/Widget.git")
	writeGlobalConfig(t, "auto_import: true\n")

	assertStatus(t, env.post("/v1/runs?wait=1", autoImportCreate), http.StatusCreated, `"issue_ref":"acme/widget#7"`)
}

func TestCreateRunMalformedGlobalConfigIs500ForIssueRuns(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	initServedRepo(t, env.dir, "https://github.com/acme/widget.git")
	writeGlobalConfig(t, "auto_import: [\n")

	assertStatus(t, env.post("/v1/runs", autoImportCreate), http.StatusInternalServerError, "config.yaml")
	// Non-issue creates never read the global config.
	assertStatus(t, env.post("/v1/runs?wait=1", `{"template_id":"demo"}`), http.StatusCreated, "")
}
```

(`stubIssueFetch` and `TestCreateRunIssueMatchesRegistryCaseInsensitively` already exist from Task 2; the `context` and `net/http` imports are used by them.)

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/api/ -run 'AutoImport|MalformedGlobal' -v 2>&1 | tail -30`
Expected: FAIL. The register test gets 400 "not imported" because there is no hook yet, and the 500 test gets 400.

- [ ] **Step 3: Implement the hook**

Create `internal/api/autoimport.go`:

```go
package api

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/home"
	"github.com/savitharaghunathan/shuttle/internal/registry"
	"github.com/savitharaghunathan/shuttle/internal/repo"
	"github.com/savitharaghunathan/shuttle/internal/runinput"
)

// openHomeRegistry opens the global repo registry under SHUTTLE_HOME.
func openHomeRegistry() (*registry.Registry, error) {
	if err := os.MkdirAll(home.Dir(), 0o755); err != nil {
		return nil, err
	}
	return registry.Open(home.RegistryDB())
}

// registerServedHook returns the runinput AutoImport hook for the API.
//
// The server serves exactly one repo, so it never clones. When auto-import is
// enabled it registers the served directory, but only if that directory's
// origin is the issue's owner/name. A request may pass auto_import:false to
// opt out; it can never turn auto-import on over the global config.
func (s *Server) registerServedHook(g config.Global, override *bool) func(ctx context.Context, owner, name string) (string, error) {
	return func(ctx context.Context, owner, name string) (string, error) {
		if !g.AutoImport || (override != nil && !*override) {
			return "", &runinput.AutoImportSkippedError{}
		}

		served := s.cwd
		if served == "" {
			wd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			served = wd
		}

		mismatch := &runinput.AutoImportSkippedError{
			Hint: fmt.Sprintf("auto-import only registers the served directory when its origin is %s/%s", owner, name),
		}
		remote, err := repo.OriginRemoteURL(served)
		if err != nil {
			return "", mismatch
		}
		remoteOwner, remoteName, err := repo.ParseGitHubURL(remote)
		if err != nil || !strings.EqualFold(remoteOwner, owner) || !strings.EqualFold(remoteName, name) {
			return "", mismatch
		}

		reg, err := openHomeRegistry()
		if err != nil {
			return "", err
		}
		defer reg.Close()
		entry, err := repo.Import(ctx, "", reg, repo.ImportOpts{LocalPath: served})
		if err != nil {
			return "", err
		}
		return entry.Path, nil
	}
}
```

- [ ] **Step 4: Wire it into `createRun`**

In `internal/api/server.go`:

Add `"github.com/savitharaghunathan/shuttle/internal/config"` to the imports.

Add to `createRunRequest` (after `Remote`):

```go
	// AutoImport may be false to opt out of auto-import for this request. It
	// cannot enable auto-import that the global config leaves off.
	AutoImport *bool `json:"auto_import,omitempty"`
```

In `createRun`, replace:

```go
	opts := runinput.Options{FallbackCWD: s.cwd, FetchSpec: s.fetchSpec}
	lookup, closeLookup := s.servedRepoLookup()
	defer closeLookup()
	opts.LookupRepo = lookup
```

with:

```go
	opts := runinput.Options{FallbackCWD: s.cwd, FetchSpec: s.fetchSpec}
	lookup, closeLookup := s.servedRepoLookup()
	defer closeLookup()
	opts.LookupRepo = lookup
	if req.IssueURL != "" {
		global, err := config.LoadGlobal()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		opts.AutoImport = s.registerServedHook(global, req.AutoImport)
	}
```

In `inputErrorStatus`, replace the function with:

```go
func inputErrorStatus(err error) int {
	var fetchErr *runinput.FetchError
	if errors.As(err, &fetchErr) {
		return http.StatusBadGateway
	}
	var importErr *runinput.ImportError
	if errors.As(err, &importErr) {
		// Only local registration can fail here; the API never clones. If
		// multi-repo serve later clones from the API, map this to 502.
		return http.StatusInternalServerError
	}
	return http.StatusBadRequest
}
```

In `servedRepoLookup`, replace the registry-opening block inside `base`:

```go
			if reg == nil {
				if err := os.MkdirAll(home.Dir(), 0o755); err != nil {
					return "", err
				}
				opened, err := registry.Open(home.RegistryDB())
				if err != nil {
					return "", err
				}
				reg = opened
			}
```

with:

```go
			if reg == nil {
				opened, err := openHomeRegistry()
				if err != nil {
					return "", err
				}
				reg = opened
			}
```

If `home` is no longer used in `server.go` after this, remove that import (the compiler will say so). `registry` is still used for the `*registry.Registry` variable.

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/api/ -v 2>&1 | tail -40`
Expected: PASS, including every pre-existing API test. Rerun unsandboxed if go-git / temp-dir errors appear.

- [ ] **Step 6: Commit**

```bash
git add internal/api
git commit -m "feat(api): register served dir on issue create when auto-import is enabled"
```

Then run **Commit hygiene**.

---

### Task 7: Docs, OpenAPI, roadmap, full verify

**Files:**
- Modify: `api/openapi.yaml`
- Modify: `README.md`
- Modify: `docs/ROADMAP.md`

- [ ] **Step 1: OpenAPI**

In `api/openapi.yaml`, replace this exact block (it is unique because of the `issue_url` line):

```yaml
        issue_url: { type: string }
        headless: { type: boolean }
        remote: { type: boolean }
    RetryRequest:
```

with:

```yaml
        issue_url: { type: string }
        headless: { type: boolean }
        remote: { type: boolean }
        auto_import:
          type: boolean
          description: >
            Set to false to opt out of auto-import for this request. A request
            can never enable auto-import that $SHUTTLE_HOME/config.yaml leaves
            off. When enabled, the server registers its served directory only
            if that directory's origin matches the issue's repo; it never clones.
    RetryRequest:
```

- [ ] **Step 2: README**

In `README.md`, directly after the `shuttle repos list` code block and the `~/.shuttle/` tree in the "Import repos" section (before `## Run modes`), insert:

````markdown
### Auto-import (opt-in)

By default `run --issue` requires the repo to be imported first. To let the first run import it:

```bash
# One run: clone, scaffold shuttle.yaml, register, then run
shuttle run --issue https://github.com/org/repo/issues/42 --import

# Persistent default: ~/.shuttle/config.yaml
#   auto_import: true
#   auto_import_owners: [org]      # owners allowed to be cloned; "*" allows any
shuttle run --issue https://github.com/org/repo/issues/42
shuttle run --issue https://github.com/org/repo/issues/42 --no-import   # force off for one run
```

- `--import` is an explicit act, like `shuttle import repo`: it bypasses `auto_import_owners`. `--import` and `--no-import` are mutually exclusive, and `--import` requires `--issue`.
- Config-driven import needs both `auto_import: true` and the owner in `auto_import_owners`. A cloned repo's `shuttle.yaml` defines commands Shuttle runs, so only allowlist owners you trust.
- Clone credentials, in order: `GH_TOKEN`, `GITHUB_TOKEN`, `gh auth token`, anonymous. The token is sent only to `github.com` over HTTPS and is never logged or stored in the checkout.
- Clones are atomic: a failed clone leaves nothing behind. If `~/.shuttle/repos/<owner>/<name>` exists but is not a git repo, import fails and does not touch it.
- `shuttle serve` never clones. With `auto_import: true`, a create request for the issue of the served directory's own `origin` registers that directory automatically. The `POST /v1/runs` body may send `"auto_import": false` to opt out, but cannot enable it.
````

In the HTTP API bullet list (the line that begins `- \`issue_url\` fetches the issue body into the run spec`), append this sentence to the end of that bullet: ` If the served directory is not registered yet and \`auto_import: true\` is set in \`~/.shuttle/config.yaml\`, its \`origin\` matching the issue's repo registers it on first create.`

- [ ] **Step 3: ROADMAP**

In `docs/ROADMAP.md`:

1. Delete the whole `### Zero-touch repo discovery` block under `## Next` (from its heading through the `Out of this item:` line).
2. Add this entry at the end of the `## Shipped` list, after `### API / CLI ergonomics`:

```markdown
### Zero-touch repo discovery
`run --issue` can import a repo on first use. CLI: `--import` / `--no-import`, plus a global `$SHUTTLE_HOME/config.yaml` (`auto_import`, `auto_import_owners`); clones are atomic and authenticate with `GH_TOKEN` / `GITHUB_TOKEN` / `gh auth token`. `shuttle serve` registers its own directory when its `origin` matches the issue's repo (no clone); API requests can disable but never enable auto-import. Spec: `docs/superpowers/specs/2026-12-01-zero-touch-repo-discovery-design.md`. Not included: API clone-on-create (needs multi-repo serve), scanning for existing checkouts, non-GitHub hosts, SSH clone URLs.
```

3. In the parked SDLC entry replace `not the active build while zero-touch repo discovery is in progress` with `parked while other items ship`.

- [ ] **Step 4: Full verification**

Run: `gofmt -l internal api cmd` and expect no output.
Run: `go vet ./...` and expect no output.
Run: `go test ./... 2>&1 | tail -30` and `go test -tags=integration -count=1 ./internal/cli/... 2>&1 | tail -30`
Expected: every package `ok`. If go-git / temp-dir or module-cache `operation not permitted` errors appear, rerun the same command unsandboxed; do not mark the task done on sandbox failures.

- [ ] **Step 5: Commit**

```bash
git add api/openapi.yaml README.md docs/ROADMAP.md
git commit -m "docs: document auto-import and mark zero-touch discovery shipped"
```

Then run **Commit hygiene**.

---

## Self-Review

**Spec coverage**

| Spec requirement | Task |
|---|---|
| Global `config.yaml`, defaults, strict keys, path in errors | 1 |
| Case-insensitive owner match; `"*"`; allowlist | 1 (`OwnerPermitted`), 5 (hook) |
| Case-insensitive registry lookup | 2 |
| `runinput` hook, `AutoImportSkippedError`, `ImportError`, `Hint` | 3 |
| Credential order, token only to github.com, names-only errors | 4 (`auth.go`), 5 (`TestAutoImportCloneFailureLeavesNothingAndHidesToken`) |
| Atomic temp-dir clone, rename arbitration, non-git dest preserved, cleanup | 4 |
| Progress writer instead of stdout; `import repo` output unchanged | 4 |
| CLI precedence (`--import` bypass, `--no-import`, config), flags mutually exclusive, `--import` needs `--issue`, malformed config only matters on the config path | 5 |
| API: no clone, register served dir on origin match, request disable-only, mismatch stays not-imported, config read per create, malformed config 500 | 6 |
| `ImportError` → 500 now, 502 later (documented) | 6 |
| README / OpenAPI / ROADMAP | 7 |

**Placeholder scan:** no TBD/TODO; every code step shows the code.

**Type consistency:** `autoImportFlags{Import, NoImport}`, `resolveRunInput(ctx, issueURL, flags, errOut)`, `newAutoImportHook(errOut, flags, getReg)`, `ImportOpts{CloneFn, Progress, Token}`, `ResolveToken(ctx, sources) (string, []string)`, `TokenSource{Name, Get}`, `AutoImportSkippedError{Hint}`, `ImportError{Owner, Name, Tried, Err}`, `registerServedHook(g, override)`, `Registry.Lookup` are used with the same names and signatures in every task that references them.
