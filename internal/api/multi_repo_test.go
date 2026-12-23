package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/api"
	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
	"github.com/savitharaghunathan/shuttle/internal/worker/workertest"
)

// newMultiTestRepo builds a loaded RepoEngine with its own store and a fake
// worker, so each repo runs independently.
func newMultiTestRepo(t *testing.T, owner, name string) *api.RepoEngine {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	reg := worker.NewRegistry(nil)
	reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "built"},
	}))
	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:       filepath.Join(dir, ".shuttle"),
		Concurrency:    1,
		DefaultWorker:  "fake",
		DefaultTimeout: 5 * time.Minute,
	}
	eng := pipeline.NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0
	eng.TemplateLoader = func(id string) (*pipeline.Pipeline, error) {
		return &pipeline.Pipeline{ID: id, Stages: []pipeline.Stage{{ID: "build"}}}, nil
	}
	return &api.RepoEngine{Owner: owner, Name: name, Path: dir, Config: cfg, Engine: eng, Store: s}
}

func doMultiReq(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func runCount(t *testing.T, s *store.Store) int {
	t.Helper()
	runs, err := s.ListRuns(store.ListRunsOpts{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(runs)
}

func decodeMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func assertBodyHas(t *testing.T, rec *httptest.ResponseRecorder, status int, want string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status=%d want %d body=%s", rec.Code, status, rec.Body.String())
	}
	if want != "" && !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("body=%s missing %q", rec.Body.String(), want)
	}
}

func TestMultiRepoCreateRoutesToRequestedRepo(t *testing.T) {
	one := newMultiTestRepo(t, "acme", "one")
	two := newMultiTestRepo(t, "acme", "two")
	h := api.NewHandler([]*api.RepoEngine{one, two}, api.Options{})

	rec := doMultiReq(t, h, http.MethodPost, "/v1/runs?wait=1", `{"template_id":"demo","repo":"ACME/Two"}`)
	assertBodyHas(t, rec, http.StatusCreated, `"repo":"acme/two"`)
	if got := runCount(t, two.Store); got != 1 {
		t.Fatalf("acme/two runs=%d want 1", got)
	}
	if got := runCount(t, one.Store); got != 0 {
		t.Fatalf("acme/one runs=%d want 0", got)
	}
}

func TestMultiRepoCreateNeedsRepoWhenSeveralLoaded(t *testing.T) {
	h := api.NewHandler([]*api.RepoEngine{
		newMultiTestRepo(t, "acme", "one"),
		newMultiTestRepo(t, "acme", "two"),
	}, api.Options{})
	rec := doMultiReq(t, h, http.MethodPost, "/v1/runs", `{"template_id":"demo"}`)
	assertBodyHas(t, rec, http.StatusBadRequest, "repo is required when multiple repos are served")
}

func TestMultiRepoCreateUnknownRepoIs404(t *testing.T) {
	h := api.NewHandler([]*api.RepoEngine{newMultiTestRepo(t, "acme", "one")}, api.Options{})
	rec := doMultiReq(t, h, http.MethodPost, "/v1/runs", `{"template_id":"demo","repo":"acme/missing"}`)
	assertBodyHas(t, rec, http.StatusNotFound, "repo not registered: acme/missing")
}

func TestMultiRepoCreateDefaultsToOnlyRepo(t *testing.T) {
	one := newMultiTestRepo(t, "acme", "one")
	h := api.NewHandler([]*api.RepoEngine{one}, api.Options{})
	rec := doMultiReq(t, h, http.MethodPost, "/v1/runs?wait=1", `{"template_id":"demo"}`)
	assertBodyHas(t, rec, http.StatusCreated, `"repo":"acme/one"`)
}

func TestMultiRepoCreateErroredRepoIs503(t *testing.T) {
	one := newMultiTestRepo(t, "acme", "one")
	broken := &api.RepoEngine{Owner: "acme", Name: "broken", Path: "/gone", LoadErr: errors.New("path missing: /gone")}
	h := api.NewHandler([]*api.RepoEngine{one, broken}, api.Options{})
	rec := doMultiReq(t, h, http.MethodPost, "/v1/runs", `{"template_id":"demo","repo":"acme/broken"}`)
	assertBodyHas(t, rec, http.StatusServiceUnavailable, "path missing: /gone")
}

func TestMultiRepoAutoImportTrueIs400(t *testing.T) {
	h := api.NewHandler([]*api.RepoEngine{newMultiTestRepo(t, "acme", "one")}, api.Options{})
	rec := doMultiReq(t, h, http.MethodPost, "/v1/runs", `{"template_id":"demo","auto_import":true}`)
	assertBodyHas(t, rec, http.StatusBadRequest, "auto_import is not supported by shuttle serve")
}

func TestMultiRepoAutoImportFalseIsAccepted(t *testing.T) {
	h := api.NewHandler([]*api.RepoEngine{newMultiTestRepo(t, "acme", "one")}, api.Options{})
	rec := doMultiReq(t, h, http.MethodPost, "/v1/runs?wait=1", `{"template_id":"demo","auto_import":false}`)
	assertBodyHas(t, rec, http.StatusCreated, "")
}

func TestMultiRepoRemoteWithoutAteConfigIs400AtCreate(t *testing.T) {
	one := newMultiTestRepo(t, "acme", "one")
	one.EnableRemote = func(context.Context) error { return nil }
	h := api.NewHandler([]*api.RepoEngine{one}, api.Options{})
	rec := doMultiReq(t, h, http.MethodPost, "/v1/runs", `{"template_id":"demo","remote":true}`)
	assertBodyHas(t, rec, http.StatusBadRequest, "remote mode")
	if got := runCount(t, one.Store); got != 0 {
		t.Fatalf("run row created despite invalid remote config: %d", got)
	}
}

func TestMultiRepoGetRunResolvesAcrossRepos(t *testing.T) {
	one := newMultiTestRepo(t, "acme", "one")
	two := newMultiTestRepo(t, "acme", "two")
	h := api.NewHandler([]*api.RepoEngine{one, two}, api.Options{})
	created := decodeMap(t, doMultiReq(t, h, http.MethodPost, "/v1/runs?wait=1", `{"template_id":"demo","repo":"acme/two"}`))
	id, _ := created["id"].(string)
	rec := doMultiReq(t, h, http.MethodGet, "/v1/runs/"+id[:8], "")
	assertBodyHas(t, rec, http.StatusOK, `"repo":"acme/two"`)
}

func TestMultiRepoShortRunIDIs400(t *testing.T) {
	h := api.NewHandler([]*api.RepoEngine{newMultiTestRepo(t, "acme", "one")}, api.Options{})
	rec := doMultiReq(t, h, http.MethodGet, "/v1/runs/abc", "")
	assertBodyHas(t, rec, http.StatusBadRequest, "too short")
}

func TestMultiRepoAmbiguousRunIDAcrossReposIs409(t *testing.T) {
	one := newMultiTestRepo(t, "acme", "one")
	two := newMultiTestRepo(t, "acme", "two")
	if err := one.Store.CreateRun(store.Run{ID: "abcdef12-1111-4111-8111-000000000000", TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	if err := two.Store.CreateRun(store.Run{ID: "abcdef12-2222-4222-8222-000000000000", TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	h := api.NewHandler([]*api.RepoEngine{one, two}, api.Options{})
	rec := doMultiReq(t, h, http.MethodGet, "/v1/runs/abcdef12", "")
	assertBodyHas(t, rec, http.StatusConflict, "ambiguous")
}

func TestMultiRepoListMergesAndFilters(t *testing.T) {
	one := newMultiTestRepo(t, "acme", "one")
	two := newMultiTestRepo(t, "acme", "two")
	for _, id := range []string{"aaaaaaa1-0000-4000-8000-000000000000", "aaaaaaa2-0000-4000-8000-000000000000"} {
		if err := one.Store.CreateRun(store.Run{ID: id, TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
			t.Fatal(err)
		}
	}
	if err := two.Store.CreateRun(store.Run{ID: "bbbbbbb1-0000-4000-8000-000000000000", TemplateID: "demo", Status: store.RunStatusSucceeded}); err != nil {
		t.Fatal(err)
	}
	h := api.NewHandler([]*api.RepoEngine{one, two}, api.Options{})

	all := doMultiReq(t, h, http.MethodGet, "/v1/runs", "")
	assertBodyHas(t, all, http.StatusOK, "")
	var runs []map[string]any
	if err := json.Unmarshal(all.Body.Bytes(), &runs); err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 {
		t.Fatalf("merged runs=%d want 3", len(runs))
	}

	limited := doMultiReq(t, h, http.MethodGet, "/v1/runs?limit=2", "")
	if err := json.Unmarshal(limited.Body.Bytes(), &runs); err != nil || len(runs) != 2 {
		t.Fatalf("limit=2 gave %d runs err=%v", len(runs), err)
	}

	filtered := doMultiReq(t, h, http.MethodGet, "/v1/runs?repo=acme/two", "")
	if err := json.Unmarshal(filtered.Body.Bytes(), &runs); err != nil || len(runs) != 1 || runs[0]["repo"] != "acme/two" {
		t.Fatalf("repo filter gave %v err=%v", runs, err)
	}

	assertBodyHas(t, doMultiReq(t, h, http.MethodGet, "/v1/runs?repo=acme/missing", ""), http.StatusNotFound, "repo not registered")
}

func TestMultiRepoListRunsErroredRepoFilterIs503(t *testing.T) {
	broken := &api.RepoEngine{Owner: "acme", Name: "broken", LoadErr: errors.New("store open failed")}
	h := api.NewHandler([]*api.RepoEngine{newMultiTestRepo(t, "acme", "one"), broken}, api.Options{})
	assertBodyHas(t, doMultiReq(t, h, http.MethodGet, "/v1/runs?repo=acme/broken", ""), http.StatusServiceUnavailable, "store open failed")
}

func TestMultiRepoListReposReportsStatus(t *testing.T) {
	broken := &api.RepoEngine{Owner: "acme", Name: "broken", Path: "/gone", LoadErr: errors.New("path missing: /gone")}
	h := api.NewHandler([]*api.RepoEngine{newMultiTestRepo(t, "acme", "one"), broken}, api.Options{})
	rec := doMultiReq(t, h, http.MethodGet, "/v1/repos", "")
	assertBodyHas(t, rec, http.StatusOK, `"status":"error"`)
	assertBodyHas(t, rec, http.StatusOK, `"status":"ready"`)
	assertBodyHas(t, rec, http.StatusOK, `"error":"path missing: /gone"`)
}
