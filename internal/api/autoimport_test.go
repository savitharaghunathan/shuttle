package api_test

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

func TestCreateRunMalformedGlobalConfigIgnoredWhenRegistered(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	reg, err := registry.Open(filepath.Join(os.Getenv("SHUTTLE_HOME"), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Repo{Owner: "acme", Name: "widget", URL: "https://github.com/acme/widget", Path: env.dir}); err != nil {
		t.Fatal(err)
	}
	_ = reg.Close()
	writeGlobalConfig(t, "auto_import: [\n")

	resp := env.post("/v1/runs?wait=1", autoImportCreate)
	assertStatus(t, resp, http.StatusCreated, `"issue_ref":"acme/widget#7"`)
}

func TestCreateRunMalformedGlobalConfigIgnoredWhenAutoImportFalse(t *testing.T) {
	env := newParityTestEnv(t, nil, stubIssueFetch)
	initServedRepo(t, env.dir, "https://github.com/acme/widget.git")
	writeGlobalConfig(t, "auto_import: [\n")

	resp := env.post("/v1/runs", `{"template_id":"sdlc","auto_import":false,"issue_url":"https://github.com/acme/widget/issues/7"}`)
	assertStatus(t, resp, http.StatusBadRequest, "not imported")
}
