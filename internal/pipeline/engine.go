package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/savitharaghunathan/shuttle/internal/artifact"
	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/issue"
	"github.com/savitharaghunathan/shuttle/internal/repo"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
)

var originRemoteURL = repo.OriginRemoteURL

type StartParams struct {
	TemplateID   string
	Pipeline     *Pipeline
	CWD          string
	SpecPath     string
	SpecContent  string
	Agent        string
	Model        string
	IssueRef     string
	ParentRunID  string
	Remote       bool
	BaseSHA      string
	WorkspaceSHA string
	DeliveryMode string
}

type Engine struct {
	Store          *store.Store
	Registry       *worker.Registry
	RemoteRegistry *worker.Registry
	Cfg            *config.Config
	Worktrees      *WorktreeManager

	// TemplateLoader resolves a template ID to its Pipeline definition.
	// Set by the CLI layer to templates.Get to avoid import cycles.
	TemplateLoader func(id string) (*Pipeline, error)

	// RetryBackoff is the fixed delay between retry attempts (default 2s).
	RetryBackoff time.Duration
	Now          func() time.Time
	engineID     string

	// Progress receives live stage announcements and worker output.
	Progress io.Writer

	mu        sync.Mutex
	pipelines map[string]*Pipeline
	specPaths map[string]string
	runOpts   map[string]runOptions
	cancels   map[string]context.CancelFunc
	startWarn map[string][]string
}

type runOptions struct {
	Agent  string
	Model  string
	Remote bool
}

func verifiedDeliverySHA(summary string) (string, bool) {
	const prefix = "verified-head: "
	for _, line := range strings.Split(summary, "\n") {
		if strings.HasPrefix(line, prefix) {
			sha := strings.TrimSpace(strings.TrimPrefix(line, prefix))
			return sha, sha != ""
		}
	}
	return "", false
}

func NewEngine(s *store.Store, reg *worker.Registry, cfg *config.Config) *Engine {
	return &Engine{
		Store:        s,
		Registry:     reg,
		Cfg:          cfg,
		Worktrees:    NewWorktreeManager(),
		RetryBackoff: 2 * time.Second,
		Now:          time.Now,
		engineID:     uuid.NewString(),
		pipelines:    make(map[string]*Pipeline),
		specPaths:    make(map[string]string),
		runOpts:      make(map[string]runOptions),
		cancels:      make(map[string]context.CancelFunc),
		startWarn:    make(map[string][]string),
	}
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *Engine) SetRemoteRegistry(reg *worker.Registry) {
	e.mu.Lock()
	e.RemoteRegistry = reg
	e.mu.Unlock()
}

func (e *Engine) registryForRun(remote bool) *worker.Registry {
	if !remote {
		return e.Registry
	}
	e.mu.Lock()
	reg := e.RemoteRegistry
	e.mu.Unlock()
	return reg
}

// EnsurePipeline reloads the pipeline definition into memory if a fresh Engine
// instance doesn't already have it cached (e.g. across CLI invocations).
func (e *Engine) EnsurePipeline(runID string) error {
	e.mu.Lock()
	if e.pipelines[runID] != nil {
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()

	if e.TemplateLoader == nil {
		return fmt.Errorf("pipeline not found for run %s (no TemplateLoader configured)", runID)
	}

	run, err := e.Store.GetRun(runID)
	if err != nil {
		return fmt.Errorf("ensure pipeline: %w", err)
	}

	pl, err := e.TemplateLoader(run.TemplateID)
	if err != nil {
		return fmt.Errorf("ensure pipeline: load template %q: %w", run.TemplateID, err)
	}
	// apply defaults using the persisted resolved agent so stage workers match what was saved
	pl = e.applyDefaults(pl, run.Agent)

	specPath := filepath.Join(run.RunDir, "inputs", "spec.md")
	if _, statErr := os.Stat(specPath); statErr != nil {
		specPath = ""
	}

	e.mu.Lock()
	e.pipelines[runID] = pl
	if specPath != "" {
		e.specPaths[runID] = specPath
	}
	// restore run options (agent/model) from the DB so fresh engines use the same settings
	e.runOpts[runID] = runOptions{Agent: run.Agent, Model: run.Model, Remote: run.Remote}
	e.mu.Unlock()
	return nil
}

func (e *Engine) StartRun(ctx context.Context, p StartParams) (string, error) {
	if err := e.validateLocalWorkerPolicy(); err != nil {
		return "", err
	}
	if e.Cfg != nil {
		if err := e.Cfg.Validate(); err != nil {
			return "", fmt.Errorf("validate config: %w", err)
		}
	}
	deliveryMode := p.DeliveryMode
	if deliveryMode == "" && e.Cfg != nil {
		deliveryMode = e.Cfg.DeliveryMode
	}
	if deliveryMode == "" {
		deliveryMode = "pr"
	}
	if deliveryMode != "pr" && deliveryMode != "branch" && deliveryMode != "patch" {
		return "", fmt.Errorf("invalid delivery mode %q (want pr, branch, or patch)", deliveryMode)
	}
	if p.Remote && deliveryMode != "pr" {
		return "", fmt.Errorf("delivery mode %q is not supported for remote runs", deliveryMode)
	}
	if err := Validate(p.Pipeline); err != nil {
		return "", fmt.Errorf("validate pipeline: %w", err)
	}
	if p.Remote {
		agent := p.Agent
		if agent == "" && e.Cfg != nil {
			agent = e.Cfg.DefaultWorker
		}
		if err := worker.ValidateRemoteAgent(agent); err != nil {
			return "", err
		}
		if e.Cfg != nil {
			if err := e.Cfg.Ate.Validate(); err != nil {
				return "", fmt.Errorf("remote mode: %w", err)
			}
		}
	}

	runID := uuid.New().String()

	// Resolve pipeline defaults and the resolved agent before persisting the run.
	pl := e.applyDefaults(p.Pipeline, p.Agent)
	if p.Remote {
		for i, stage := range p.Pipeline.Stages {
			if stage.Worker == "" {
				pl.Stages[i].Worker = worker.RemoteAgent
				continue
			}
			if stage.Worker != worker.RemoteAgent && stage.Worker != "shell" && stage.Worker != "exec" && stage.Worker != "intake" && stage.Worker != "manual" {
				return "", fmt.Errorf("remote mode does not support configured worker %q on stage %s", stage.Worker, stage.ID)
			}
		}
	}
	if deliveryMode == "pr" {
		if err := rejectNonProductionShip(p.TemplateID, pl); err != nil {
			return "", err
		}
	}
	if err := e.validateStartWorkers(pl, p.Remote); err != nil {
		return "", err
	}

	resolvedAgent := p.Agent
	if resolvedAgent == "" {
		resolvedAgent = e.Cfg.DefaultWorker
	}
	repoPath, err := filepath.Abs(p.CWD)
	if err != nil {
		return "", fmt.Errorf("resolve repository path: %w", err)
	}
	gitBacked := isGitRepo(repoPath)
	if (deliveryMode == "branch" || deliveryMode == "patch") && !gitBacked {
		return "", fmt.Errorf("delivery mode %q requires a Git repository", deliveryMode)
	}
	baseSHA := p.BaseSHA
	if baseSHA == "" && gitBacked {
		baseSHA, err = getHeadCommit(repoPath)
		if err != nil {
			return "", fmt.Errorf("read base commit: %w", err)
		}
	}
	targetBranch := ""
	targetBranch, branchErr := issue.ResolveBranch(p.IssueRef, runID, p.ParentRunID, func(id string) (string, string, string, error) {
		parent, err := e.Store.GetRun(id)
		if err != nil {
			return "", "", "", err
		}
		return parent.IssueRef, parent.ID, parent.ParentRunID, nil
	})
	if branchErr != nil {
		if gitBacked {
			return "", fmt.Errorf("resolve target branch: %w", branchErr)
		}
		targetBranch = ""
	}

	budgetGroupID := runID
	budgetMaxActiveMS := e.Cfg.Budgets.MaxActive.Milliseconds()
	budgetMaxInvocations := e.Cfg.Budgets.MaxInvocations
	budgetMaxRepairs := e.Cfg.Budgets.MaxRepairs
	budgetMaxCostMicros := e.Cfg.Budgets.MaxEstimatedCostUSDMicros
	// Child retries share their parent's persisted limits and counters.
	if p.ParentRunID != "" {
		parent, err := e.Store.GetRun(p.ParentRunID)
		if err != nil {
			return "", fmt.Errorf("parent run %s: %w", p.ParentRunID, err)
		}
		budgetGroupID = parent.BudgetGroupID
		budget, err := e.Store.GetBudgetSnapshot(budgetGroupID)
		if err != nil {
			return "", err
		}
		budgetMaxActiveMS = budget.MaxActiveMS
		budgetMaxInvocations = budget.MaxInvocations
		budgetMaxRepairs = budget.MaxRepairs
		budgetMaxCostMicros = budget.MaxCostMicros
	}

	startWarnings, err := e.concurrentIssueWarnings(p.IssueRef)
	if err != nil {
		return "", err
	}
	if targetBranch != "" && deliveryMode == "pr" {
		startWarnings = append(startWarnings, gitPreflight(repoPath, targetBranch)...)
	}

	workRoot := e.Cfg.WorkRoot
	if !filepath.IsAbs(workRoot) {
		workRoot = filepath.Join(repoPath, workRoot)
	}
	workRoot, err = filepath.Abs(workRoot)
	if err != nil {
		return "", fmt.Errorf("resolve work root: %w", err)
	}
	runDir, err := artifact.InitRun(workRoot, runID)
	if err != nil {
		return "", fmt.Errorf("init run workspace: %w", err)
	}
	cleanupRunDir := func() { _ = os.RemoveAll(runDir) }
	if p.SpecPath != "" {
		if err := artifact.CopySpec(runDir, p.SpecPath); err != nil {
			cleanupRunDir()
			return "", fmt.Errorf("copy spec: %w", err)
		}
	} else if p.SpecContent != "" {
		if err := artifact.WriteSpec(runDir, []byte(p.SpecContent)); err != nil {
			cleanupRunDir()
			return "", fmt.Errorf("write spec: %w", err)
		}
	}

	worktreePath := ""
	reservedBranch := ""
	workerCWD := repoPath
	if gitBacked {
		worktreePath = filepath.Join(workRoot, "worktrees", runID)
		reservedBranch = targetBranch
		manager := e.Worktrees
		if manager == nil {
			manager = NewWorktreeManager()
		}
		workspaceSHA := p.WorkspaceSHA
		if workspaceSHA == "" {
			workspaceSHA = baseSHA
		}
		if err := manager.Add(ctx, repoPath, worktreePath, workspaceSHA); err != nil {
			cleanupRunDir()
			return "", fmt.Errorf("create isolated run worktree at %s: %w", workspaceSHA, err)
		}
		workerCWD = worktreePath
	}

	var stageRuns []store.StageRun
	for _, stage := range pl.Stages {
		status := store.StageStatusPending
		if len(stage.DependsOn) == 0 {
			status = store.StageStatusReady
		}

		var timeoutMS *int64
		if stage.Timeout != "" {
			if d, err := time.ParseDuration(stage.Timeout); err == nil {
				ms := d.Milliseconds()
				timeoutMS = &ms
			}
		} else if e.Cfg.DefaultTimeout > 0 {
			ms := e.Cfg.DefaultTimeout.Milliseconds()
			timeoutMS = &ms
		}

		stageRuns = append(stageRuns, store.StageRun{
			ID:        uuid.New().String(),
			RunID:     runID,
			StageID:   stage.ID,
			Worker:    stage.Worker,
			Status:    status,
			Attempt:   0,
			Retries:   stage.Retries,
			TimeoutMS: timeoutMS,
		})
	}

	if err := e.Store.CreateRunAndStageRuns(store.Run{
		ID: runID, TemplateID: p.TemplateID, Status: store.RunStatusRunning,
		CWD: workerCWD, RepoPath: repoPath, WorktreePath: worktreePath, ReservedBranch: reservedBranch,
		RunDir: runDir, Agent: resolvedAgent, Model: p.Model,
		IssueRef: p.IssueRef, ParentRunID: p.ParentRunID, Remote: p.Remote, DeliveryMode: deliveryMode, BaseSHA: baseSHA,
		BudgetGroupID: budgetGroupID, BudgetMaxActiveMS: budgetMaxActiveMS, BudgetMaxInvocations: budgetMaxInvocations,
		BudgetMaxRepairs: budgetMaxRepairs, BudgetMaxCostMicros: budgetMaxCostMicros,
	}, stageRuns); err != nil {
		if worktreePath != "" {
			manager := e.Worktrees
			if manager == nil {
				manager = NewWorktreeManager()
			}
			_ = manager.Remove(ctx, repoPath, worktreePath)
		}
		cleanupRunDir()
		return "", err
	}

	e.mu.Lock()
	e.pipelines[runID] = pl
	if p.SpecPath != "" {
		e.specPaths[runID] = p.SpecPath
	}
	e.runOpts[runID] = runOptions{Agent: resolvedAgent, Model: p.Model, Remote: p.Remote}
	if len(startWarnings) > 0 {
		e.startWarn[runID] = append([]string(nil), startWarnings...)
	}
	e.mu.Unlock()

	return runID, nil
}

func (e *Engine) StartWarnings(runID string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	warns := e.startWarn[runID]
	return append([]string(nil), warns...)
}

func (e *Engine) concurrentIssueWarnings(issueRef string) ([]string, error) {
	if strings.TrimSpace(issueRef) == "" {
		return nil, nil
	}
	runs, err := e.Store.ListRuns(store.ListRunsOpts{
		Limit:    100,
		IssueRef: issueRef,
		Statuses: []store.RunStatus{
			store.RunStatusPending,
			store.RunStatusRunning,
			store.RunStatusBlocked,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("list active issue runs: %w", err)
	}
	if len(runs) == 0 {
		return nil, nil
	}
	branch, err := issue.BranchName(issueRef, "")
	if err != nil {
		return nil, nil
	}
	return []string{
		fmt.Sprintf(
			"another run for %s is already active (%s); concurrent work may conflict on branch %s",
			issueRef,
			runs[0].ID,
			branch,
		),
	}, nil
}

func (e *Engine) Tick(ctx context.Context, runID string) (bool, error) {
	if err := e.EnsurePipeline(runID); err != nil {
		return false, err
	}

	run, err := e.Store.GetRun(runID)
	if err != nil {
		return false, fmt.Errorf("get run: %w", err)
	}
	if err := e.Store.RecoverStaleWorkerAttempts(run.BudgetGroupID, e.now()); err != nil {
		return false, err
	}

	if isRunTerminal(run.Status) {
		return true, nil
	}
	if err := e.validateLocalWorkerPolicy(); err != nil {
		return false, err
	}

	stages, err := e.Store.GetStageRuns(runID)
	if err != nil {
		return false, fmt.Errorf("get stage runs: %w", err)
	}

	statusMap := make(map[string]string, len(stages))
	stageByID := make(map[string]store.StageRun, len(stages))
	runningCount := 0
	for _, sr := range stages {
		statusMap[sr.StageID] = string(sr.Status)
		stageByID[sr.StageID] = sr
		if sr.Status == store.StageStatusRunning {
			runningCount++
		}
	}

	e.mu.Lock()
	pl := e.pipelines[runID]
	specPath := e.specPaths[runID]
	opts := e.runOpts[runID]
	e.mu.Unlock()
	if pl == nil {
		return false, fmt.Errorf("pipeline not found for run %s", runID)
	}

	readyIDs := ReadyIDs(pl.Stages, statusMap)

	slots := e.Cfg.Concurrency - runningCount
	dispatched := 0

	for _, sid := range readyIDs {
		if dispatched >= slots {
			break
		}

		sr := stageByID[sid]
		stageDef := findStage(pl, sid)

		// Manual gate: block without executing
		if sr.Worker == "manual" {
			if run.CandidateSHA != "" {
				branch, branchErr := issue.ResolveBranch(run.IssueRef, run.ID, run.ParentRunID, func(id string) (string, string, string, error) {
					parent, err := e.Store.GetRun(id)
					if err != nil {
						return "", "", "", err
					}
					return parent.IssueRef, parent.ID, parent.ParentRunID, nil
				})
				if branchErr != nil {
					return e.failStage(runID, sr, "resolve candidate branch: "+branchErr.Error())
				}
				if err := verifyRunCandidate(run, branch); err != nil {
					return e.failStage(runID, sr, "candidate changed before approval: "+err.Error())
				}
				if run.CheckedSHA != run.CandidateSHA && !skippedTestStage(stages) {
					return e.failStage(runID, sr, "candidate was not checked at its current commit")
				}
			}
			e.progressf("⏸ stage %s waiting for approval\n", sid)
			sr.Status = store.StageStatusWaitingApproval
			approvalStarted := e.now()
			sr.ApprovalStartedAt = &approvalStarted
			if err := e.Store.UpdateStage(sr); err != nil {
				return false, fmt.Errorf("set stage %s waiting_approval: %w", sid, err)
			}
			if err := e.Store.UpdateRunStatus(runID, store.RunStatusBlocked); err != nil {
				return false, fmt.Errorf("block run: %w", err)
			}
			return true, nil
		}

		// Render stage templates before execution
		branch, resolveErr := issue.ResolveBranch(
			run.IssueRef,
			run.ID,
			run.ParentRunID,
			func(id string) (string, string, string, error) {
				parent, err := e.Store.GetRun(id)
				if err != nil {
					return "", "", "", err
				}
				return parent.IssueRef, parent.ID, parent.ParentRunID, nil
			},
		)
		if resolveErr != nil {
			sr.Status = store.StageStatusFailed
			msg := fmt.Sprintf("resolve branch: %v", resolveErr)
			sr.Summary = &msg
			if err := e.Store.UpdateStage(sr); err != nil {
				return false, err
			}
			if err := e.skipRemaining(runID); err != nil {
				return false, err
			}
			if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
				return false, err
			}
			return true, nil
		}

		rctx := RenderContext{
			RunID:        runID,
			StageID:      sid,
			Cwd:          run.CWD,
			RunDir:       run.RunDir,
			IssueRef:     run.IssueRef,
			Branch:       branch,
			DeliveryMode: run.DeliveryMode,
			ShuttleBin:   ShuttleBin(),
			Artifacts:    collectDir(filepath.Join(run.RunDir, "artifacts")),
			Inputs:       collectDir(filepath.Join(run.RunDir, "inputs")),
			Env:          envMap(),
		}
		bodies, err := loadArtifactBodies(run.RunDir, sid, pl)
		if err != nil {
			sr.Status = store.StageStatusFailed
			msg := fmt.Sprintf("load artifact bodies: %v", err)
			sr.Summary = &msg
			if err := e.Store.UpdateStage(sr); err != nil {
				return false, err
			}
			if err := e.skipRemaining(runID); err != nil {
				return false, err
			}
			if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
				return false, err
			}
			return true, nil
		}
		rctx.ArtifactBodies = bodies
		if sid == "review" {
			rctx.BaseSHA = run.BaseSHA
			rctx.CandidateSHA = run.CandidateSHA
			rctx.ReviewRepairEnabled = e.Cfg.ReviewRepair.Enabled
			rctx.ReviewDiff, _, err = candidateReviewDiff(ctx, run)
			if err != nil {
				return false, err
			}
			verification, listErr := e.Store.ListVerificationResults(runID)
			if listErr != nil {
				return false, listErr
			}
			verificationJSON, marshalErr := json.MarshalIndent(verification, "", "  ")
			if marshalErr != nil {
				return false, marshalErr
			}
			rctx.VerificationEvidence = string(verificationJSON)
			reviews, listErr := e.Store.ListReviewResults(runID)
			if listErr != nil {
				return false, listErr
			}
			var history strings.Builder
			for _, prior := range reviews {
				fmt.Fprintf(&history, "Cycle %d, base %s, candidate %s, verdict %s: %s\nFindings: %s\nHuman request: %s\n\n", prior.Cycle, prior.BaseSHA, prior.CandidateSHA, prior.Verdict, prior.Summary, string(prior.Findings), prior.HumanRequest)
			}
			rctx.ReviewHistory = history.String()
		}
		if stageDef != nil && strings.Contains(stageDef.Prompt, "{{.ArtifactBodies.spec}}") && strings.TrimSpace(bodies["spec"]) == "" {
			sr.Status = store.StageStatusFailed
			msg := "task spec is empty; provide a non-empty --spec file or issue body before starting the agent"
			sr.Summary = &msg
			if err := e.Store.UpdateStage(sr); err != nil {
				return false, err
			}
			if err := e.skipRemaining(runID); err != nil {
				return false, err
			}
			if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
				return false, err
			}
			return true, nil
		}
		if sid == "test" && run.CandidateSHA != "" {
			if err := verifyRunCandidate(run, branch); err != nil {
				return e.failStage(runID, sr, "candidate changed before checks: "+err.Error())
			}
		}
		if (sid == "ship" || sid == "open_pr") && run.CandidateSHA != "" {
			if err := verifyRunCandidate(run, branch); err != nil {
				return e.failStage(runID, sr, "candidate changed before publication: "+err.Error())
			}
			if (run.CheckedSHA != run.CandidateSHA && stageByID["test"].Status != store.StageStatusSkipped) || (run.ApprovedSHA != "" && run.ApprovedSHA != run.CandidateSHA) {
				return e.failStage(runID, sr, "candidate checked or approved SHA does not match publication candidate")
			}
		}
		var renderedPrompt string
		var renderedCmd []string
		if stageDef != nil {
			var renderErr error
			renderedPrompt, renderErr = Render(stageDef.Prompt, rctx)
			if renderErr != nil {
				sr.Status = store.StageStatusFailed
				msg := fmt.Sprintf("render prompt: %v", renderErr)
				sr.Summary = &msg
				if err := e.Store.UpdateStage(sr); err != nil {
					return false, err
				}
				if err := e.skipRemaining(runID); err != nil {
					return false, err
				}
				if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
					return false, err
				}
				return true, nil
			}
			renderedCmd = make([]string, len(stageDef.Command))
			for i, arg := range stageDef.Command {
				renderedCmd[i], renderErr = Render(arg, rctx)
				if renderErr != nil {
					sr.Status = store.StageStatusFailed
					msg := fmt.Sprintf("render command[%d]: %v", i, renderErr)
					sr.Summary = &msg
					if err := e.Store.UpdateStage(sr); err != nil {
						return false, err
					}
					if err := e.skipRemaining(runID); err != nil {
						return false, err
					}
					if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
						return false, err
					}
					return true, nil
				}
			}
		}

		if sid == "ship" && IsStrictOutputTemplate(run.TemplateID) && config.IsNonProductionShipCommand(renderedCmd) {
			sr.Status = store.StageStatusFailed
			msg := fmt.Sprintf("non-production ship command is not allowed for %s", run.TemplateID)
			sr.Summary = &msg
			e.progressf("✗ stage %s failed\n", sid)
			if err := e.Store.UpdateStage(sr); err != nil {
				return false, err
			}
			if err := e.skipRemaining(runID); err != nil {
				return false, err
			}
			if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
				return false, err
			}
			return true, nil
		}
		allowUnverified := e.Cfg.Test.AllowUnverified
		legacyTrue := len(renderedCmd) == 1 && renderedCmd[0] == "true"
		namedChecksConfigured := len(e.Cfg.Verification.Checks) > 0
		if sid == "test" && !namedChecksConfigured && (len(renderedCmd) == 0 || legacyTrue) {
			msg := "verification skipped: test.command is not configured or is the legacy true placeholder; set a real test.command in shuttle.yaml"
			if err := e.Store.SaveVerificationResult(store.VerificationResult{RunID: runID, CheckName: "test", Phase: "candidate", SHA: run.CandidateSHA, Command: renderedCmd, Outcome: "skipped", Classification: "skipped", LogPath: filepath.Join(run.RunDir, "logs", "test.log"), Detail: msg}); err != nil {
				return false, err
			}
			if strings.HasSuffix(run.TemplateID, "-headless") && !allowUnverified {
				return e.failStage(runID, sr, "required verification is not configured; set test.command in shuttle.yaml before a headless run")
			}
			if allowUnverified {
				msg = "verification skipped by test.allow_unverified: true (dry-run configuration)"
			}
			sr.Status = store.StageStatusSkipped
			sr.Summary = &msg
			if err := e.Store.UpdateStage(sr); err != nil {
				return false, err
			}
			e.progressf("! stage test skipped: configure test.command in shuttle.yaml\n")
			dispatched++
			continue
		}

		reg := e.registryForRun(opts.Remote)
		if reg == nil {
			return false, fmt.Errorf("remote worker registry is not configured for run %s", runID)
		}
		localDelivery := (sid == "open_pr" || sid == "ship") && run.DeliveryMode != "pr"
		w, ok := reg.Get(sr.Worker)
		if !ok && !localDelivery {
			return false, fmt.Errorf("worker %q not registered", sr.Worker)
		}
		if stageDef != nil {
			if err := ensureOutputDirs(run.RunDir, sid, stageDef.Outputs); err != nil {
				return false, err
			}
		}

		sr.Status = store.StageStatusRunning
		sr.Attempt++
		if err := e.Store.UpdateStage(sr); err != nil {
			return false, fmt.Errorf("set stage %s running: %w", sid, err)
		}
		reservedActiveMS, costTracked, budgetErr := e.reserveWorkerBudget(run, sr.Worker, w, sr.TimeoutMS, localDelivery)
		if budgetErr != nil {
			return e.failStage(runID, sr, budgetErr.Error())
		}

		runCtx, runCancel := context.WithCancel(ctx)
		e.mu.Lock()
		e.cancels[runID] = runCancel
		e.mu.Unlock()

		execCtx := runCtx
		var tCancel context.CancelFunc
		if timeout := effectiveAttemptTimeout(sr.TimeoutMS, reservedActiveMS); timeout > 0 {
			execCtx, tCancel = context.WithTimeout(runCtx, timeout)
		}
		cancelExec := func() {
			if tCancel != nil {
				tCancel()
			}
		}

		e.progressf("→ stage %s (%s) starting...\n", sid, sr.Worker)

		repoURL := ""
		if opts.Remote {
			if u, err := originRemoteURL(run.CWD); err == nil {
				repoURL = u
			} else {
				cancelExec()
				runCancel()
				sr.Status = store.StageStatusFailed
				msg := fmt.Sprintf("resolve origin remote for ate: %v", err)
				sr.Summary = &msg
				if err := e.Store.UpdateStage(sr); err != nil {
					return false, err
				}
				if err := e.skipRemaining(runID); err != nil {
					return false, err
				}
				if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
					return false, err
				}
				return true, nil
			}
		}

		req := worker.Request{
			RunID:    runID,
			StageID:  sid,
			WorkDir:  run.CWD,
			RepoPath: run.RepoPath,
			RunDir:   run.RunDir,
			SpecPath: specPath,
			Prompt:   renderedPrompt,
			Command:  renderedCmd,
			Agent:    opts.Agent,
			Model:    opts.Model,
			ReadOnly: stageDef != nil && stageDef.ReadOnly,
			Sandbox:  e.Cfg != nil && e.Cfg.LocalSandbox,
			Network:  stageDef != nil && stageDef.Network,
			Output:   e.Progress,
			LogPath:  filepath.Join(run.RunDir, "logs", sid+".log"),
			Env:      shuttleStageEnv(run.RunDir, sid, branch),
			Branch:   branch,
			RepoURL:  repoURL,
		}

		var result worker.Result
		var execErr error
		attemptStarted := e.now()
		attempt := store.WorkerAttempt{
			ID: uuid.NewString(), RunID: runID, StageID: sid, Attempt: sr.Attempt, Worker: sr.Worker,
			Agent: opts.Agent, Model: opts.Model, EngineID: e.engineID, StartedAt: attemptStarted,
			Status: "running", LogPath: req.LogPath, ReservedActiveMS: reservedActiveMS, CostTracked: costTracked,
		}
		if err := e.Store.BeginWorkerAttempt(run.BudgetGroupID, attempt, costTracked); err != nil {
			cancelExec()
			runCancel()
			return e.failStage(runID, sr, err.Error())
		}
		heartbeatStop := make(chan struct{})
		heartbeatDone := make(chan error, 1)
		go func(attemptID string) {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-heartbeatStop:
					heartbeatDone <- nil
					return
				case <-ticker.C:
					if err := e.Store.UpdateWorkerAttemptHeartbeat(attemptID, e.now()); err != nil {
						heartbeatDone <- err
						runCancel()
						return
					}
				}
			}
		}(attempt.ID)
		if sid == "test" && (namedChecksConfigured || len(renderedCmd) > 0) {
			result, execErr = e.runVerificationStage(execCtx, run, branch, renderedCmd, rctx, stageDef != nil && stageDef.Network)
		} else if localDelivery {
			result.Summary, execErr = deliverLocal(execCtx, run, branch)
			if execErr == nil {
				result.Status = worker.StatusSucceeded
			}
		} else {
			result, execErr = w.Execute(execCtx, req)
		}
		runCtxErr := runCtx.Err()
		close(heartbeatStop)
		heartbeatErr := <-heartbeatDone
		if heartbeatErr != nil && execErr == nil {
			execErr = fmt.Errorf("heartbeat worker attempt: %w", heartbeatErr)
		}
		cancelExec()
		runCancel()
		attemptFinished := e.now()
		attempt.FinishedAt = &attemptFinished
		attempt.ActiveMS = attemptFinished.Sub(attemptStarted).Milliseconds()
		if attempt.ActiveMS < 0 {
			attempt.ActiveMS = 0
		}
		attempt.InputTokens = result.InputTokens
		attempt.OutputTokens = result.OutputTokens
		attempt.EstimatedCostMicros = result.EstimatedCostMicros
		switch {
		case errors.Is(execErr, context.DeadlineExceeded) || errors.Is(runCtxErr, context.DeadlineExceeded):
			attempt.Status = "timed_out"
		case errors.Is(execErr, context.Canceled) || errors.Is(runCtxErr, context.Canceled):
			attempt.Status = "cancelled"
		case execErr != nil || result.Status == worker.StatusFailed:
			attempt.Status = "failed"
		default:
			attempt.Status = "succeeded"
		}
		if attempt.Status == "timed_out" && reservedActiveMS > 0 && (sr.TimeoutMS == nil || *sr.TimeoutMS >= reservedActiveMS) {
			if err := e.Store.SetBudgetStopReason(run.BudgetGroupID, "active-time budget exhausted"); err != nil {
				return false, err
			}
		}
		if err := e.Store.FinishWorkerAttempt(run.BudgetGroupID, attempt); err != nil {
			return false, err
		}
		budget, err := e.Store.GetBudgetSnapshot(run.BudgetGroupID)
		if err != nil {
			return false, err
		}
		if budget.StopReason != "" {
			result.Status = worker.StatusFailed
			execErr = fmt.Errorf("run budget stopped: %s", budget.StopReason)
		}
		if errors.Is(runCtxErr, context.Canceled) {
			return true, context.Canceled
		}

		if execErr != nil || result.Status == worker.StatusFailed {
			if sr.Attempt <= sr.Retries {
				e.progressf("↻ stage %s failed, retrying (attempt %d)\n", sid, sr.Attempt)
				if e.RetryBackoff > 0 {
					time.Sleep(e.RetryBackoff)
				}
				sr.Status = store.StageStatusReady
				msg := fmt.Sprintf("attempt %d failed, retrying", sr.Attempt)
				sr.Summary = &msg
				if err := e.Store.UpdateStage(sr); err != nil {
					return false, err
				}
			} else {
				if sid == "test" && e.Cfg.ReviewRepair.Enabled && stageByID["review"].StageID == "review" {
					msg := result.Summary
					if execErr != nil {
						msg = execErr.Error()
					}
					sr.Status = store.StageStatusSucceeded
					sr.Summary = &msg
					logPath := filepath.Join(run.RunDir, "logs", sid+".log")
					sr.LogPath = &logPath
					if err := e.Store.UpdateStage(sr); err != nil {
						return false, err
					}
					dispatched++
					continue
				}
				sr.Status = store.StageStatusFailed
				msg := result.Summary
				if execErr != nil {
					msg = execErr.Error()
				}
				sr.Summary = &msg
				logPath := filepath.Join(run.RunDir, "logs", sid+".log")
				sr.LogPath = &logPath
				e.progressf("✗ stage %s failed\n", sid)
				if err := e.Store.UpdateStage(sr); err != nil {
					return false, err
				}
				if err := e.skipRemaining(runID); err != nil {
					return false, err
				}
				if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
					return false, err
				}
				return true, nil
			}
		} else {
			if sid == "review" && e.Cfg.ReviewRepair.Enabled {
				restart, blocked, reviewResult, reviewErr := e.processStructuredReview(ctx, run, branch, sr, result.Summary)
				if reviewErr != nil {
					return false, reviewErr
				}
				if blocked {
					return true, nil
				}
				if restart {
					return false, nil
				}
				result.Summary = reviewMarkdown(reviewResult)
			}
			if stageDef != nil {
				if err := finalizeStageOutputs(run.RunDir, sid, stageDef.Outputs, &result, IsStrictOutputTemplate(run.TemplateID)); err != nil {
					sr.Status = store.StageStatusFailed
					msg := err.Error()
					sr.Summary = &msg
					logPath := filepath.Join(run.RunDir, "logs", sid+".log")
					sr.LogPath = &logPath
					e.progressf("✗ stage %s failed\n", sid)
					if err := e.Store.UpdateStage(sr); err != nil {
						return false, err
					}
					if err := e.skipRemaining(runID); err != nil {
						return false, err
					}
					if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
						return false, err
					}
					return true, nil
				}
			}

			if sid == "implement" && isGitRepo(run.CWD) {
				candidate := ""
				if run.DeliveryMode == "branch" || run.DeliveryMode == "patch" {
					var candidateErr error
					candidate, candidateErr = captureLocalCandidate(run, branch)
					if candidateErr != nil {
						return e.failStage(runID, sr, "local candidate is not clean and exact: "+candidateErr.Error())
					}
				} else {
					remoteCandidate, found, verifyErr := getRemoteBranchCommit(run.CWD, branch)
					if verifyErr != nil {
						return e.failStage(runID, sr, fmt.Sprintf("could not verify remote branch %s: %v", branch, verifyErr))
					}
					if !found {
						return e.failStage(runID, sr, fmt.Sprintf("expected branch %s not found on remote origin; agent must push to this branch", branch))
					}
					candidate = remoteCandidate
					if err := ensureCandidateCheckout(run.CWD, branch, candidate); err != nil {
						return e.failStage(runID, sr, "candidate checkout is not clean and exact: "+err.Error())
					}
				}
				run.CandidateSHA = candidate
				e.progressf("candidate %s verified at %s\n", branch, candidate)
				if err := e.Store.UpdateRunCommits(runID, run); err != nil {
					return false, err
				}
			}
			localDryRun := len(renderedCmd) == 1 && renderedCmd[0] == "true"
			requiresVerifiedHead := (sid == "open_pr" && run.DeliveryMode == "pr") || (sid == "ship" && run.DeliveryMode == "pr" && (stageDef == nil || (!config.IsNonProductionShipCommand(renderedCmd) && !localDryRun)))
			if (sid == "ship" || sid == "open_pr") && run.CandidateSHA != "" {
				if err := verifyRunCandidate(run, branch); err != nil {
					return e.failStage(runID, sr, "candidate changed during publication: "+err.Error())
				}
				if verifiedSHA, found := verifiedDeliverySHA(result.Summary); found {
					if verifiedSHA != run.CandidateSHA {
						return e.failStage(runID, sr, fmt.Sprintf("pull request head %s does not match candidate %s", verifiedSHA, run.CandidateSHA))
					}
					run.DeliveredSHA = verifiedSHA
					if err := e.Store.UpdateRunCommits(runID, run); err != nil {
						return false, err
					}
				} else if requiresVerifiedHead {
					return e.failStage(runID, sr, "delivery completed without verified pull request head evidence")
				}
			}
			if sid == "test" && run.CandidateSHA != "" {
				run.CheckedSHA = run.CandidateSHA
				if err := e.Store.UpdateRunCommits(runID, run); err != nil {
					return false, err
				}
			}

			sr.Status = store.StageStatusSucceeded
			sr.Summary = &result.Summary
			logPath := filepath.Join(run.RunDir, "logs", sid+".log")
			sr.LogPath = &logPath
			e.progressf("✓ stage %s succeeded\n", sid)
			if err := e.Store.UpdateStage(sr); err != nil {
				return false, err
			}
			if err := e.materializeOutputs(run.RunDir, sid, result.Outputs); err != nil {
				return false, err
			}
		}

		dispatched++
	}

	// Re-evaluate run state after dispatches
	stages, err = e.Store.GetStageRuns(runID)
	if err != nil {
		return false, err
	}

	allDone := true
	anyFailed := false
	anyWaiting := false

	for _, sr := range stages {
		switch sr.Status {
		case store.StageStatusWaitingApproval:
			allDone = false
			anyWaiting = true
		case store.StageStatusFailed, store.StageStatusRejected:
			anyFailed = true
		case store.StageStatusSucceeded, store.StageStatusSkipped, store.StageStatusCancelled:
			// terminal — ok
		default:
			allDone = false
		}
	}

	if allDone {
		finalStatus := store.RunStatusSucceeded
		if anyFailed {
			finalStatus = store.RunStatusFailed
		}
		if err := e.Store.UpdateRunStatus(runID, finalStatus); err != nil {
			return false, err
		}
		return true, nil
	}

	if anyWaiting {
		return true, nil
	}

	return false, nil
}

func (e *Engine) validateLocalWorkerPolicy() error {
	if e.Cfg == nil || (!e.Cfg.LocalSandbox && !e.Cfg.AllowUnrestricted) {
		return fmt.Errorf("local worker execution requires explicit consent: set allow_unrestricted: true or local_sandbox: true in shuttle.yaml")
	}
	if e.Cfg.LocalSandbox {
		caps := worker.LocalSandbox()
		if !caps.FilesystemReadOnly || !caps.RunDirWritable {
			return fmt.Errorf("local sandbox was required but is unavailable (%s)", caps.Backend)
		}
	}
	return nil
}

func (e *Engine) RunUntilBlockOrDone(ctx context.Context, runID string) error {
	for {
		done, err := e.Tick(ctx, runID)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				_ = e.Cancel(runID)
				return err
			}
			_ = e.FailRun(runID, err.Error())
			return err
		}
		if done {
			return nil
		}
	}
}

func (e *Engine) FailRun(runID, reason string) error {
	stages, err := e.Store.GetStageRuns(runID)
	if err != nil {
		return err
	}
	for _, sr := range stages {
		if sr.Status == store.StageStatusRunning || sr.Status == store.StageStatusReady {
			sr.Status = store.StageStatusFailed
			sr.Summary = &reason
			if err := e.Store.UpdateStage(sr); err != nil {
				return err
			}
			break
		}
	}
	if err := e.skipRemaining(runID); err != nil {
		return err
	}
	return e.Store.UpdateRunStatus(runID, store.RunStatusFailed)
}

func skippedTestStage(stages []store.StageRun) bool {
	for _, stage := range stages {
		if stage.StageID == "test" && stage.Status == store.StageStatusSkipped {
			return true
		}
	}
	return false
}

func (e *Engine) failStage(runID string, sr store.StageRun, reason string) (bool, error) {
	e.progressf("✗ stage %s failed: %s\n", sr.StageID, reason)
	sr.Status = store.StageStatusFailed
	sr.Summary = &reason
	if err := e.Store.UpdateStage(sr); err != nil {
		return false, err
	}
	if err := e.skipRemaining(runID); err != nil {
		return false, err
	}
	if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
		return false, err
	}
	return true, nil
}

func (e *Engine) validateStartWorkers(pl *Pipeline, remote bool) error {
	for _, stage := range pl.Stages {
		name := stage.Worker
		if name == "" || name == "manual" || name == "shell" || name == "intake" {
			continue
		}
		if remote && name != worker.RemoteAgent {
			return fmt.Errorf("remote mode supports agent worker %q only (stage %s uses %q)", worker.RemoteAgent, stage.ID, name)
		}
		reg := e.registryForRun(remote)
		if reg == nil {
			return fmt.Errorf("remote worker registry is not configured")
		}
		if _, ok := reg.Get(name); !ok {
			return fmt.Errorf("worker %q is not configured for stage %s", name, stage.ID)
		}
	}
	return nil
}

func (e *Engine) Approve(runID, stageID, message string) error {
	stages, err := e.Store.GetStageRuns(runID)
	if err != nil {
		return fmt.Errorf("get stage runs: %w", err)
	}

	for _, sr := range stages {
		if sr.StageID != stageID {
			continue
		}
		if sr.Status != store.StageStatusWaitingApproval {
			return fmt.Errorf("stage %q status is %s, not waiting_approval", stageID, sr.Status)
		}
		run, err := e.Store.GetRun(runID)
		if err != nil {
			return err
		}
		if run.CandidateSHA != "" {
			branch, err := issue.ResolveBranch(run.IssueRef, run.ID, run.ParentRunID, func(id string) (string, string, string, error) {
				parent, err := e.Store.GetRun(id)
				if err != nil {
					return "", "", "", err
				}
				return parent.IssueRef, parent.ID, parent.ParentRunID, nil
			})
			if err != nil {
				return fmt.Errorf("resolve candidate branch: %w", err)
			}
			if err := verifyRunCandidate(run, branch); err != nil {
				if err := e.closeApprovalWait(&sr); err != nil {
					return fmt.Errorf("close approval wait for %s: %w", stageID, err)
				}
				reason := fmt.Sprintf("cannot approve changed candidate: %v", err)
				run.CheckedSHA = ""
				run.ApprovedSHA = ""
				run.DeliveredSHA = ""
				if err := e.Store.UpdateRunCommits(runID, run); err != nil {
					return fmt.Errorf("invalidate stale candidate evidence: %w", err)
				}
				sr.Status = store.StageStatusFailed
				sr.Summary = &reason
				if err := e.Store.UpdateStage(sr); err != nil {
					return err
				}
				if err := e.skipRemaining(runID); err != nil {
					return err
				}
				if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
					return err
				}
				return errors.New(reason)
			}
			if run.CheckedSHA != run.CandidateSHA && !skippedTestStage(stages) {
				reason := fmt.Sprintf("cannot approve candidate %s: checked commit is %s; resume to reverify", run.CandidateSHA, run.CheckedSHA)
				if err := e.closeApprovalWait(&sr); err != nil {
					return fmt.Errorf("close approval wait for %s: %w", stageID, err)
				}
				run.CheckedSHA = ""
				run.ApprovedSHA = ""
				run.DeliveredSHA = ""
				if err := e.Store.UpdateRunCommits(runID, run); err != nil {
					return fmt.Errorf("invalidate stale check evidence: %w", err)
				}
				resumeAtTest := false
				for i := range stages {
					if stages[i].StageID == "test" {
						stages[i].Status = store.StageStatusFailed
						stages[i].Summary = &reason
						if err := e.Store.UpdateStage(stages[i]); err != nil {
							return err
						}
						resumeAtTest = true
						break
					}
				}
				if !resumeAtTest {
					sr.Status = store.StageStatusFailed
					sr.Summary = &reason
					if err := e.Store.UpdateStage(sr); err != nil {
						return err
					}
				} else {
					sr.Status = store.StageStatusSkipped
					if err := e.Store.UpdateStage(sr); err != nil {
						return err
					}
				}
				if err := e.skipRemaining(runID); err != nil {
					return err
				}
				if err := e.Store.UpdateRunStatus(runID, store.RunStatusFailed); err != nil {
					return err
				}
				return errors.New(reason)
			}
			run.ApprovedSHA = run.CandidateSHA
			if err := e.Store.UpdateRunCommits(runID, run); err != nil {
				return err
			}
		}
		if err := e.closeApprovalWait(&sr); err != nil {
			return fmt.Errorf("close approval wait for %s: %w", stageID, err)
		}
		sr.Status = store.StageStatusSucceeded
		sr.Summary = &message
		if err := e.Store.UpdateStage(sr); err != nil {
			return err
		}

		approvalDir := filepath.Join(run.RunDir, "approvals")
		if err := os.MkdirAll(approvalDir, 0o755); err != nil {
			return fmt.Errorf("create approvals dir: %w", err)
		}
		approvalPath := filepath.Join(approvalDir, stageID+".md")
		if err := os.WriteFile(approvalPath, []byte(message), 0o644); err != nil {
			return fmt.Errorf("write approval: %w", err)
		}

		return e.Store.UpdateRunStatus(runID, store.RunStatusRunning)
	}

	return fmt.Errorf("stage %q not found in run %s", stageID, runID)
}

func (e *Engine) Reject(runID, stageID, message string) error {
	stages, err := e.Store.GetStageRuns(runID)
	if err != nil {
		return fmt.Errorf("get stage runs: %w", err)
	}

	for _, sr := range stages {
		if sr.StageID != stageID {
			continue
		}
		if sr.Status != store.StageStatusWaitingApproval {
			return fmt.Errorf("stage %q status is %s, not waiting_approval", stageID, sr.Status)
		}
		if err := e.closeApprovalWait(&sr); err != nil {
			return fmt.Errorf("close approval wait for %s: %w", stageID, err)
		}
		sr.Status = store.StageStatusRejected
		sr.Summary = &message
		if err := e.Store.UpdateStage(sr); err != nil {
			return err
		}
		if err := e.skipRemaining(runID); err != nil {
			return err
		}
		return e.Store.UpdateRunStatus(runID, store.RunStatusFailed)
	}

	return fmt.Errorf("stage %q not found in run %s", stageID, runID)
}

func (e *Engine) Cancel(runID string) error {
	e.mu.Lock()
	if cancel, ok := e.cancels[runID]; ok {
		cancel()
		delete(e.cancels, runID)
	}
	e.mu.Unlock()

	stages, err := e.Store.GetStageRuns(runID)
	if err != nil {
		return fmt.Errorf("get stage runs: %w", err)
	}

	for _, sr := range stages {
		switch sr.Status {
		case store.StageStatusRunning:
			sr.Status = store.StageStatusCancelled
			if err := e.Store.UpdateStage(sr); err != nil {
				return err
			}
		case store.StageStatusWaitingApproval:
			if err := e.closeApprovalWait(&sr); err != nil {
				return err
			}
			sr.Status = store.StageStatusSkipped
			if err := e.Store.UpdateStage(sr); err != nil {
				return err
			}
		case store.StageStatusPending, store.StageStatusReady:
			sr.Status = store.StageStatusSkipped
			if err := e.Store.UpdateStage(sr); err != nil {
				return err
			}
		}
	}

	return e.Store.UpdateRunStatus(runID, store.RunStatusCancelled)
}

func (e *Engine) applyDefaults(p *Pipeline, agentOverride string) *Pipeline {
	pl := &Pipeline{
		ID:      p.ID,
		Version: p.Version,
		Stages:  make([]Stage, len(p.Stages)),
	}
	copy(pl.Stages, p.Stages)

	defaultWorker := e.Cfg.DefaultWorker
	if agentOverride != "" {
		defaultWorker = agentOverride
	}

	for i := range pl.Stages {
		if pl.Stages[i].Worker == "" {
			if pl.Stages[i].ReadOnly {
				pl.Stages[i].Worker = e.Cfg.EffectiveReadOnlyWorker()
			} else {
				pl.Stages[i].Worker = defaultWorker
			}
		}
		if len(pl.Stages[i].Command) == 0 {
			switch pl.Stages[i].ID {
			case "test":
				pl.Stages[i].Command = e.Cfg.Test.Command
			case "open_pr":
				pl.Stages[i].Command = e.Cfg.OpenPR.Command
			case "ship":
				pl.Stages[i].Command = e.Cfg.Ship.Command
			}
		}
	}

	return pl
}

func rejectNonProductionShip(templateID string, pl *Pipeline) error {
	if !IsStrictOutputTemplate(templateID) || pl == nil {
		return nil
	}
	for _, stage := range pl.Stages {
		if stage.ID == "ship" && config.IsNonProductionShipCommand(stage.Command) {
			return fmt.Errorf("non-production ship command is not allowed for %s\n\nUpdate ship.command:\n  ship:\n    command: [\"{{.ShuttleBin}}\", \"pr\", \"open\", \"--branch\", \"{{.Branch}}\", \"--issue\", \"{{.IssueRef}}\"]", templateID)
		}
	}
	return nil
}

func (e *Engine) skipRemaining(runID string) error {
	stages, err := e.Store.GetStageRuns(runID)
	if err != nil {
		return err
	}
	for _, sr := range stages {
		if sr.Status == store.StageStatusPending || sr.Status == store.StageStatusReady {
			sr.Status = store.StageStatusSkipped
			if err := e.Store.UpdateStage(sr); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) materializeOutputs(runDir, stageID string, outputs map[string]string) error {
	if len(outputs) == 0 {
		return nil
	}
	outDir := filepath.Join(runDir, "artifacts", stageID)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}
	for name, content := range outputs {
		if err := os.WriteFile(filepath.Join(outDir, name), []byte(content), 0o644); err != nil {
			return fmt.Errorf("write output %s/%s: %w", stageID, name, err)
		}
	}
	return nil
}

func isRunTerminal(s store.RunStatus) bool {
	switch s {
	case store.RunStatusSucceeded, store.RunStatusFailed, store.RunStatusCancelled:
		return true
	}
	return false
}

func findStage(pl *Pipeline, id string) *Stage {
	for i := range pl.Stages {
		if pl.Stages[i].ID == id {
			return &pl.Stages[i]
		}
	}
	return nil
}

func collectDir(dir string) map[string]string {
	m := make(map[string]string)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return m
	}
	for _, e := range entries {
		m[e.Name()] = filepath.Join(dir, e.Name())
	}
	return m
}

func envMap() map[string]string {
	m := make(map[string]string)
	for _, e := range os.Environ() {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return m
}

func (e *Engine) progressf(format string, args ...any) {
	if e.Progress == nil {
		return
	}
	fmt.Fprintf(e.Progress, format, args...)
}
