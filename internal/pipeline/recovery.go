package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/issue"
	"github.com/savitharaghunathan/shuttle/internal/store"
)

var builtinWorkers = map[string]bool{"manual": true, "shell": true, "exec": true, "intake": true}
var gitPreflight = GitPreflight

func (e *Engine) validateTemplate(runID string, pl *Pipeline, stages []store.StageRun) error {
	inTemplate := map[string]bool{}
	for _, st := range pl.Stages {
		inTemplate[st.ID] = true
	}
	inDB := map[string]bool{}
	for _, sr := range stages {
		inDB[sr.StageID] = true
	}
	var missingInTemplate, extraInTemplate []string
	for id := range inDB {
		if !inTemplate[id] {
			missingInTemplate = append(missingInTemplate, id)
		}
	}
	for id := range inTemplate {
		if !inDB[id] {
			extraInTemplate = append(extraInTemplate, id)
		}
	}
	if len(missingInTemplate) == 0 && len(extraInTemplate) == 0 {
		return nil
	}
	sort.Strings(missingInTemplate)
	sort.Strings(extraInTemplate)
	return fmt.Errorf(
		"template no longer matches run %s:\n  missing stages in template: %v\n  extra stages in template:   %v\nrestore the template definition, or start fresh with: shuttle retry %s",
		shortRunID(runID), missingInTemplate, extraInTemplate, shortRunID(runID))
}

func (e *Engine) validateWorkers(runID string, stages []store.StageRun, remote bool) error {
	reg := e.registryForRun(remote)
	for _, sr := range stages {
		if builtinWorkers[sr.Worker] || sr.Worker == "" {
			continue
		}
		if reg == nil {
			return fmt.Errorf("worker registry is not configured for run %s", shortRunID(runID))
		}
		if _, ok := reg.Get(sr.Worker); !ok {
			return fmt.Errorf(
				"worker %q is no longer configured for run %s\nadd it back to shuttle.yaml workers:, or retry with a different agent:\n  shuttle retry %s --agent <name>",
				sr.Worker, shortRunID(runID), shortRunID(runID))
		}
	}
	return nil
}

func shortRunID(id string) string {
	if len(id) >= 8 {
		return id[:8]
	}
	return id
}

func recoveryStamp(ts time.Time) string { return ts.UTC().Format("20060102T150405Z") }

func archiveStageArtifacts(runDir string, stageIDs []string, ts time.Time) error {
	base := filepath.Join(runDir, ".recovery", recoveryStamp(ts))
	for _, id := range stageIDs {
		dst := filepath.Join(base, id)
		sources := []string{
			filepath.Join(runDir, "logs", id+".log"),
			filepath.Join(runDir, "artifacts", id), // dir or legacy file
		}
		for _, src := range sources {
			if _, err := os.Stat(src); err != nil {
				continue // missing is fine
			}
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return fmt.Errorf("mkdir recovery %s: %w", dst, err)
			}
			target := filepath.Join(dst, filepath.Base(src))
			if err := os.Rename(src, target); err != nil {
				if err := copyTree(src, target); err != nil {
					return fmt.Errorf("archive %s: %w", src, err)
				}
				_ = os.RemoveAll(src)
			}
		}
	}
	return nil
}

// RetryParams contains options for RetryRun.
type RetryParams struct {
	Agent string
	Model string
	Force bool
}

// RetryResult is returned by RetryRun with new run id and any git warnings.
type RetryResult struct {
	RunID    string
	Warnings []string
}

// copyTree copies a file or directory tree (cross-device rename fallback).
func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, info.Mode())
	}
	if err := os.MkdirAll(dst, info.Mode()); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// ResumePrepare resets a failed or cancelled run to the resume point (earliest
// stage in template order that is failed/cancelled/rejected, or the first
// skipped stage when the run was cancelled), archives artifacts, and sets
// status to running. It does not drive the pipeline.
func (e *Engine) ResumePrepare(ctx context.Context, runID string) error {
	run, err := e.Store.GetRun(runID)
	if err != nil {
		return err
	}
	if run.Status != store.RunStatusFailed && run.Status != store.RunStatusCancelled {
		return fmt.Errorf("run %s status is %s, cannot resume (want failed or cancelled)", shortRunID(runID), run.Status)
	}
	if err := e.EnsurePipeline(runID); err != nil {
		return err
	}
	e.mu.Lock()
	pl := e.pipelines[runID]
	e.mu.Unlock()
	if pl == nil {
		return fmt.Errorf("pipeline not loaded for run %s", shortRunID(runID))
	}
	stages, err := e.Store.GetStageRuns(runID)
	if err != nil {
		return err
	}
	if err := e.validateTemplate(runID, pl, stages); err != nil {
		return err
	}
	if err := e.validateWorkers(runID, stages, run.Remote); err != nil {
		return err
	}

	byID := make(map[string]store.StageRun, len(stages))
	for _, sr := range stages {
		byID[sr.StageID] = sr
	}

	candidateDrifted, err := e.prepareRunWorkspace(ctx, &run)
	if err != nil {
		return err
	}
	if candidateDrifted {
		run.CandidateSHA = ""
		run.CheckedSHA = ""
		run.ApprovedSHA = ""
		run.DeliveredSHA = ""
		if err := e.Store.UpdateRunCommits(runID, run); err != nil {
			return fmt.Errorf("invalidate stale candidate evidence: %w", err)
		}
	}

	// resume point: earliest stage (template order) in failed/cancelled/rejected,
	// or skipped only when the run was cancelled and nothing else matched.
	resumeIdx := -1
	for i, st := range pl.Stages {
		switch byID[st.ID].Status {
		case store.StageStatusFailed, store.StageStatusCancelled, store.StageStatusRejected:
			resumeIdx = i
		}
		if resumeIdx >= 0 {
			break
		}
	}
	if resumeIdx == -1 && run.Status == store.RunStatusCancelled {
		for i, st := range pl.Stages {
			if byID[st.ID].Status == store.StageStatusSkipped {
				resumeIdx = i
				break
			}
		}
	}
	if resumeIdx == -1 {
		return fmt.Errorf("run %s has no stage to resume", shortRunID(runID))
	}
	if candidateDrifted {
		resumeIdx = 0
		for i, stage := range pl.Stages {
			if stage.ID == "implement" {
				resumeIdx = i
				break
			}
		}
	}

	// stages to reset: resume point + all downstream (template order)
	var resetIDs []string
	var updates []store.StageRun
	for i := resumeIdx; i < len(pl.Stages); i++ {
		sr := byID[pl.Stages[i].ID]
		resetIDs = append(resetIDs, sr.StageID)
		if i == resumeIdx {
			sr.Status = store.StageStatusReady
		} else {
			sr.Status = store.StageStatusPending
		}
		sr.Attempt = 0
		sr.Summary = nil
		sr.LogPath = nil
		updates = append(updates, sr)
	}

	// filesystem first (archive), then DB transaction
	if err := archiveStageArtifacts(run.RunDir, resetIDs, time.Now().UTC()); err != nil {
		return fmt.Errorf("archive on resume: %w", err)
	}
	if err := e.Store.ResetStages(updates); err != nil {
		return err
	}
	if err := e.Store.UpdateRunStatus(runID, store.RunStatusRunning); err != nil {
		return err
	}
	// refresh cached pipeline/runOpts already done by EnsurePipeline
	return nil
}

func (e *Engine) prepareRunWorkspace(ctx context.Context, run *store.Run) (bool, error) {
	if run.WorktreePath == "" {
		return false, nil
	}
	repoPath := run.RepoPath
	if repoPath == "" {
		repoPath = run.CWD
	}
	branch := run.ReservedBranch
	if branch == "" {
		var err error
		branch, err = issue.ResolveBranch(run.IssueRef, run.ID, run.ParentRunID, func(id string) (string, string, string, error) {
			parent, err := e.Store.GetRun(id)
			if err != nil {
				return "", "", "", err
			}
			return parent.IssueRef, parent.ID, parent.ParentRunID, nil
		})
		if err != nil {
			return false, fmt.Errorf("resolve candidate branch on resume: %w", err)
		}
	}

	exists, err := WorktreePathExists(run.WorktreePath)
	if err != nil {
		return false, fmt.Errorf("inspect saved run worktree: %w", err)
	}
	remoteSHA, found := "", false
	if run.CandidateSHA != "" {
		if run.DeliveryMode == "branch" || run.DeliveryMode == "patch" {
			remoteSHA, found = run.CandidateSHA, true
		} else {
			remoteSHA, found, err = getRemoteBranchCommit(repoPath, branch)
			if err != nil {
				return false, fmt.Errorf("check candidate branch on resume: %w", err)
			}
		}
	}
	candidateDrifted := run.CandidateSHA != "" && (!found || remoteSHA != run.CandidateSHA)
	if exists && run.CandidateSHA != "" && !candidateDrifted {
		if err := verifyRunCandidate(*run, branch); err != nil {
			candidateDrifted = true
		}
	}
	if exists && !candidateDrifted {
		return false, nil
	}

	baseSHA := run.BaseSHA
	if run.CandidateSHA != "" && found && remoteSHA == run.CandidateSHA {
		baseSHA = remoteSHA
	}
	if baseSHA == "" {
		baseSHA, err = getHeadCommit(repoPath)
		if err != nil {
			return false, fmt.Errorf("recover run worktree base: %w", err)
		}
	}
	worktreePath := run.WorktreePath
	if exists {
		stamp := time.Now().UTC().Format("20060102T150405.000000000")
		worktreePath += "-resume-" + stamp
	} else {
		manager := e.worktreeManager()
		if err := manager.Prune(ctx, repoPath); err != nil {
			return false, fmt.Errorf("prune missing worktree metadata: %w", err)
		}
	}
	if err := e.worktreeManager().Add(ctx, repoPath, worktreePath, baseSHA); err != nil {
		return false, fmt.Errorf("recreate run worktree: %w", err)
	}
	run.CWD = worktreePath
	run.WorktreePath = worktreePath
	if err := e.Store.UpdateRunWorkspace(run.ID, run.CWD, run.WorktreePath); err != nil {
		return false, fmt.Errorf("persist recovered worktree path: %w", err)
	}
	return candidateDrifted, nil
}

func (e *Engine) worktreeManager() *WorktreeManager {
	if e.Worktrees != nil {
		return e.Worktrees
	}
	return NewWorktreeManager()
}

// ResumeRun prepares a failed/cancelled run then drives until block or done.
func (e *Engine) ResumeRun(ctx context.Context, runID string) error {
	if err := e.ResumePrepare(ctx, runID); err != nil {
		return err
	}
	return e.RunUntilBlockOrDone(ctx, runID)
}

// RetryPrepare creates a new run reusing a parent's spec and honoring overrides.
// It does not drive the new run.
func (e *Engine) RetryPrepare(ctx context.Context, runID string, p RetryParams) (RetryResult, error) {
	parent, err := e.Store.GetRun(runID)
	if err != nil {
		return RetryResult{}, err
	}
	switch parent.Status {
	case store.RunStatusFailed, store.RunStatusCancelled:
		// ok
	case store.RunStatusSucceeded:
		if !p.Force {
			return RetryResult{}, fmt.Errorf("run %s succeeded; use --force to retry", shortRunID(runID))
		}
	default:
		return RetryResult{}, fmt.Errorf("run %s status is %s, cannot retry", shortRunID(runID), parent.Status)
	}

	specPath := filepath.Join(parent.RunDir, "inputs", "spec.md")
	if _, err := os.Stat(specPath); err != nil {
		return RetryResult{}, fmt.Errorf("run %s has no spec to retry (%s)", shortRunID(runID), specPath)
	}

	agent := parent.Agent
	if p.Agent != "" {
		agent = p.Agent
	}
	model := parent.Model
	if p.Model != "" {
		model = p.Model
	}

	if e.TemplateLoader == nil {
		return RetryResult{}, fmt.Errorf("no TemplateLoader configured")
	}
	pl, err := e.TemplateLoader(parent.TemplateID)
	if err != nil {
		return RetryResult{}, fmt.Errorf("load template %q: %w", parent.TemplateID, err)
	}

	// validate template/stages against DB
	stages, err := e.Store.GetStageRuns(runID)
	if err != nil {
		return RetryResult{}, err
	}
	if err := e.validateTemplate(runID, pl, stages); err != nil {
		return RetryResult{}, err
	}
	if err := e.validateWorkers(runID, stages, parent.Remote); err != nil {
		return RetryResult{}, err
	}

	// explicit worker validation for overridden/resolved agent
	if agent != "" && !builtinWorkers[agent] {
		reg := e.registryForRun(parent.Remote)
		if reg == nil {
			return RetryResult{}, fmt.Errorf("worker registry is not configured for retry")
		}
		if _, ok := reg.Get(agent); !ok {
			return RetryResult{}, fmt.Errorf("worker %q not configured; retry with --agent <name>", agent)
		}
	}

	localRetryBranch := ""
	if (parent.DeliveryMode == "branch" || parent.DeliveryMode == "patch") && parent.CandidateSHA != "" {
		branch, err := issue.ResolveBranch(parent.IssueRef, parent.ID, parent.ParentRunID, func(id string) (string, string, string, error) {
			ancestor, err := e.Store.GetRun(id)
			if err != nil {
				return "", "", "", err
			}
			return ancestor.IssueRef, ancestor.ID, ancestor.ParentRunID, nil
		})
		if err != nil {
			return RetryResult{}, fmt.Errorf("resolve local retry branch: %w", err)
		}
		if err := verifyLocalCandidate(parent.CWD, branch, parent.CandidateSHA); err != nil {
			return RetryResult{}, fmt.Errorf("cannot retry local delivery while parent worktree is not clean at its candidate: %w", err)
		}
		if _, err := runGitWorktreeCommand(ctx, parent.CWD, "checkout", "--detach", parent.CandidateSHA); err != nil {
			return RetryResult{}, fmt.Errorf("detach parent worktree before local retry: %w", err)
		}
		localRetryBranch = branch
	}

	newID, err := e.StartRun(ctx, StartParams{
		TemplateID:   parent.TemplateID,
		Pipeline:     pl,
		CWD:          retryRepoPath(parent),
		SpecPath:     specPath,
		Agent:        agent,
		Model:        model,
		IssueRef:     parent.IssueRef,
		ParentRunID:  parent.ID,
		Remote:       parent.Remote,
		DeliveryMode: parent.DeliveryMode,
		BaseSHA:      parent.BaseSHA,
		WorkspaceSHA: parent.CandidateSHA,
	})
	if err != nil {
		if localRetryBranch != "" {
			if _, restoreErr := runGitWorktreeCommand(context.Background(), parent.CWD, "checkout", localRetryBranch); restoreErr != nil {
				return RetryResult{}, fmt.Errorf("%w; also failed to restore parent branch %s: %v", err, localRetryBranch, restoreErr)
			}
			if verifyErr := verifyLocalCandidate(parent.CWD, localRetryBranch, parent.CandidateSHA); verifyErr != nil {
				return RetryResult{}, fmt.Errorf("%w; restored parent branch %s but candidate verification failed: %v", err, localRetryBranch, verifyErr)
			}
		}
		return RetryResult{}, err
	}
	warnings := e.StartWarnings(newID)
	if parent.TemplateID == "sdlc" || parent.TemplateID == "sdlc-headless" {
		warnings = append(warnings, "retry starts a new run; plan/design artifacts are not copied from the parent run")
	}
	return RetryResult{RunID: newID, Warnings: warnings}, nil
}

func retryRepoPath(run store.Run) string {
	if run.RepoPath != "" {
		return run.RepoPath
	}
	return run.CWD
}

// RetryRun prepares a new run from a parent then drives until block or done.
func (e *Engine) RetryRun(ctx context.Context, runID string, p RetryParams) (RetryResult, error) {
	res, err := e.RetryPrepare(ctx, runID, p)
	if err != nil {
		return res, err
	}
	if err := e.RunUntilBlockOrDone(ctx, res.RunID); err != nil {
		return res, err
	}
	return res, nil
}
