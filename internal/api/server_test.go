package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/api"
	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/inputlimit"
	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/queue"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
	"github.com/savitharaghunathan/shuttle/internal/worker/workertest"
)

// blockingWorker blocks in Execute until release is closed (or ctx cancels).
type blockingWorker struct {
	release <-chan struct{}
	started chan struct{}
	once    sync.Once
	result  worker.Result
}

// idempotentPublisher models a PR endpoint that may be called again after a
// worker loses its queue lease after publication but before queue completion.
type idempotentPublisher struct {
	mu        sync.Mutex
	attempts  int
	created   int
	published map[string]bool
}

func (w *idempotentPublisher) Name() string { return "idempotent-publisher" }

func (w *idempotentPublisher) Execute(_ context.Context, req worker.Request) (worker.Result, error) {
	switch req.StageID {
	case "implement":
		for _, args := range [][]string{{"checkout", "-B", req.Branch}, {"config", "user.name", "Shuttle Test"}, {"config", "user.email", "shuttle-test@example.invalid"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = req.WorkDir
			if out, err := cmd.CombinedOutput(); err != nil {
				return worker.Result{Status: worker.StatusFailed}, fmt.Errorf("git %v: %w: %s", args, err, out)
			}
		}
		if err := os.WriteFile(filepath.Join(req.WorkDir, "publication-fixture.txt"), []byte("candidate\n"), 0o644); err != nil {
			return worker.Result{Status: worker.StatusFailed}, err
		}
		for _, args := range [][]string{{"add", "publication-fixture.txt"}, {"commit", "-m", "candidate"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = req.WorkDir
			if out, err := cmd.CombinedOutput(); err != nil {
				return worker.Result{Status: worker.StatusFailed}, fmt.Errorf("git %v: %w: %s", args, err, out)
			}
		}
		return worker.Result{Status: worker.StatusSucceeded, Summary: "candidate committed"}, nil
	case "publish_pr":
		cmd := exec.Command("git", "rev-parse", "HEAD")
		cmd.Dir = req.WorkDir
		shaBytes, err := cmd.Output()
		if err != nil {
			return worker.Result{Status: worker.StatusFailed}, err
		}
		sha := strings.TrimSpace(string(shaBytes))
		w.mu.Lock()
		defer w.mu.Unlock()
		w.attempts++
		if !w.published[sha] {
			w.published[sha] = true
			w.created++
		}
		return worker.Result{Status: worker.StatusSucceeded, Summary: "verified-head: " + sha}, nil
	default:
		return worker.Result{Status: worker.StatusFailed}, fmt.Errorf("unexpected stage %s", req.StageID)
	}
}

func (w *blockingWorker) Name() string { return "fake" }

func (w *blockingWorker) Execute(ctx context.Context, _ worker.Request) (worker.Result, error) {
	w.once.Do(func() { close(w.started) })
	select {
	case <-w.release:
		return w.result, nil
	case <-ctx.Done():
		return worker.Result{Status: worker.StatusFailed}, ctx.Err()
	}
}

// testRepos wraps one engine as the single loaded repo, acme/widget, so the
// issue tests can target it by URL.
func testRepos(eng *pipeline.Engine, dir string) []*api.RepoEngine {
	return []*api.RepoEngine{{
		Owner:  "acme",
		Name:   "widget",
		Path:   dir,
		Config: eng.Cfg,
		Engine: eng,
		Store:  eng.Store,
	}}
}

type recoveryTestEnv struct {
	t       *testing.T
	dir     string
	handler http.Handler
	store   *store.Store
	reg     *worker.Registry
	engine  *pipeline.Engine
}

func newRecoveryTestEnv(t *testing.T, results map[string]worker.Result) *recoveryTestEnv {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("fake", workertest.NewFakeWorker(results))
	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:       filepath.Join(dir, ".shuttle"),
		Concurrency:    1,
		DefaultWorker:  "fake",
		DefaultTimeout: 5 * time.Minute,
	}
	eng := pipeline.NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0
	eng.TemplateLoader = func(id string) (*pipeline.Pipeline, error) {
		return &pipeline.Pipeline{
			ID: id,
			Stages: []pipeline.Stage{
				{ID: "build"},
			},
		}, nil
	}

	return &recoveryTestEnv{
		t:       t,
		dir:     dir,
		handler: api.NewHandler(testRepos(eng, dir), api.Options{PipelineIDs: []string{"demo"}}),
		store:   s,
		reg:     reg,
		engine:  eng,
	}
}

func (e *recoveryTestEnv) post(path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	var reqBody *bytes.Buffer
	if body == "" {
		reqBody = bytes.NewBuffer(nil)
	} else {
		reqBody = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(http.MethodPost, path, reqBody)
	req = req.WithContext(context.Background())
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp := httptest.NewRecorder()
	e.handler.ServeHTTP(resp, req)
	return resp
}

func (e *recoveryTestEnv) get(path string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(context.Background())
	resp := httptest.NewRecorder()
	e.handler.ServeHTTP(resp, req)
	return resp
}

func (e *recoveryTestEnv) createRun(body string) (id, status string) {
	e.t.Helper()
	resp := e.post("/v1/runs?wait=1", body)
	if resp.Code != http.StatusCreated {
		e.t.Fatalf("POST /v1/runs status=%d body=%s", resp.Code, resp.Body.String())
	}
	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil {
		e.t.Fatal(err)
	}
	return created.ID, created.Status
}

func TestCreateRunAndGetStatus(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", dir}, {"-C", dir, "config", "user.name", "Shuttle Test"}, {"-C", dir, "config", "user.email", "shuttle@example.invalid"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", dir, "add", "README.md"}, {"-C", dir, "commit", "-m", "base"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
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
		return &pipeline.Pipeline{
			ID: id,
			Stages: []pipeline.Stage{
				{ID: "build"},
			},
		}, nil
	}

	handler := api.NewHandler(testRepos(eng, dir), api.Options{
		PipelineIDs: []string{"demo"},
	})

	body := bytes.NewBufferString(`{"template_id":"demo","delivery_mode":"branch"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/v1/runs?wait=1", body)
	createReq = createReq.WithContext(context.Background())
	createReq.Header.Set("Content-Type", "application/json")
	createResp := httptest.NewRecorder()
	handler.ServeHTTP(createResp, createReq)
	if createResp.Code != http.StatusCreated {
		t.Fatalf("POST /v1/runs status=%d body=%s", createResp.Code, createResp.Body.String())
	}

	var created struct {
		ID           string `json:"id"`
		Status       string `json:"status"`
		DeliveryMode string `json:"delivery_mode"`
	}
	if err := json.Unmarshal(createResp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" {
		t.Fatal("created run id is empty")
	}
	if created.Status != string(store.RunStatusSucceeded) {
		t.Fatalf("created status=%q want succeeded", created.Status)
	}
	if created.DeliveryMode != "branch" {
		t.Fatalf("created delivery_mode=%q want branch", created.DeliveryMode)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/v1/runs/"+created.ID, nil)
	getResp := httptest.NewRecorder()
	handler.ServeHTTP(getResp, getReq)
	if getResp.Code != http.StatusOK {
		t.Fatalf("GET /v1/runs/{id} status=%d body=%s", getResp.Code, getResp.Body.String())
	}

	var got struct {
		ID           string `json:"id"`
		Status       string `json:"status"`
		DeliveryMode string `json:"delivery_mode"`
		Stages       []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"stages"`
	}
	if err := json.Unmarshal(getResp.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.DeliveryMode != "branch" {
		t.Fatalf("GET delivery_mode=%q want branch", got.DeliveryMode)
	}
	if got.ID != created.ID {
		t.Fatalf("run id=%q want %q", got.ID, created.ID)
	}
	if got.Status != string(store.RunStatusSucceeded) {
		t.Fatalf("run status=%q want succeeded", got.Status)
	}
	if len(got.Stages) != 1 || got.Stages[0].ID != "build" || got.Stages[0].Status != string(store.StageStatusSucceeded) {
		t.Fatalf("stages=%+v want succeeded build stage", got.Stages)
	}
}

func TestGetRunIncludesTimestampsAndCurrentStage(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "built"},
	})
	id, _ := env.createRun(`{"template_id":"demo"}`)

	resp := env.get("/v1/runs/" + id)
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}

	var body map[string]any
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"created_at", "updated_at", "current_stage"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("missing %s in %v", key, body)
		}
	}
	if body["current_stage"] != "build" {
		t.Fatalf("current_stage=%v want build", body["current_stage"])
	}
}

func TestGetRunIncludesPersistedVerificationEvidence(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{"build": {Status: worker.StatusSucceeded, Summary: "built"}})
	id, _ := env.createRun(`{"template_id":"demo"}`)
	exitCode := 0
	if err := env.store.SaveVerificationResult(store.VerificationResult{RunID: id, CheckName: "unit", Phase: "candidate", SHA: "candidate-sha", Command: []string{"go", "test", "./..."}, Outcome: "passed", Classification: "passed", DurationMS: 1200, ExitCode: &exitCode, LogPath: "/run/unit.log"}); err != nil {
		t.Fatal(err)
	}
	if err := env.store.SaveVerificationDiff(store.VerificationDiff{RunID: id, BaseSHA: "base-sha", CandidateSHA: "candidate-sha", Available: true, ChangedPaths: []string{"internal/thing_test.go"}, TestPaths: []string{"internal/thing_test.go"}, ChangedFiles: 1, ChangedLines: 4}); err != nil {
		t.Fatal(err)
	}
	if err := env.store.SaveReviewResult(store.ReviewResult{RunID: id, Cycle: 1, Version: 1, Verdict: "pass", Summary: "review passed", Findings: []byte("[]"), Raw: `{"version":1,"verdict":"pass"}`}); err != nil {
		t.Fatal(err)
	}
	resp := env.get("/v1/runs/" + id)
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	var body struct {
		VerificationResults []store.VerificationResult `json:"verification_results"`
		VerificationDiff    *store.VerificationDiff    `json:"verification_diff"`
		Budget              store.BudgetSnapshot       `json:"budget"`
		WorkerAttempts      []store.WorkerAttempt      `json:"worker_attempts"`
		ReviewResults       []store.ReviewResult       `json:"review_results"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.VerificationResults) != 1 || body.VerificationResults[0].CheckName != "unit" || body.VerificationResults[0].ExitCode == nil || *body.VerificationResults[0].ExitCode != 0 {
		t.Fatalf("verification results=%+v", body.VerificationResults)
	}
	if body.VerificationDiff == nil || !body.VerificationDiff.Available || body.VerificationDiff.ChangedFiles != 1 || len(body.VerificationDiff.TestPaths) != 1 {
		t.Fatalf("verification diff=%+v", body.VerificationDiff)
	}
	if body.Budget.GroupID == "" || body.Budget.Invocations != 1 || len(body.WorkerAttempts) != 1 || body.WorkerAttempts[0].Worker != "fake" {
		t.Fatalf("budget=%+v attempts=%+v", body.Budget, body.WorkerAttempts)
	}
	if len(body.ReviewResults) != 1 || body.ReviewResults[0].Verdict != "pass" {
		t.Fatalf("review results=%+v", body.ReviewResults)
	}
}

func TestListRunsEndpoint(t *testing.T) {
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
		return &pipeline.Pipeline{
			ID: id,
			Stages: []pipeline.Stage{
				{ID: "build"},
			},
		}, nil
	}

	handler := api.NewHandler(testRepos(eng, dir), api.Options{
		PipelineIDs: []string{"demo"},
	})

	// create two runs
	for i := 0; i < 2; i++ {
		body := bytes.NewBufferString(`{"template_id":"demo"}`)
		createReq := httptest.NewRequest(http.MethodPost, "/v1/runs?wait=1", body)
		createReq = createReq.WithContext(context.Background())
		createReq.Header.Set("Content-Type", "application/json")
		createResp := httptest.NewRecorder()
		handler.ServeHTTP(createResp, createReq)
		if createResp.Code != http.StatusCreated {
			t.Fatalf("POST /v1/runs status=%d body=%s", createResp.Code, createResp.Body.String())
		}
	}

	getReq := httptest.NewRequest(http.MethodGet, "/v1/runs?limit=1", nil)
	getResp := httptest.NewRecorder()
	handler.ServeHTTP(getResp, getReq)
	if getResp.Code != http.StatusOK {
		t.Fatalf("GET /v1/runs status=%d body=%s", getResp.Code, getResp.Body.String())
	}

	var list []map[string]any
	if err := json.Unmarshal(getResp.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("list len=%d want 1", len(list))
	}
}

func TestResumeEndpoint(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	reg := worker.NewRegistry(nil)
	// initial worker fails
	reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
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
		return &pipeline.Pipeline{
			ID: id,
			Stages: []pipeline.Stage{
				{ID: "build"},
			},
		}, nil
	}

	handler := api.NewHandler(testRepos(eng, dir), api.Options{
		PipelineIDs: []string{"demo"},
	})

	body := bytes.NewBufferString(`{"template_id":"demo"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/v1/runs?wait=1", body)
	createReq = createReq.WithContext(context.Background())
	createReq.Header.Set("Content-Type", "application/json")
	createResp := httptest.NewRecorder()
	handler.ServeHTTP(createResp, createReq)
	if createResp.Code != http.StatusCreated {
		t.Fatalf("POST /v1/runs status=%d body=%s", createResp.Code, createResp.Body.String())
	}

	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(createResp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Status != string(store.RunStatusFailed) {
		t.Fatalf("created status=%q want failed", created.Status)
	}

	// replace worker with succeeding implementation for resume
	reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "built"},
	}))

	resReq := httptest.NewRequest(http.MethodPost, "/v1/runs/"+created.ID+"/resume?wait=1", nil)
	resResp := httptest.NewRecorder()
	handler.ServeHTTP(resResp, resReq)
	if resResp.Code != http.StatusOK {
		t.Fatalf("POST /v1/runs/{id}/resume status=%d body=%s", resResp.Code, resResp.Body.String())
	}
	var got struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(resResp.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != string(store.RunStatusSucceeded) {
		t.Fatalf("resume status=%q want succeeded", got.Status)
	}
}

func TestRetryEndpointWarnings(t *testing.T) {
	dir := t.TempDir()
	// initialize a git repo with uncommitted change to trigger warnings
	if err := exec.Command("git", "init", dir).Run(); err != nil {
		t.Skipf("git init failed: %v", err)
	}
	// A run records the base commit before starting, so make this fixture a
	// usable repository and leave the follow-up change dirty for the warning.
	basePath := filepath.Join(dir, "base.txt")
	if err := os.WriteFile(basePath, []byte("base"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", dir, "add", "base.txt"}, {"-C", dir, "-c", "user.name=Shuttle Test", "-c", "user.email=shuttle-test@example.invalid", "commit", "-m", "base"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	// create an uncommitted file
	if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(dir, "spec.md")
	if err := os.WriteFile(specPath, []byte("retry me"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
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
		return &pipeline.Pipeline{
			ID: id,
			Stages: []pipeline.Stage{
				{ID: "build"},
			},
		}, nil
	}

	handler := api.NewHandler(testRepos(eng, dir), api.Options{
		PipelineIDs: []string{"demo"},
	})

	body := bytes.NewBufferString(`{"template_id":"demo","spec_path":"` + specPath + `"}`)
	createReq := httptest.NewRequest(http.MethodPost, "/v1/runs?wait=1", body)
	createReq = createReq.WithContext(context.Background())
	createReq.Header.Set("Content-Type", "application/json")
	createResp := httptest.NewRecorder()
	handler.ServeHTTP(createResp, createReq)
	if createResp.Code != http.StatusCreated {
		t.Fatalf("POST /v1/runs status=%d body=%s", createResp.Code, createResp.Body.String())
	}
	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(createResp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Status != string(store.RunStatusFailed) {
		t.Fatalf("created status=%q want failed", created.Status)
	}

	retryReq := httptest.NewRequest(http.MethodPost, "/v1/runs/"+created.ID+"/retry?wait=1", nil)
	retryResp := httptest.NewRecorder()
	handler.ServeHTTP(retryResp, retryReq)
	if retryResp.Code != http.StatusCreated {
		t.Fatalf("POST /v1/runs/{id}/retry status=%d body=%s", retryResp.Code, retryResp.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(retryResp.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if w, ok := got["warnings"].([]any); !ok || len(w) == 0 {
		t.Fatalf("warnings empty or missing: %v", got["warnings"])
	}
}

func TestResumeEndpointNotFound(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
	})
	resp := env.post("/v1/runs/00000000/resume", "")
	if resp.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s want 404", resp.Code, resp.Body.String())
	}
}

func TestResumeEndpointInvalidState(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "ok"},
	})
	id, status := env.createRun(`{"template_id":"demo"}`)
	if status != string(store.RunStatusSucceeded) {
		t.Fatalf("precondition status=%q want succeeded", status)
	}
	resp := env.post("/v1/runs/"+id+"/resume", "")
	if resp.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s want 409", resp.Code, resp.Body.String())
	}
}

func TestResumeEndpointRunIDPrefix(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
	})
	id, status := env.createRun(`{"template_id":"demo"}`)
	if status != string(store.RunStatusFailed) {
		t.Fatalf("precondition status=%q want failed", status)
	}
	env.reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "ok"},
	}))
	prefix := id
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	resp := env.post("/v1/runs/"+prefix+"/resume?wait=1", "")
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	var got struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != id {
		t.Fatalf("id=%q want %q", got.ID, id)
	}
	if got.Status != string(store.RunStatusSucceeded) {
		t.Fatalf("status=%q want succeeded", got.Status)
	}
}

func TestRetryEndpointSuccess(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
	})
	specPath := filepath.Join(env.dir, "spec.md")
	if err := os.WriteFile(specPath, []byte("retry spec"), 0o644); err != nil {
		t.Fatal(err)
	}
	parentID, status := env.createRun(`{"template_id":"demo","spec_path":"` + specPath + `"}`)
	if status != string(store.RunStatusFailed) {
		t.Fatalf("precondition status=%q want failed", status)
	}
	env.reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "ok"},
	}))

	resp := env.post("/v1/runs/"+parentID+"/retry?wait=1", `{"agent":"shell"}`)
	if resp.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	var got struct {
		ID          string   `json:"id"`
		ParentRunID string   `json:"parent_run_id"`
		Status      string   `json:"status"`
		Warnings    []string `json:"warnings"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID == "" || got.ID == parentID {
		t.Fatalf("child id=%q should differ from parent", got.ID)
	}
	if got.ParentRunID != parentID {
		t.Fatalf("parent_run_id=%q want %q", got.ParentRunID, parentID)
	}
	if got.Status != string(store.RunStatusSucceeded) {
		t.Fatalf("status=%q want succeeded", got.Status)
	}
	child, err := env.store.GetRun(got.ID)
	if err != nil {
		t.Fatal(err)
	}
	if child.Agent != "shell" {
		t.Fatalf("agent=%q want shell override", child.Agent)
	}
}

func TestRetryEndpointSucceededRequiresForce(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "ok"},
	})
	specPath := filepath.Join(env.dir, "spec.md")
	if err := os.WriteFile(specPath, []byte("spec"), 0o644); err != nil {
		t.Fatal(err)
	}
	parentID, status := env.createRun(`{"template_id":"demo","spec_path":"` + specPath + `"}`)
	if status != string(store.RunStatusSucceeded) {
		t.Fatalf("precondition status=%q want succeeded", status)
	}

	resp := env.post("/v1/runs/"+parentID+"/retry", "")
	if resp.Code != http.StatusConflict {
		t.Fatalf("retry without force status=%d body=%s want 409", resp.Code, resp.Body.String())
	}

	forced := env.post("/v1/runs/"+parentID+"/retry?wait=1", `{"force":true}`)
	if forced.Code != http.StatusCreated {
		t.Fatalf("forced retry status=%d body=%s", forced.Code, forced.Body.String())
	}
	var got struct {
		ID          string `json:"id"`
		ParentRunID string `json:"parent_run_id"`
	}
	if err := json.Unmarshal(forced.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID == parentID {
		t.Fatal("forced retry must create a new run id")
	}
	if got.ParentRunID != parentID {
		t.Fatalf("parent_run_id=%q want %q", got.ParentRunID, parentID)
	}
}

func TestRetryEndpointNotFound(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
	})
	resp := env.post("/v1/runs/00000000/retry", "")
	if resp.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s want 404", resp.Code, resp.Body.String())
	}
}

func TestRetryEndpointMissingSpec(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
	})
	parentID, status := env.createRun(`{"template_id":"demo"}`)
	if status != string(store.RunStatusFailed) {
		t.Fatalf("precondition status=%q want failed", status)
	}
	run, err := env.store.GetRun(parentID)
	if err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(run.RunDir, "inputs", "spec.md")
	if _, err := os.Stat(specPath); !os.IsNotExist(err) {
		t.Fatalf("spec should be missing at %s", specPath)
	}

	resp := env.post("/v1/runs/"+parentID+"/retry", "")
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s want 400", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "no spec") {
		t.Fatalf("body=%q want no spec error", resp.Body.String())
	}
}

func TestRecoveryEndpointAmbiguousPrefix(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
	})
	for _, id := range []string{
		"a1b2c3d4-1111-4111-8111-000000000000",
		"a1b2c3d4-2222-4222-8222-000000000000",
	} {
		if err := env.store.CreateRun(store.Run{
			ID: id, TemplateID: "demo", Status: store.RunStatusFailed,
			CWD: env.dir, RunDir: filepath.Join(env.dir, id),
		}); err != nil {
			t.Fatal(err)
		}
	}
	resp := env.post("/v1/runs/a1b2c3d4/resume", "")
	if resp.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s want 409 ambiguous prefix", resp.Code, resp.Body.String())
	}
}

func newParityTestEnv(t *testing.T, fetch func(context.Context, string, string, int) (string, error)) *recoveryTestEnv {
	t.Helper()
	t.Setenv("SHUTTLE_HOME", t.TempDir())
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
		if id == "unknown" {
			return nil, errors.New("template unknown not found")
		}
		return &pipeline.Pipeline{ID: id, Stages: []pipeline.Stage{{ID: "build"}}}, nil
	}
	return &recoveryTestEnv{
		t:     t,
		dir:   dir,
		store: s,
		reg:   reg,
		handler: api.NewHandler(testRepos(eng, dir), api.Options{
			PipelineIDs: []string{"demo"},
			FetchSpec:   fetch,
		}),
	}
}

func writeSpecFile(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "spec.md")
	if err := os.WriteFile(path, []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func decodeRun(t *testing.T, resp *httptest.ResponseRecorder) (id, templateID, cwd, runDir string) {
	t.Helper()
	var run struct {
		ID         string `json:"id"`
		TemplateID string `json:"template_id"`
		CWD        string `json:"cwd"`
		RunDir     string `json:"run_dir"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &run); err != nil {
		t.Fatalf("decode run: %v\n%s", err, resp.Body.String())
	}
	return run.ID, run.TemplateID, run.CWD, run.RunDir
}

func assertStatus(t *testing.T, resp *httptest.ResponseRecorder, want int, bodyContains string) {
	t.Helper()
	if resp.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", resp.Code, want, resp.Body.String())
	}
	if bodyContains != "" && !strings.Contains(resp.Body.String(), bodyContains) {
		t.Fatalf("body %s missing %q", resp.Body.String(), bodyContains)
	}
}

func TestCreateRunRequiresSpecOrIssueForSDLC(t *testing.T) {
	env := newParityTestEnv(t, nil)
	assertStatus(t, env.post("/v1/runs", `{"template_id":"sdlc"}`), http.StatusBadRequest, "spec_path or issue_url is required for sdlc")
}

func TestCreateRunRejectsSpecAndIssueTogether(t *testing.T) {
	env := newParityTestEnv(t, nil)
	spec := writeSpecFile(t, env.dir)
	body := `{"template_id":"sdlc","spec_path":"` + spec + `","issue_url":"https://github.com/acme/widget/issues/1"}`
	assertStatus(t, env.post("/v1/runs", body), http.StatusBadRequest, "not both")
}

func TestCreateRunRejectsRelativeSpecPath(t *testing.T) {
	env := newParityTestEnv(t, nil)
	assertStatus(t, env.post("/v1/runs", `{"template_id":"sdlc","spec_path":"specs/x.md"}`), http.StatusBadRequest, "absolute")
}

func TestCreateRunRejectsOversizedJSONBody(t *testing.T) {
	env := newRecoveryTestEnv(t, nil)
	body := strings.NewReader(strings.Repeat(" ", int(inputlimit.MaxAPIRequestBytes+1)))
	req := httptest.NewRequest(http.MethodPost, "/v1/runs", body)
	resp := httptest.NewRecorder()
	env.handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d body=%s, want 413", resp.Code, resp.Body.String())
	}
}

func TestCreateRunRejectsOversizedTrailingRequestBody(t *testing.T) {
	env := newRecoveryTestEnv(t, nil)
	body := `{"template_id":"sdlc"}` + strings.Repeat(" ", int(inputlimit.MaxAPIRequestBytes+1))
	req := httptest.NewRequest(http.MethodPost, "/v1/runs", strings.NewReader(body))
	resp := httptest.NewRecorder()
	env.handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d body=%s, want 413", resp.Code, resp.Body.String())
	}
}

func TestCreateRunHeadlessSwapsSDLC(t *testing.T) {
	env := newParityTestEnv(t, nil)
	spec := writeSpecFile(t, env.dir)
	resp := env.post("/v1/runs?wait=1", `{"template_id":"sdlc","headless":true,"spec_path":"`+spec+`"}`)
	assertStatus(t, resp, http.StatusCreated, "")
	if _, templateID, _, _ := decodeRun(t, resp); templateID != "sdlc-headless" {
		t.Fatalf("template_id = %q, want sdlc-headless", templateID)
	}
}

func TestCreateRunHeadlessAlreadyHeadlessIsNoop(t *testing.T) {
	env := newParityTestEnv(t, nil)
	spec := writeSpecFile(t, env.dir)
	resp := env.post("/v1/runs?wait=1", `{"template_id":"sdlc-headless","headless":true,"spec_path":"`+spec+`"}`)
	assertStatus(t, resp, http.StatusCreated, "")
	if _, templateID, _, _ := decodeRun(t, resp); templateID != "sdlc-headless" {
		t.Fatalf("template_id = %q, want sdlc-headless", templateID)
	}
}

func TestCreateRunHeadlessUnsupportedTemplate(t *testing.T) {
	env := newParityTestEnv(t, nil)
	assertStatus(t, env.post("/v1/runs", `{"template_id":"demo","headless":true}`), http.StatusBadRequest, "headless is not supported for template demo")
}

func TestCreateRunIssueURLFetchesSpecContent(t *testing.T) {
	env := newParityTestEnv(t, func(context.Context, string, string, int) (string, error) { return "# Stub Issue\n\nbody\n", nil })

	resp := env.post("/v1/runs?wait=1", `{"template_id":"sdlc","issue_url":"https://github.com/acme/widget/issues/42"}`)
	assertStatus(t, resp, http.StatusCreated, "")
	_, _, cwd, runDir := decodeRun(t, resp)
	if cwd != env.dir {
		t.Fatalf("cwd = %q, want served dir %q", cwd, env.dir)
	}
	spec, err := os.ReadFile(filepath.Join(runDir, "inputs", "spec.md"))
	if err != nil {
		t.Fatalf("read inputs/spec.md: %v", err)
	}
	if !strings.Contains(string(spec), "Stub Issue") {
		t.Fatalf("inputs/spec.md = %q, want issue body", spec)
	}
}

func TestCreateRunIssueForOtherRepoIs400(t *testing.T) {
	fetched := false
	env := newParityTestEnv(t, func(context.Context, string, string, int) (string, error) {
		fetched = true
		return "", errors.New("must not fetch")
	})
	resp := env.post("/v1/runs", `{"template_id":"sdlc","issue_url":"https://github.com/acme/other/issues/42"}`)
	assertStatus(t, resp, http.StatusBadRequest, "not imported")
	if fetched {
		t.Fatal("issue fetched for a repo this server does not serve")
	}
}

func TestCreateRunIssueMatchesLoadedRepo(t *testing.T) {
	env := newParityTestEnv(t, func(context.Context, string, string, int) (string, error) {
		return "# Loaded repo\n", nil
	})

	resp := env.post("/v1/runs?wait=1", `{"template_id":"sdlc","issue_url":"https://github.com/acme/widget/issues/7"}`)
	assertStatus(t, resp, http.StatusCreated, `"issue_ref":"acme/widget#7"`)

	resp = env.post("/v1/runs", `{"template_id":"sdlc","issue_url":"https://github.com/acme/other/issues/7"}`)
	assertStatus(t, resp, http.StatusBadRequest, "not imported")
}

func TestCreateRunIssueFetchFailureIs502(t *testing.T) {
	env := newParityTestEnv(t, func(context.Context, string, string, int) (string, error) { return "", errors.New("gh: not logged in") })
	resp := env.post("/v1/runs", `{"template_id":"sdlc","issue_url":"https://github.com/acme/widget/issues/42"}`)
	assertStatus(t, resp, http.StatusBadGateway, "fetch issue")
}

func TestCreateRunMalformedIssueURLIs400(t *testing.T) {
	env := newParityTestEnv(t, nil)
	assertStatus(t, env.post("/v1/runs", `{"template_id":"sdlc","issue_url":"not-a-url"}`), http.StatusBadRequest, "unsupported issue url")
}

func TestCreateRunUnknownTemplateIs400(t *testing.T) {
	env := newParityTestEnv(t, nil)
	assertStatus(t, env.post("/v1/runs", `{"template_id":"unknown"}`), http.StatusBadRequest, "not found")
}

func TestCreateRunDemoStillWorksWithoutSpec(t *testing.T) {
	env := newParityTestEnv(t, nil)
	assertStatus(t, env.post("/v1/runs?wait=1", `{"template_id":"demo"}`), http.StatusCreated, "")
}

func TestCreateRunRejectsNonEmptyCWD(t *testing.T) {
	env := newParityTestEnv(t, nil)
	resp := env.post("/v1/runs", `{"template_id":"demo","cwd":"/tmp/other"}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s want 400", resp.Code, resp.Body.String())
	}
	want := "cwd is not supported; runs use the served repository"
	if !strings.Contains(resp.Body.String(), want) {
		t.Fatalf("body=%s want %q", resp.Body.String(), want)
	}
}

func TestCreateRunOmitsCWDUsesServed(t *testing.T) {
	env := newParityTestEnv(t, nil)
	resp := env.post("/v1/runs?wait=1", `{"template_id":"demo"}`)
	if resp.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	var got struct {
		CWD string `json:"cwd"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &got)
	if got.CWD != env.dir {
		t.Fatalf("cwd=%q want served %q", got.CWD, env.dir)
	}
}

func TestRunJSONIncludesOutputsMode(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"plan": {Status: worker.StatusSucceeded, Summary: "planned"},
	}))
	cfg := &config.Config{AllowUnrestricted: true, WorkRoot: filepath.Join(dir, ".shuttle"), Concurrency: 1, DefaultWorker: "fake", DefaultTimeout: 5 * time.Minute}
	eng := pipeline.NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0
	eng.TemplateLoader = func(id string) (*pipeline.Pipeline, error) {
		return &pipeline.Pipeline{ID: id, Stages: []pipeline.Stage{{ID: "plan", Outputs: []string{"summary"}}}}, nil
	}
	handler := api.NewHandler(testRepos(eng, dir), api.Options{})
	env := &recoveryTestEnv{t: t, dir: dir, handler: handler, store: s, reg: reg}

	spec := writeSpecFile(t, dir)
	for template, want := range map[string]string{"sdlc": "strict", "custom": "bridge"} {
		resp := env.post("/v1/runs?wait=1", `{"template_id":"`+template+`","spec_path":"`+spec+`"}`)
		assertStatus(t, resp, http.StatusCreated, `"outputs_mode":"`+want+`"`)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/v1/runs", nil)
	listResp := httptest.NewRecorder()
	handler.ServeHTTP(listResp, listReq)
	for _, want := range []string{`"outputs_mode":"strict"`, `"outputs_mode":"bridge"`} {
		if !strings.Contains(listResp.Body.String(), want) {
			t.Fatalf("list body %s missing %s", listResp.Body.String(), want)
		}
	}
}

func TestGetStageLogMissingLogPath(t *testing.T) {
	env := newRecoveryTestEnv(t, nil)
	runID := "11111111-1111-4111-8111-111111111111"
	runDir := filepath.Join(env.dir, "run")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := env.store.CreateRun(store.Run{
		ID:         runID,
		TemplateID: "demo",
		Status:     store.RunStatusSucceeded,
		CWD:        env.dir,
		RunDir:     runDir,
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.store.CreateStageRuns([]store.StageRun{{
		ID:      runID + ":build",
		RunID:   runID,
		StageID: "build",
		Worker:  "fake",
		Status:  store.StageStatusSucceeded,
		Attempt: 1,
	}}); err != nil {
		t.Fatal(err)
	}

	resp := env.get("/v1/runs/" + runID + "/stages/build/log")
	assertStatus(t, resp, http.StatusNotFound, "log not found")
}

func TestGetStageLogReturnsTextWithTruncatedHeader(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "built"},
	})
	id, _ := env.createRun(`{"template_id":"demo"}`)
	run, err := env.store.GetRun(id)
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(run.RunDir, "logs", "build.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte(strings.Repeat("x", api.MaxLogBytes+10)), 0o644); err != nil {
		t.Fatal(err)
	}

	resp := env.get("/v1/runs/" + id + "/stages/build/log")
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	if got := resp.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Fatalf("Content-Type=%q want text/plain", got)
	}
	if got := resp.Header().Get("X-Shuttle-Log-Truncated"); got != "true" {
		t.Fatalf("X-Shuttle-Log-Truncated=%q want true", got)
	}
	if resp.Body.Len() != api.MaxLogBytes {
		t.Fatalf("body len=%d want %d", resp.Body.Len(), api.MaxLogBytes)
	}
}

func TestGetArtifactsListAndFile(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "built"},
	})
	id, _ := env.createRun(`{"template_id":"demo"}`)
	run, err := env.store.GetRun(id)
	if err != nil {
		t.Fatal(err)
	}
	summaryPath := filepath.Join(run.RunDir, "artifacts", "plan", "summary")
	if err := os.MkdirAll(filepath.Dir(summaryPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(summaryPath, []byte("the plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	listResp := env.get("/v1/runs/" + id + "/artifacts")
	if listResp.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listResp.Code, listResp.Body.String())
	}
	var listed struct {
		Artifacts []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"artifacts"`
	}
	if err := json.Unmarshal(listResp.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range listed.Artifacts {
		if a.Name == "plan/summary" {
			found = true
			if a.Size != int64(len("the plan\n")) {
				t.Fatalf("plan/summary size=%d want %d", a.Size, len("the plan\n"))
			}
		}
	}
	if !found {
		t.Fatalf("list missing plan/summary: %+v", listed.Artifacts)
	}

	fileResp := env.get("/v1/runs/" + id + "/artifacts/plan/summary")
	if fileResp.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", fileResp.Code, fileResp.Body.String())
	}
	if got := fileResp.Header().Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type=%q want application/octet-stream", got)
	}
	if fileResp.Body.String() != "the plan\n" {
		t.Fatalf("body=%q want %q", fileResp.Body.String(), "the plan\n")
	}
}

func TestGetArtifactAmbiguousNameIs400(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "built"},
	})
	id, _ := env.createRun(`{"template_id":"demo"}`)
	run, err := env.store.GetRun(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"plan/summary", "plan/notes"} {
		path := filepath.Join(run.RunDir, "artifacts", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	resp := env.get("/v1/runs/" + id + "/artifacts/plan")
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s want 400", resp.Code, resp.Body.String())
	}
	if !strings.Contains(resp.Body.String(), "ambiguous artifact name") {
		t.Fatalf("body=%s want ambiguous artifact name", resp.Body.String())
	}

	exact := env.get("/v1/runs/" + id + "/artifacts/plan/summary")
	if exact.Code != http.StatusOK {
		t.Fatalf("exact get status=%d body=%s want 200", exact.Code, exact.Body.String())
	}
}

func TestGetArtifactRejectsEscape(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "built"},
	})
	id, _ := env.createRun(`{"template_id":"demo"}`)

	for _, path := range []string{
		"/v1/runs/" + id + "/artifacts/..%2F..%2Fetc/passwd",
		"/v1/runs/" + id + "/artifacts/foo/../../etc/passwd",
	} {
		resp := env.get(path)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status=%d want 400; body=%s", path, resp.Code, resp.Body.String())
		}
	}
}

func TestGetArtifactTruncatesLargeFile(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "built"},
	})
	id, _ := env.createRun(`{"template_id":"demo"}`)
	run, err := env.store.GetRun(id)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(run.RunDir, "artifacts", "plan", "summary")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", api.MaxLogBytes+10)), 0o644); err != nil {
		t.Fatal(err)
	}

	resp := env.get("/v1/runs/" + id + "/artifacts/plan/summary")
	if resp.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
	}
	if got := resp.Header().Get("X-Shuttle-Truncated"); got != "true" {
		t.Fatalf("X-Shuttle-Truncated=%q want true", got)
	}
	if resp.Body.Len() != api.MaxLogBytes {
		t.Fatalf("body len=%d want %d", resp.Body.Len(), api.MaxLogBytes)
	}
}

func TestOpenAPIServed(t *testing.T) {
	env := newRecoveryTestEnv(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/openapi.yaml", nil)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/yaml") {
		t.Fatalf("Content-Type=%q", ct)
	}
	if !strings.Contains(rec.Body.String(), "openapi:") {
		t.Fatalf("body missing openapi doc")
	}
}

func TestSPADoesNotShadowAPI(t *testing.T) {
	env := newRecoveryTestEnv(t, nil)

	apiResp := env.get("/v1/pipelines")
	if apiResp.Code != http.StatusOK {
		t.Fatalf("GET /v1/pipelines status=%d body=%s", apiResp.Code, apiResp.Body.String())
	}
	var pipelines struct {
		Pipelines []struct {
			ID string `json:"id"`
		} `json:"pipelines"`
	}
	if err := json.Unmarshal(apiResp.Body.Bytes(), &pipelines); err != nil {
		t.Fatalf("GET /v1/pipelines not JSON: %v body=%s", err, apiResp.Body.String())
	}
	if len(pipelines.Pipelines) == 0 || pipelines.Pipelines[0].ID != "demo" {
		t.Fatalf("GET /v1/pipelines unexpected payload: %+v", pipelines)
	}

	spaResp := env.get("/runs/fake")
	if spaResp.Code != http.StatusOK {
		t.Fatalf("GET /runs/fake status=%d body=%s", spaResp.Code, spaResp.Body.String())
	}
	body := spaResp.Body.String()
	if !strings.Contains(body, `<div id="root"></div>`) && !strings.Contains(body, "Shuttle") {
		t.Fatalf("GET /runs/fake body missing SPA shell markers: %q", body)
	}
}

func pollRunStatus(t *testing.T, env *recoveryTestEnv, id string, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp := env.get("/v1/runs/" + id)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET /v1/runs/%s status=%d body=%s", id, resp.Code, resp.Body.String())
		}
		var got struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Status == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for run %s status %q", id, want)
}

func TestCreateRunAsyncReturnsBeforeCompletion(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	release := make(chan struct{})
	bw := &blockingWorker{
		release: release,
		started: make(chan struct{}),
		result:  worker.Result{Status: worker.StatusSucceeded, Summary: "done"},
	}
	reg := worker.NewRegistry(nil)
	reg.Register("fake", bw)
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
	handler := api.NewHandler(testRepos(eng, dir), api.Options{PipelineIDs: []string{"demo"}})
	env := &recoveryTestEnv{t: t, dir: dir, handler: handler, store: s, reg: reg}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- env.post("/v1/runs", `{"template_id":"demo"}`)
	}()

	select {
	case <-bw.started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}

	var resp *httptest.ResponseRecorder
	select {
	case resp = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("async create did not return while worker blocked")
	}
	if resp.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s want 201", resp.Code, resp.Body.String())
	}
	var created struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Status != string(store.RunStatusRunning) {
		t.Fatalf("status=%q want running", created.Status)
	}

	close(release)
	pollRunStatus(t, env, created.ID, string(store.RunStatusSucceeded), 3*time.Second)
}

func TestResumeApproveAsyncStatusCodes(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "a ok"},
		"c": {Status: worker.StatusSucceeded, Summary: "c ok"},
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
		return &pipeline.Pipeline{
			ID: id,
			Stages: []pipeline.Stage{
				{ID: "a"},
				{ID: "gate", Worker: "manual", DependsOn: []string{"a"}},
				{ID: "c", DependsOn: []string{"gate"}},
			},
		}, nil
	}
	handler := api.NewHandler(testRepos(eng, dir), api.Options{PipelineIDs: []string{"demo"}})
	env := &recoveryTestEnv{t: t, dir: dir, handler: handler, store: s, reg: reg}

	id, status := env.createRun(`{"template_id":"demo"}`)
	if status != string(store.RunStatusBlocked) {
		t.Fatalf("precondition status=%q want blocked", status)
	}

	reject := env.post("/v1/runs/"+id+"/reject", `{"stage_id":"gate","message":"no"}`)
	if reject.Code != http.StatusOK {
		t.Fatalf("reject status=%d body=%s", reject.Code, reject.Body.String())
	}

	resume := env.post("/v1/runs/"+id+"/resume", "")
	if resume.Code != http.StatusAccepted {
		t.Fatalf("async resume status=%d body=%s want 202", resume.Code, resume.Body.String())
	}
	pollRunStatus(t, env, id, string(store.RunStatusBlocked), 3*time.Second)

	approve := env.post("/v1/runs/"+id+"/approve", `{"stage_id":"gate","message":"ok"}`)
	if approve.Code != http.StatusAccepted {
		t.Fatalf("async approve status=%d body=%s want 202", approve.Code, approve.Body.String())
	}
	pollRunStatus(t, env, id, string(store.RunStatusSucceeded), 3*time.Second)

	// wait preserves prior codes
	id2, status2 := env.createRun(`{"template_id":"demo"}`)
	if status2 != string(store.RunStatusBlocked) {
		t.Fatalf("precondition2 status=%q want blocked", status2)
	}
	approveWait := env.post("/v1/runs/"+id2+"/approve?wait=1", `{"stage_id":"gate","message":"ok"}`)
	if approveWait.Code != http.StatusOK {
		t.Fatalf("wait approve status=%d body=%s want 200", approveWait.Code, approveWait.Body.String())
	}
}

func TestDriveSingleFlightConflict(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	release := make(chan struct{})
	bw := &blockingWorker{
		release: release,
		started: make(chan struct{}),
		result:  worker.Result{Status: worker.StatusSucceeded, Summary: "done"},
	}
	reg := worker.NewRegistry(nil)
	reg.Register("fake", bw)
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
	handler := api.NewHandler(testRepos(eng, dir), api.Options{PipelineIDs: []string{"demo"}})
	env := &recoveryTestEnv{t: t, dir: dir, handler: handler, store: s, reg: reg}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- env.post("/v1/runs", `{"template_id":"demo"}`)
	}()

	select {
	case <-bw.started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}
	var createResp *httptest.ResponseRecorder
	select {
	case createResp = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("async create did not return")
	}
	if createResp.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", createResp.Code, createResp.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createResp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	conflict := env.post("/v1/runs/"+created.ID+"/resume", "")
	if conflict.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s want 409", conflict.Code, conflict.Body.String())
	}
	if !strings.Contains(conflict.Body.String(), "already driving") {
		t.Fatalf("body=%s want already driving", conflict.Body.String())
	}

	close(release)
	pollRunStatus(t, env, created.ID, string(store.RunStatusSucceeded), 3*time.Second)
}

func TestDurableQueuePausesAndDrivesAPICreatedRuns(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{"build": {Status: worker.StatusSucceeded, Summary: "done"}})
	q, err := queue.Open(filepath.Join(env.dir, "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := q.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	env.handler = api.NewHandler(testRepos(env.engine, env.dir), api.Options{PipelineIDs: []string{"demo"}, Queue: q, Context: ctx})

	rec := env.post("/v1/runs", `{"template_id":"demo"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	list := httptest.NewRecorder()
	env.handler.ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/queue", nil))
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"state":"queued"`) {
		t.Fatalf("queue list status=%d body=%s", list.Code, list.Body.String())
	}
	resume := env.post("/v1/queue/resume", "")
	if resume.Code != http.StatusOK {
		t.Fatalf("queue resume status=%d body=%s", resume.Code, resume.Body.String())
	}
	pollRunStatus(t, env, created.ID, string(store.RunStatusSucceeded), 3*time.Second)
	deadline := time.Now().Add(3 * time.Second)
	doneQueue := false
	for time.Now().Before(deadline) {
		entries, err := q.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 1 && entries[0].State == queue.Done {
			doneQueue = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !doneQueue {
		entries, _ := q.List()
		t.Fatalf("queue did not finish: %+v", entries)
	}
	waited := env.post("/v1/runs?wait=1", `{"template_id":"demo"}`)
	if waited.Code != http.StatusCreated || !strings.Contains(waited.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("wait create status=%d body=%s", waited.Code, waited.Body.String())
	}
	drain := env.post("/v1/queue/drain", "")
	if drain.Code != http.StatusOK || !strings.Contains(drain.Body.String(), `"drained":true`) {
		t.Fatalf("drain status=%d body=%s", drain.Code, drain.Body.String())
	}
	cancelled := env.post("/v1/runs", `{"template_id":"demo"}`)
	if cancelled.Code != http.StatusCreated {
		t.Fatalf("queued create status=%d body=%s", cancelled.Code, cancelled.Body.String())
	}
	var pending struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(cancelled.Body.Bytes(), &pending); err != nil {
		t.Fatal(err)
	}
	entries, err := q.List()
	if err != nil {
		t.Fatal(err)
	}
	var queuedID int64
	for _, e := range entries {
		if e.RunID == pending.ID {
			queuedID = e.ID
		}
	}
	if queuedID == 0 {
		t.Fatal("pending run has no queue entry")
	}
	cancelResp := env.post(fmt.Sprintf("/v1/queue/%d/cancel", queuedID), "")
	if cancelResp.Code != http.StatusOK {
		t.Fatalf("queue cancel status=%d body=%s", cancelResp.Code, cancelResp.Body.String())
	}
	run, err := env.store.GetRun(pending.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusCancelled {
		t.Fatalf("run status=%s want cancelled", run.Status)
	}
}

func TestDurableQueueRecoversExpiredRunLease(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{"build": {Status: worker.StatusSucceeded, Summary: "recovered"}})
	pl, err := env.engine.TemplateLoader("demo")
	if err != nil {
		t.Fatal(err)
	}
	runID, err := env.engine.StartRun(context.Background(), pipeline.StartParams{TemplateID: "demo", Pipeline: pl, CWD: env.dir})
	if err != nil {
		t.Fatal(err)
	}
	run, err := env.store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.UpdateRunStatus(runID, store.RunStatusRunning); err != nil {
		t.Fatal(err)
	}
	stages, err := env.store.GetStageRuns(runID)
	if err != nil {
		t.Fatal(err)
	}
	stages[0].Status = store.StageStatusRunning
	if err := env.store.UpdateStage(stages[0]); err != nil {
		t.Fatal(err)
	}
	q, err := queue.Open(filepath.Join(env.dir, "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	entry, _, err := q.Enqueue("acme/widget", runID, run.ReservedBranch, 0)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-time.Minute)
	if _, ok, err := q.Claim("dead-process/1", old, time.Second, 1, 1, 1); err != nil || !ok {
		t.Fatalf("claim stale lease ok=%v err=%v", ok, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	env.handler = api.NewHandler(testRepos(env.engine, env.dir), api.Options{Queue: q, Context: ctx})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		run, err := env.store.GetRun(runID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == store.RunStatusSucceeded {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	run, err = env.store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusSucceeded {
		stages, _ := env.store.GetStageRuns(runID)
		qentry, _ := q.Get(entry.ID)
		t.Fatalf("run status=%s stages=%+v queue=%+v", run.Status, stages, qentry)
	}
	got, err := q.Get(entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != queue.Done {
		t.Fatalf("queue state=%s want done; last error=%s", got.State, got.LastError)
	}
}

func TestDurableQueueRecoveryAfterPRPublicationDoesNotCreateDuplicate(t *testing.T) {
	env := newRecoveryTestEnv(t, nil)
	for _, args := range [][]string{{"init", "-b", "main", env.dir}, {"-C", env.dir, "config", "user.name", "Shuttle Test"}, {"-C", env.dir, "config", "user.email", "shuttle-test@example.invalid"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(env.dir, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", env.dir, "add", "base.txt"}, {"-C", env.dir, "commit", "-m", "base"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	publisher := &idempotentPublisher{published: map[string]bool{}}
	env.reg.Register("fake", publisher)
	env.engine.Cfg.Test.Command = []string{"true"}
	pl := &pipeline.Pipeline{ID: "publication-recovery", Stages: []pipeline.Stage{
		{ID: "implement", Worker: "fake"},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
		{ID: "publish_pr", Worker: "fake", DependsOn: []string{"test"}},
	}}
	env.engine.TemplateLoader = func(string) (*pipeline.Pipeline, error) { return pl, nil }
	runID, err := env.engine.StartRun(context.Background(), pipeline.StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: env.dir, IssueRef: "acme/widget#73", DeliveryMode: "branch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := env.store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	// Model the crash window after an idempotent PR endpoint published and its
	// delivery SHA was committed, but before the queue lease was finished.
	run.DeliveredSHA = run.CandidateSHA
	if run.DeliveredSHA == "" {
		t.Fatal("run has no candidate to publish")
	}
	if err := env.store.UpdateRunCommits(runID, run); err != nil {
		t.Fatal(err)
	}
	stages, err := env.store.GetStageRuns(runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range stages {
		if stage.StageID == "publish_pr" {
			stage.Status = store.StageStatusRunning
			if err := env.store.UpdateStage(stage); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := env.store.UpdateRunStatus(runID, store.RunStatusRunning); err != nil {
		t.Fatal(err)
	}
	q, err := queue.Open(filepath.Join(env.dir, "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	entry, _, err := q.Enqueue("acme/widget", runID, run.ReservedBranch, 0)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-time.Minute)
	if _, ok, err := q.Claim("publisher-crashed", old, time.Second, 1, 1, 1); err != nil || !ok {
		t.Fatalf("stale claim ok=%v err=%v", ok, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	_ = api.NewHandler(testRepos(env.engine, env.dir), api.Options{Queue: q, Context: ctx})
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		got, err := q.Get(entry.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State == queue.Done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	got, err := q.Get(entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != queue.Done {
		t.Fatalf("queue state=%s last error=%s", got.State, got.LastError)
	}
	run, err = env.store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusSucceeded || run.DeliveredSHA != run.CandidateSHA {
		t.Fatalf("recovered run=%+v", run)
	}
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	if publisher.attempts != 2 || publisher.created != 1 {
		t.Fatalf("publisher attempts=%d created=%d; want retry with one idempotent delivery", publisher.attempts, publisher.created)
	}
}

func TestDurableQueuePreservesBlockedApproval(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{"build": {Status: worker.StatusSucceeded, Summary: "built"}, "after": {Status: worker.StatusSucceeded, Summary: "after gate"}})
	env.engine.TemplateLoader = func(id string) (*pipeline.Pipeline, error) {
		return &pipeline.Pipeline{ID: id, Stages: []pipeline.Stage{{ID: "build"}, {ID: "gate", Worker: "manual", DependsOn: []string{"build"}}, {ID: "after", DependsOn: []string{"gate"}}}}, nil
	}
	q, err := queue.Open(filepath.Join(env.dir, "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	env.handler = api.NewHandler(testRepos(env.engine, env.dir), api.Options{Queue: q, Context: ctx})
	created, status := env.createRun(`{"template_id":"demo"}`)
	if status != string(store.RunStatusBlocked) {
		t.Fatalf("create status=%s", status)
	}
	entries, err := q.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].State != queue.Blocked {
		t.Fatalf("blocked queue entries=%+v", entries)
	}
	approved := env.post("/v1/runs/"+created+"/approve", `{"stage_id":"gate"}`)
	if approved.Code != http.StatusAccepted {
		t.Fatalf("approve status=%d body=%s", approved.Code, approved.Body.String())
	}
	pollRunStatus(t, env, created, string(store.RunStatusSucceeded), 3*time.Second)
	entries, err = q.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].State != queue.Done {
		t.Fatalf("completed queue entries=%+v", entries)
	}
}

func TestAttentionAndCandidateDiffRoutes(t *testing.T) {
	env := newRecoveryTestEnv(t, map[string]worker.Result{"build": {Status: worker.StatusSucceeded, Summary: "built"}})
	env.engine.TemplateLoader = func(id string) (*pipeline.Pipeline, error) {
		return &pipeline.Pipeline{ID: id, Stages: []pipeline.Stage{{ID: "build"}, {ID: "gate", Worker: "manual", DependsOn: []string{"build"}}}}, nil
	}
	id, status := env.createRun(`{"template_id":"demo"}`)
	if status != string(store.RunStatusBlocked) {
		t.Fatalf("run status=%s", status)
	}
	attention := env.get("/v1/attention")
	if attention.Code != http.StatusOK || !strings.Contains(attention.Body.String(), "approval required") || !strings.Contains(attention.Body.String(), id) {
		t.Fatalf("attention status=%d body=%s", attention.Code, attention.Body.String())
	}
	diff := env.get("/v1/runs/" + id + "/diff")
	if diff.Code != http.StatusOK || !strings.Contains(diff.Body.String(), `"complete":false`) || !strings.Contains(diff.Body.String(), "Candidate diff unavailable") {
		t.Fatalf("diff status=%d body=%s", diff.Code, diff.Body.String())
	}
}

func TestRetryAsyncReturns201BeforeCompletion(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("fake", workertest.NewFakeWorker(map[string]worker.Result{
		"build": {Status: worker.StatusFailed, Summary: "failed"},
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
	handler := api.NewHandler(testRepos(eng, dir), api.Options{PipelineIDs: []string{"demo"}})
	env := &recoveryTestEnv{t: t, dir: dir, handler: handler, store: s, reg: reg}

	parentID, status := env.createRun(`{"template_id":"demo","spec_path":"` + writeSpecFile(t, dir) + `"}`)
	if status != string(store.RunStatusFailed) {
		t.Fatalf("precondition status=%q want failed", status)
	}

	release := make(chan struct{})
	bw := &blockingWorker{
		release: release,
		started: make(chan struct{}),
		result:  worker.Result{Status: worker.StatusSucceeded, Summary: "retried"},
	}
	reg.Register("fake", bw)

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- env.post("/v1/runs/"+parentID+"/retry", `{}`)
	}()

	select {
	case <-bw.started:
	case <-time.After(2 * time.Second):
		t.Fatal("retry worker did not start")
	}

	var resp *httptest.ResponseRecorder
	select {
	case resp = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("async retry did not return while worker blocked")
	}
	if resp.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s want 201", resp.Code, resp.Body.String())
	}
	var created struct {
		ID          string   `json:"id"`
		ParentRunID string   `json:"parent_run_id"`
		Status      string   `json:"status"`
		Warnings    []string `json:"warnings"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.ID == parentID {
		t.Fatalf("id=%q want new run id", created.ID)
	}
	if created.ParentRunID != parentID {
		t.Fatalf("parent_run_id=%q want %q", created.ParentRunID, parentID)
	}
	if created.Status != string(store.RunStatusRunning) {
		t.Fatalf("status=%q want running", created.Status)
	}
	if created.Warnings == nil {
		t.Fatal("warnings missing (want [])")
	}

	close(release)
	pollRunStatus(t, env, created.ID, string(store.RunStatusSucceeded), 3*time.Second)
}
