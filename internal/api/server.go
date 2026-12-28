package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	shuttleapi "github.com/savitharaghunathan/shuttle/api"
	"github.com/savitharaghunathan/shuttle/internal/inputlimit"
	"github.com/savitharaghunathan/shuttle/internal/issue"
	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/queue"
	"github.com/savitharaghunathan/shuttle/internal/runinput"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/ui"
)

type Options struct {
	PipelineIDs []string
	Queue       *queue.Store
	QueueLimits queue.Limits
	Context     context.Context
	// FetchSpec overrides the gh issue fetch. Leave nil in production.
	FetchSpec func(ctx context.Context, owner, name string, number int) (string, error)
}

type Server struct {
	repos       *repoSet
	pipelineIDs []string
	fetchSpec   func(ctx context.Context, owner, name string, number int) (string, error)
	driveMu     sync.Mutex
	driving     map[string]struct{}
	queue       *queueManager
}

// NewHandler serves every repo in repos. Errored repos stay in the set so
// they can be reported, and creates for them return 503.
func NewHandler(repos []*RepoEngine, opts Options) http.Handler {
	s := &Server{
		repos:       newRepoSet(repos),
		pipelineIDs: append([]string(nil), opts.PipelineIDs...),
		fetchSpec:   opts.FetchSpec,
	}
	if opts.Queue != nil {
		queueCtx := opts.Context
		if queueCtx == nil {
			queueCtx = context.Background()
		}
		limits := opts.QueueLimits
		if limits.Global == 0 {
			limits = queue.DefaultLimits()
		}
		s.queue = newQueueManager(queueCtx, opts.Queue, s.repos, limits)
	}

	r := chi.NewRouter()
	// Note: register the list route before the parameterized {id} route.
	r.Get("/v1/repos", s.listRepos)
	r.Get("/v1/queue", s.listQueue)
	r.Post("/v1/queue/pause", s.pauseQueue)
	r.Post("/v1/queue/resume", s.resumeQueue)
	r.Post("/v1/queue/drain", s.drainQueue)
	r.Post("/v1/queue/{id}/cancel", s.cancelQueueEntry)
	r.Post("/v1/queue/{id}/dependencies", s.addQueueDependency)
	r.Get("/v1/runs", s.listRuns)
	r.Get("/v1/attention", s.listAttention)
	r.Post("/v1/runs", s.createRun)
	r.Get("/v1/runs/{id}", s.getRun)
	r.Get("/v1/runs/{id}/diff", s.getRunDiff)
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

type createRunRequest struct {
	TemplateID   string `json:"template_id"`
	Repo         string `json:"repo,omitempty"`
	SpecPath     string `json:"spec_path,omitempty"`
	CWD          string `json:"cwd,omitempty"`
	Agent        string `json:"agent,omitempty"`
	Model        string `json:"model,omitempty"`
	IssueURL     string `json:"issue_url,omitempty"`
	Headless     bool   `json:"headless,omitempty"`
	Remote       bool   `json:"remote,omitempty"`
	DeliveryMode string `json:"delivery_mode,omitempty"`
	// AutoImport: true is rejected, because the API never clones or registers
	// repos. false is accepted and has no effect.
	AutoImport *bool `json:"auto_import,omitempty"`
}

type decisionRequest struct {
	StageID string `json:"stage_id"`
	Message string `json:"message,omitempty"`
}

type runResponse struct {
	ID                  string                     `json:"id"`
	Repo                string                     `json:"repo"`
	TemplateID          string                     `json:"template_id"`
	Status              string                     `json:"status"`
	CWD                 string                     `json:"cwd"`
	RunDir              string                     `json:"run_dir"`
	Agent               string                     `json:"agent,omitempty"`
	Model               string                     `json:"model,omitempty"`
	IssueRef            string                     `json:"issue_ref,omitempty"`
	ParentRunID         string                     `json:"parent_run_id,omitempty"`
	Remote              bool                       `json:"remote,omitempty"`
	CreatedAt           string                     `json:"created_at"`
	UpdatedAt           string                     `json:"updated_at"`
	CurrentStage        string                     `json:"current_stage"`
	OutputsMode         string                     `json:"outputs_mode,omitempty"`
	DeliveryMode        string                     `json:"delivery_mode"`
	BaseSHA             string                     `json:"base_sha,omitempty"`
	CandidateSHA        string                     `json:"candidate_sha,omitempty"`
	CheckedSHA          string                     `json:"checked_sha,omitempty"`
	ApprovedSHA         string                     `json:"approved_sha,omitempty"`
	DeliveredSHA        string                     `json:"delivered_sha,omitempty"`
	VerificationResults []store.VerificationResult `json:"verification_results,omitempty"`
	VerificationDiff    *store.VerificationDiff    `json:"verification_diff,omitempty"`
	ReviewResults       []store.ReviewResult       `json:"review_results,omitempty"`
	Budget              store.BudgetSnapshot       `json:"budget"`
	WorkerAttempts      []store.WorkerAttempt      `json:"worker_attempts"`
	Warnings            []string                   `json:"warnings,omitempty"`
	Stages              []stageResponse            `json:"stages"`
}

type stageResponse struct {
	ID             string  `json:"id"`
	Worker         string  `json:"worker"`
	Status         string  `json:"status"`
	Attempt        int     `json:"attempt"`
	Retries        int     `json:"retries"`
	Summary        *string `json:"summary,omitempty"`
	LogPath        *string `json:"log_path,omitempty"`
	ApprovalWaitMS int64   `json:"approval_wait_ms"`
}

type retryRequest struct {
	Agent string `json:"agent,omitempty"`
	Model string `json:"model,omitempty"`
	Force bool   `json:"force,omitempty"`
}

// repoNotRegisteredError is returned when a request names a repo that is not
// in the registry the server loaded.
type repoNotRegisteredError struct{ ID string }

func (e *repoNotRegisteredError) Error() string { return "repo not registered: " + e.ID }

// repoUnavailableError is returned when a repo is registered but failed to
// load at startup.
type repoUnavailableError struct {
	ID  string
	Err error
}

func (e *repoUnavailableError) Error() string {
	return fmt.Sprintf("repo %s is unavailable: %v", e.ID, e.Err)
}

func (e *repoUnavailableError) Unwrap() error { return e.Err }

// runRepo resolves a run id to its owning repo. On failure it writes the error
// response and returns false.
func (s *Server) runRepo(w http.ResponseWriter, raw string) (*RepoEngine, string, bool) {
	repo, id, err := s.repos.resolveRun(raw)
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return nil, "", false
	}
	return repo, id, true
}

func (s *Server) createRun(w http.ResponseWriter, r *http.Request) {
	var req createRunRequest
	if status, err := decodeJSONRequest(w, r, &req, false); err != nil {
		writeError(w, status, err)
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
		writeError(w, http.StatusServiceUnavailable, &repoUnavailableError{ID: repo.ID(), Err: repo.LoadErr})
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
			return issueRepoPath(req.Repo, repo, owner, name)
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
		TemplateID:   templateID,
		Pipeline:     pl,
		CWD:          in.CWD,
		SpecPath:     req.SpecPath,
		SpecContent:  in.SpecContent,
		Agent:        req.Agent,
		Model:        req.Model,
		IssueRef:     in.IssueRef,
		Remote:       req.Remote,
		DeliveryMode: req.DeliveryMode,
	})
	if err != nil {
		writeError(w, httpStatusForError(err), err)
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

// targetRepo chooses the repo a create request runs against. An explicit repo
// field wins; otherwise the issue URL names it; otherwise the only loaded repo
// is used.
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
		owner, name, _, err := issue.ParseIssueURL(req.IssueURL)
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
// issue whose repo differs from an explicit repo field, and returns the target
// repo's path when the issue names it.
func issueRepoPath(explicit string, target *RepoEngine, owner, name string) (string, error) {
	if explicit != "" && !strings.EqualFold(explicit, target.ID()) {
		return "", fmt.Errorf("issue repo %s/%s does not match repo %s", owner, name, explicit)
	}
	if !strings.EqualFold(owner+"/"+name, target.ID()) {
		return "", &runinput.RepoNotImportedError{Owner: owner, Name: name}
	}
	return target.Path, nil
}

func inputErrorStatus(err error) int {
	var notRegistered *repoNotRegisteredError
	if errors.As(err, &notRegistered) {
		return http.StatusNotFound
	}
	var unavailable *repoUnavailableError
	if errors.As(err, &unavailable) {
		return http.StatusServiceUnavailable
	}
	var fetchErr *runinput.FetchError
	if errors.As(err, &fetchErr) {
		return http.StatusBadGateway
	}
	var importErr *runinput.ImportError
	if errors.As(err, &importErr) {
		// Only local registration can fail here; the API never clones.
		return http.StatusInternalServerError
	}
	return http.StatusBadRequest
}

func (s *Server) listRepos(w http.ResponseWriter, _ *http.Request) {
	type repoStatus struct {
		Repo   string `json:"repo"`
		Path   string `json:"path"`
		Status string `json:"status"`
		Error  string `json:"error,omitempty"`
	}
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

func (s *Server) getRun(w http.ResponseWriter, r *http.Request) {
	repo, id, ok := s.runRepo(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	s.writeRun(w, http.StatusOK, repo, id)
}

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

func (s *Server) resumeRun(w http.ResponseWriter, r *http.Request) {
	repo, id, ok := s.runRepo(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if err := s.ensureRemoteRun(r.Context(), repo, id); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if s.isDriving(id) {
		writeError(w, http.StatusConflict, ErrRunDriving)
		return
	}
	if err := s.ensureRemoteRun(r.Context(), repo, id); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := repo.Engine.ResumePrepare(r.Context(), id); err != nil {
		writeError(w, recoveryHTTPStatus(err), err)
		return
	}
	wait := parseWait(r.URL.Query())
	if err := s.scheduleDrive(r.Context(), repo.Engine, id, wait); err != nil {
		if errors.Is(err, ErrRunDriving) {
			writeError(w, http.StatusConflict, err)
			return
		}
		if wait {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
	}
	status := http.StatusAccepted
	if wait {
		status = http.StatusOK
	}
	s.writeRun(w, status, repo, id)
}

func (s *Server) retryRun(w http.ResponseWriter, r *http.Request) {
	repo, id, ok := s.runRepo(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if err := s.ensureRemoteRun(r.Context(), repo, id); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	var req retryRequest
	if r.Body != nil {
		if status, err := decodeJSONRequest(w, r, &req, true); err != nil {
			writeError(w, status, err)
			return
		}
	}
	res, err := repo.Engine.RetryPrepare(r.Context(), id, pipeline.RetryParams{Agent: req.Agent, Model: req.Model, Force: req.Force})
	if err != nil {
		writeError(w, recoveryHTTPStatus(err), err)
		return
	}
	wait := parseWait(r.URL.Query())
	if err := s.scheduleDrive(r.Context(), repo.Engine, res.RunID, wait); err != nil {
		if errors.Is(err, ErrRunDriving) {
			writeError(w, http.StatusConflict, err)
			return
		}
		if wait {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
	}
	run, _ := repo.Store.GetRun(res.RunID)
	warnings := res.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":            res.RunID,
		"parent_run_id": run.ParentRunID,
		"status":        string(run.Status),
		"warnings":      warnings,
	})
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	repo, runID, ok := s.runRepo(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if err := repo.Engine.Cancel(runID); err != nil {
		writeError(w, httpStatusForError(err), err)
		return
	}
	s.writeRun(w, http.StatusOK, repo, runID)
}

func (s *Server) approveRun(w http.ResponseWriter, r *http.Request) {
	s.decideRun(w, r, true)
}

func (s *Server) rejectRun(w http.ResponseWriter, r *http.Request) {
	s.decideRun(w, r, false)
}

func (s *Server) decideRun(w http.ResponseWriter, r *http.Request, approve bool) {
	var req decisionRequest
	if status, err := decodeJSONRequest(w, r, &req, false); err != nil {
		writeError(w, status, err)
		return
	}
	if req.StageID == "" {
		writeError(w, http.StatusBadRequest, errors.New("stage_id is required"))
		return
	}

	repo, runID, ok := s.runRepo(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if err := s.ensureRemoteRun(r.Context(), repo, runID); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	var err error
	if approve {
		if s.isDriving(runID) {
			writeError(w, http.StatusConflict, ErrRunDriving)
			return
		}
		if req.Message == "" {
			req.Message = "approved"
		}
		err = repo.Engine.Approve(runID, req.StageID, req.Message)
	} else {
		if req.Message == "" {
			req.Message = "rejected"
		}
		err = repo.Engine.Reject(runID, req.StageID, req.Message)
	}
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return
	}
	if approve {
		wait := parseWait(r.URL.Query())
		if err := s.scheduleDrive(r.Context(), repo.Engine, runID, wait); err != nil {
			if errors.Is(err, ErrRunDriving) {
				writeError(w, http.StatusConflict, err)
				return
			}
			if wait {
				writeError(w, http.StatusInternalServerError, err)
				return
			}
		}
		status := http.StatusAccepted
		if wait {
			status = http.StatusOK
		}
		s.writeRun(w, status, repo, runID)
		return
	}
	s.writeRun(w, http.StatusOK, repo, runID)
}

func decodeJSONRequest(w http.ResponseWriter, r *http.Request, target any, allowEmpty bool) (int, error) {
	r.Body = http.MaxBytesReader(w, r.Body, inputlimit.MaxAPIRequestBytes)
	decoder := json.NewDecoder(r.Body)
	err := decoder.Decode(target)
	if allowEmpty && errors.Is(err, io.EOF) {
		return 0, nil
	}
	if err != nil {
		return requestDecodeError(err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			err = errors.New("request body contains multiple JSON values")
		}
		return requestDecodeError(err)
	}
	return 0, nil
}

func requestDecodeError(err error) (int, error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d bytes", inputlimit.MaxAPIRequestBytes)
	}
	return http.StatusBadRequest, fmt.Errorf("decode request: %w", err)
}

func (s *Server) listPipelines(w http.ResponseWriter, r *http.Request) {
	type pipelineResponse struct {
		ID string `json:"id"`
	}
	resp := struct {
		Pipelines []pipelineResponse `json:"pipelines"`
	}{Pipelines: make([]pipelineResponse, 0, len(s.pipelineIDs))}
	for _, id := range s.pipelineIDs {
		resp.Pipelines = append(resp.Pipelines, pipelineResponse{ID: id})
	}
	writeJSON(w, http.StatusOK, resp)
}

func parseSinceAPI(since string) (time.Time, error) {
	since = strings.TrimSpace(since)
	if since == "" {
		return time.Time{}, nil
	}
	if len(since) > 1 && since[len(since)-1] == 'd' {
		var days int
		if _, err := fmt.Sscanf(since, "%dd", &days); err == nil {
			return time.Now().Add(-time.Duration(days) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(since); err == nil {
		return time.Now().Add(-d), nil
	}
	if t, err := time.Parse("2006-01-02", since); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("invalid since %q", since)
}

// listOptsFromQuery reads the run filters shared by every store. The parent
// filter is resolved per repo in listRuns.
func listOptsFromQuery(q map[string][]string) store.ListRunsOpts {
	get := func(key string) string {
		if v := q[key]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	opts := store.ListRunsOpts{
		Agent:    get("agent"),
		Template: get("template"),
		IssueRef: get("issue"),
	}
	if m := get("model"); m == "unset" {
		opts.ModelUnset = true
	} else if m != "" {
		opts.Model = m
	}
	if st := get("status"); st != "" {
		for _, part := range strings.Split(st, ",") {
			if p := strings.TrimSpace(part); p != "" {
				opts.Statuses = append(opts.Statuses, store.RunStatus(p))
			}
		}
	}
	if l := get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil {
			opts.Limit = n
		}
	}
	if since := get("since"); since != "" {
		if t, err := parseSinceAPI(since); err == nil {
			opts.Since = t
		}
	}
	return opts
}

// listTargets returns the repos a list request reads. An empty filter means
// every ready repo; errored repos are left out rather than failing the list.
func (s *Server) listTargets(filter string) ([]*RepoEngine, error) {
	if filter == "" {
		out := make([]*RepoEngine, 0)
		for _, repo := range s.repos.all() {
			if repo.LoadErr == nil && repo.Store != nil {
				out = append(out, repo)
			}
		}
		return out, nil
	}
	owner, name, ok := splitRepoID(filter)
	if !ok {
		return nil, fmt.Errorf("repo must be owner/name, got %q", filter)
	}
	repo, found := s.repos.get(owner, name)
	if !found {
		return nil, &repoNotRegisteredError{ID: filter}
	}
	if repo.LoadErr != nil {
		return nil, &repoUnavailableError{ID: repo.ID(), Err: repo.LoadErr}
	}
	return []*RepoEngine{repo}, nil
}

// taggedRun is one run with the repo that owns it.
type taggedRun struct {
	Repo *RepoEngine
	Run  store.Run
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	opts := listOptsFromQuery(q)
	targets, err := s.listTargets(q.Get("repo"))
	if err != nil {
		writeError(w, inputErrorStatus(err), err)
		return
	}
	var merged []taggedRun
	for _, repo := range targets {
		local := opts
		if p := q.Get("parent"); p != "" {
			if parentRepo, pid, err := s.repos.resolveRun(p); err == nil {
				if parentRepo != repo {
					continue // children of a run in another repo are not in this store
				}
				local.ParentID = pid
			}
		}
		runs, err := repo.Store.ListRuns(local)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		for _, run := range runs {
			merged = append(merged, taggedRun{Repo: repo, Run: run})
		}
	}
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].Run.CreatedAt.After(merged[j].Run.CreatedAt)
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

func (s *Server) runsToJSON(items []taggedRun) []any {
	type runJSON struct {
		ID           string `json:"id"`
		Repo         string `json:"repo"`
		ParentRunID  string `json:"parent_run_id,omitempty"`
		Status       string `json:"status"`
		Agent        string `json:"agent"`
		Model        string `json:"model"`
		TemplateID   string `json:"template_id"`
		IssueRef     string `json:"issue_ref,omitempty"`
		Remote       bool   `json:"remote,omitempty"`
		CreatedAt    string `json:"created_at"`
		UpdatedAt    string `json:"updated_at"`
		WallDuration int64  `json:"wall_duration"`
		CurrentStage string `json:"current_stage"`
		OutputsMode  string `json:"outputs_mode,omitempty"`
	}
	cache := map[string]*pipeline.Pipeline{}
	out := make([]any, 0, len(items))
	for _, item := range items {
		run := item.Run
		eng := item.Repo.Engine
		cs := "unknown"
		cacheKey := item.Repo.Key() + "\x00" + run.TemplateID
		pl, ok := cache[cacheKey]
		if !ok {
			loaded, err := eng.TemplateLoader(run.TemplateID)
			if err == nil {
				pl = loaded
			}
			cache[cacheKey] = pl
		}
		if pl != nil {
			if stages, err := item.Repo.Store.GetStageRuns(run.ID); err == nil {
				cs = pipeline.CurrentStage(pl, stages)
			}
		}
		out = append(out, runJSON{
			ID:          run.ID,
			Repo:        item.Repo.ID(),
			ParentRunID: run.ParentRunID,
			Status:      string(run.Status),
			Agent:       run.Agent,
			Model:       run.Model,
			TemplateID:  run.TemplateID,
			IssueRef:    run.IssueRef,
			Remote:      run.Remote,
			CreatedAt:   run.CreatedAt.UTC().Format(time.RFC3339),
			UpdatedAt:   run.UpdatedAt.UTC().Format(time.RFC3339),
			WallDuration: int64(func() int64 {
				d := run.UpdatedAt.Sub(run.CreatedAt)
				if run.Status != store.RunStatusSucceeded && run.Status != store.RunStatusFailed && run.Status != store.RunStatusCancelled {
					d = time.Since(run.CreatedAt)
				}
				return int64(d.Seconds())
			}()),
			CurrentStage: cs,
			OutputsMode:  pipeline.OutputsMode(run.TemplateID, pl),
		})
	}
	return out
}

func (s *Server) writeRun(w http.ResponseWriter, status int, repo *RepoEngine, runID string) {
	run, err := repo.Store.GetRun(runID)
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return
	}
	stages, err := repo.Store.GetStageRuns(runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	verificationResults, err := repo.Store.ListVerificationResults(runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var verificationDiff *store.VerificationDiff
	if diff, diffErr := repo.Store.GetVerificationDiff(runID); diffErr == nil {
		verificationDiff = &diff
	} else if !errors.Is(diffErr, store.ErrVerificationDiffNotFound) {
		writeError(w, http.StatusInternalServerError, diffErr)
		return
	}
	budget, err := repo.Store.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	workerAttempts, err := repo.Store.ListWorkerAttempts(runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	reviewResults, err := repo.Store.ListReviewResults(runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var pl *pipeline.Pipeline
	outputsMode := ""
	if repo.Engine.TemplateLoader != nil {
		if loaded, err := repo.Engine.TemplateLoader(run.TemplateID); err == nil {
			pl = loaded
			outputsMode = pipeline.OutputsMode(run.TemplateID, pl)
		}
	}

	resp := runResponse{
		ID:                  run.ID,
		Repo:                repo.ID(),
		TemplateID:          run.TemplateID,
		Status:              string(run.Status),
		CWD:                 run.CWD,
		RunDir:              run.RunDir,
		Agent:               run.Agent,
		Model:               run.Model,
		IssueRef:            run.IssueRef,
		ParentRunID:         run.ParentRunID,
		Remote:              run.Remote,
		CreatedAt:           run.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:           run.UpdatedAt.UTC().Format(time.RFC3339),
		CurrentStage:        pipeline.CurrentStage(pl, stages),
		OutputsMode:         outputsMode,
		DeliveryMode:        run.DeliveryMode,
		BaseSHA:             run.BaseSHA,
		CandidateSHA:        run.CandidateSHA,
		CheckedSHA:          run.CheckedSHA,
		ApprovedSHA:         run.ApprovedSHA,
		DeliveredSHA:        run.DeliveredSHA,
		VerificationResults: verificationResults,
		VerificationDiff:    verificationDiff,
		ReviewResults:       reviewResults,
		Budget:              budget,
		WorkerAttempts:      workerAttempts,
		Warnings:            repo.Engine.StartWarnings(runID),
		Stages:              make([]stageResponse, 0, len(stages)),
	}
	for _, stage := range stages {
		resp.Stages = append(resp.Stages, stageResponse{
			ID:             stage.StageID,
			Worker:         stage.Worker,
			Status:         string(stage.Status),
			Attempt:        stage.Attempt,
			Retries:        stage.Retries,
			Summary:        stage.Summary,
			LogPath:        stage.LogPath,
			ApprovalWaitMS: stage.ApprovalWaitMS,
		})
	}
	writeJSON(w, status, resp)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// httpStatusForError maps run-id resolution and lookup errors. Ambiguous
// prefixes are 409; short prefixes and other input problems are 400.
func httpStatusForError(err error) int {
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, store.ErrRunIDNotFound):
		return http.StatusNotFound
	case errors.Is(err, store.ErrRunIDAmbiguous):
		return http.StatusConflict
	}
	var reservationConflict *store.BranchReservationConflictError
	if errors.As(err, &reservationConflict) {
		return http.StatusConflict
	}
	return http.StatusBadRequest
}

// recoveryHTTPStatus maps engine recovery errors to HTTP codes (409 for state/drift/worker).
func recoveryHTTPStatus(err error) int {
	msg := err.Error()
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound
	case strings.Contains(msg, "no spec"):
		return http.StatusBadRequest
	case strings.Contains(msg, "cannot resume"),
		strings.Contains(msg, "cannot retry"),
		strings.Contains(msg, "use --force"),
		strings.Contains(msg, "no longer matches"),
		strings.Contains(msg, "no longer configured"),
		strings.Contains(msg, "not configured"),
		strings.Contains(msg, "no stage to resume"):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}
