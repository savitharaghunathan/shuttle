package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
)

func (e *Engine) runVerificationStage(ctx context.Context, run store.Run, branch string, renderedCommand []string, renderCtx RenderContext, network bool) (result worker.Result, retErr error) {
	checks := e.Cfg.EffectiveVerificationChecks()
	namedChecks := len(e.Cfg.Verification.Checks) > 0
	if !namedChecks && len(renderedCommand) > 0 {
		checks = []config.VerificationCheck{{Name: "test", Command: renderedCommand, Policy: config.CheckPolicyRequired}}
	}
	if len(checks) == 0 {
		return worker.Result{}, fmt.Errorf("verification stage has no configured checks")
	}
	for i := range checks {
		if checks[i].Policy == "" {
			checks[i].Policy = config.CheckPolicyRequired
		}
	}

	diff := inspectVerificationDiff(run.RepoPath, run.BaseSHA, run.CandidateSHA, e.Cfg.Verification)
	if err := e.Store.SaveVerificationDiff(store.VerificationDiff{RunID: run.ID, BaseSHA: diff.BaseSHA, CandidateSHA: diff.CandidateSHA, Available: diff.Available, Detail: diff.Detail, ChangedPaths: diff.ChangedPaths, TestPaths: diff.TestPaths, ProtectedPaths: diff.ProtectedPaths, ChangedFiles: diff.ChangedFiles, ChangedLines: diff.ChangedLines, MaxChangedFiles: diff.MaxChangedFiles, MaxDiffLines: diff.MaxDiffLines, ProtectedViolation: diff.ProtectedViolation, LimitsExceeded: diff.LimitsExceeded}); err != nil {
		return worker.Result{Status: worker.StatusFailed}, err
	}
	policyConfigured := len(e.Cfg.Verification.ProtectedPaths) > 0 || e.Cfg.Verification.MaxChangedFiles > 0 || e.Cfg.Verification.MaxDiffLines > 0
	if !diff.Available && policyConfigured {
		return worker.Result{Status: worker.StatusFailed, Summary: "verification diff evidence unavailable: " + diff.Detail}, nil
	}
	if diff.ProtectedViolation || diff.LimitsExceeded {
		return worker.Result{Status: worker.StatusFailed, Summary: verificationDiffSummary(diff) + "\nverification policy failed"}, nil
	}

	var baselinePath string
	var baselineUnavailable string
	if e.Cfg.Verification.CompareBase {
		if run.BaseSHA == "" || run.RepoPath == "" || !isGitRepo(run.RepoPath) {
			baselineUnavailable = "pinned base worktree is unavailable"
		} else {
			baselinePath = filepath.Join(run.RunDir, "verification", "base")
			manager := e.Worktrees
			if manager == nil {
				manager = NewWorktreeManager()
			}
			if exists, err := WorktreePathExists(baselinePath); err != nil {
				baselineUnavailable = err.Error()
				baselinePath = ""
			} else if exists {
				if err := manager.Remove(ctx, run.RepoPath, baselinePath); err != nil {
					baselineUnavailable = fmt.Sprintf("remove stale baseline worktree: %v", err)
					baselinePath = ""
				}
			}
			if baselinePath == "" {
				// Keep the removal failure as structured baseline evidence below.
			} else if err := manager.Add(ctx, run.RepoPath, baselinePath, run.BaseSHA); err != nil {
				baselineUnavailable = err.Error()
				baselinePath = ""
			} else {
				defer func() {
					if err := removeVerificationWorktree(run.RepoPath, run.RunDir, baselinePath); err != nil {
						result.Status = worker.StatusFailed
						result.Summary += "\nbaseline worktree cleanup failed: " + err.Error()
						retErr = errors.Join(retErr, fmt.Errorf("cleanup verification baseline: %w", err))
					}
				}()
			}
		}
	}

	shell, ok := e.Registry.Get("shell")
	if !ok {
		return worker.Result{Status: worker.StatusFailed}, fmt.Errorf("shell worker is not registered for verification checks")
	}
	requiredFailed := false
	summaries := []string{verificationDiffSummary(diff)}
	for _, check := range checks {
		var baseResult store.VerificationResult
		if e.Cfg.Verification.CompareBase {
			if baselinePath == "" {
				baseResult = store.VerificationResult{RunID: run.ID, CheckName: check.Name, Phase: "base", SHA: run.BaseSHA, Command: check.Command, Outcome: "unavailable", Detail: baselineUnavailable}
			} else {
				baseResult = e.executeVerificationCheck(ctx, shell, run, branch, check, renderCtx, baselinePath, "base", network, namedChecks)
			}
			if err := e.Store.SaveVerificationResult(baseResult); err != nil {
				return worker.Result{Status: worker.StatusFailed}, err
			}
		}

		candidate := e.executeVerificationCheck(ctx, shell, run, branch, check, renderCtx, run.CWD, "candidate", network, namedChecks)
		candidate.Classification = classifyVerification(check, candidate, baseResult, e.Cfg.Verification)
		if err := e.Store.SaveVerificationResult(candidate); err != nil {
			return worker.Result{Status: worker.StatusFailed}, err
		}
		passed := candidate.Outcome == "passed" && (!e.Cfg.Verification.CompareBase || candidate.Classification != "baseline_unavailable")
		if e.Cfg.Verification.CompareBase && candidate.Outcome == "failed" && baseResult.Outcome == "failed" && e.Cfg.Verification.AllowPreexistingFailures {
			passed = true
		}
		if check.Policy == config.CheckPolicyRequired && !passed {
			requiredFailed = true
		}
		line := fmt.Sprintf("%s (%s): %s", check.Name, check.Policy, candidate.Outcome)
		if candidate.Classification != "" {
			line += " [" + candidate.Classification + "]"
		}
		if e.Cfg.Verification.CompareBase {
			line += fmt.Sprintf("; base: %s", baseResult.Outcome)
		}
		if candidate.Detail != "" {
			line += " — " + candidate.Detail
		}
		summaries = append(summaries, line)
	}
	status := worker.StatusSucceeded
	if requiredFailed {
		status = worker.StatusFailed
		summaries = append(summaries, "required verification evidence failed; delivery is blocked")
	}
	return worker.Result{Status: status, Summary: strings.Join(summaries, "\n")}, nil
}

func (e *Engine) executeVerificationCheck(ctx context.Context, shell worker.Worker, run store.Run, branch string, check config.VerificationCheck, renderCtx RenderContext, workDir, phase string, network, renderCommand bool) store.VerificationResult {
	stageID := "check-" + check.Name + "-" + phase
	command := append([]string(nil), check.Command...)
	if renderCommand {
		phaseRenderCtx := renderCtx
		phaseRenderCtx.Cwd = workDir
		phaseRenderCtx.StageID = stageID
		for i, arg := range check.Command {
			rendered, err := Render(arg, phaseRenderCtx)
			if err != nil {
				return store.VerificationResult{RunID: run.ID, CheckName: check.Name, Phase: phase, SHA: verificationSHA(run, phase), Command: append([]string(nil), check.Command...), Outcome: "unavailable", Detail: fmt.Sprintf("render verification command: %v", err)}
			}
			command[i] = rendered
		}
	}
	logPath := filepath.Join(run.RunDir, "logs", stageID+".log")
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	start := time.Now()
	request := worker.Request{
		RunID: run.ID, StageID: stageID, WorkDir: workDir, RepoPath: run.RepoPath, RunDir: run.RunDir,
		Command: command, Timeout: check.Timeout, ReadOnly: true,
		Sandbox: e.Cfg.LocalSandbox, Network: network, Output: e.Progress, LogPath: logPath,
		Env: shuttleStageEnv(run.RunDir, stageID, branch), Branch: branch,
	}
	result, err := shell.Execute(ctx, request)
	entry := store.VerificationResult{RunID: run.ID, CheckName: check.Name, Phase: phase, Command: command, LogPath: logPath, DurationMS: time.Since(start).Milliseconds(), SHA: verificationSHA(run, phase)}
	entry.ExitCode = result.ExitCode
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		entry.Outcome = "timed_out"
		entry.Detail = "check exceeded its timeout"
	case err != nil:
		entry.Outcome = "unavailable"
		entry.Detail = err.Error()
	case result.Status == worker.StatusFailed:
		entry.Outcome = "failed"
		entry.Detail = strings.TrimSpace(result.Summary)
	case result.Status == worker.StatusSucceeded:
		entry.Outcome = "passed"
	default:
		entry.Outcome = "unavailable"
		entry.Detail = "worker returned no recognized result"
	}
	return entry
}

func verificationSHA(run store.Run, phase string) string {
	if phase == "base" {
		return run.BaseSHA
	}
	return run.CandidateSHA
}

func classifyVerification(check config.VerificationCheck, candidate, base store.VerificationResult, cfg config.VerificationConfig) string {
	if !cfg.CompareBase {
		if candidate.Outcome == "passed" {
			return "passed"
		}
		return "candidate_failed"
	}
	if base.Outcome != "passed" && base.Outcome != "failed" {
		return "baseline_unavailable"
	}
	if candidate.Outcome == "passed" {
		return "passed"
	}
	if base.Outcome == "passed" {
		return "new_regression"
	}
	if base.Outcome == "failed" && candidate.Outcome == "failed" {
		return "preexisting_failure"
	}
	if base.Outcome == "unavailable" {
		return "baseline_unavailable"
	}
	if check.Policy == config.CheckPolicyOptional {
		return "optional_failure"
	}
	return candidate.Outcome
}

func inspectVerificationDiff(repoPath, baseSHA, candidateSHA string, cfg config.VerificationConfig) store.VerificationDiff {
	diff := store.VerificationDiff{BaseSHA: baseSHA, CandidateSHA: candidateSHA, MaxChangedFiles: cfg.MaxChangedFiles, MaxDiffLines: cfg.MaxDiffLines}
	if repoPath == "" || baseSHA == "" || candidateSHA == "" || !isGitRepo(repoPath) {
		diff.Detail = "a Git repository with pinned base and candidate commits is required"
		return diff
	}
	pathsOut, err := exec.Command("git", "-C", repoPath, "diff", "--no-renames", "--name-only", "-z", baseSHA, candidateSHA).Output()
	if err != nil {
		diff.Detail = fmt.Sprintf("read changed paths: %v", err)
		return diff
	}
	for _, changed := range strings.Split(string(pathsOut), "\x00") {
		if changed == "" {
			continue
		}
		diff.ChangedPaths = append(diff.ChangedPaths, changed)
		if isTestPath(changed) {
			diff.TestPaths = append(diff.TestPaths, changed)
		}
		for _, pattern := range cfg.ProtectedPaths {
			if pathGlobMatch(pattern, changed) {
				diff.ProtectedPaths = append(diff.ProtectedPaths, changed)
				break
			}
		}
	}
	numstat, err := exec.Command("git", "-C", repoPath, "diff", "--no-renames", "--numstat", "-z", baseSHA, candidateSHA).Output()
	if err != nil {
		diff.Detail = fmt.Sprintf("read diff size: %v", err)
		return diff
	}
	for _, entry := range strings.Split(string(numstat), "\x00") {
		if entry == "" {
			continue
		}
		fields := strings.SplitN(entry, "\t", 3)
		if len(fields) < 2 {
			continue
		}
		added, addErr := strconv.Atoi(fields[0])
		deleted, deleteErr := strconv.Atoi(fields[1])
		if addErr == nil && deleteErr == nil {
			diff.ChangedLines += added + deleted
		}
	}
	diff.Available = true
	diff.ChangedFiles = len(diff.ChangedPaths)
	diff.ProtectedViolation = len(diff.ProtectedPaths) > 0
	diff.LimitsExceeded = cfg.MaxChangedFiles > 0 && diff.ChangedFiles > cfg.MaxChangedFiles || cfg.MaxDiffLines > 0 && diff.ChangedLines > cfg.MaxDiffLines
	return diff
}

func pathGlobMatch(pattern, file string) bool {
	patterns := strings.Split(filepath.ToSlash(pattern), "/")
	parts := strings.Split(filepath.ToSlash(file), "/")
	var match func(int, int) bool
	match = func(pi, fi int) bool {
		if pi == len(patterns) {
			return fi == len(parts)
		}
		if patterns[pi] == "**" {
			for next := fi; next <= len(parts); next++ {
				if match(pi+1, next) {
					return true
				}
			}
			return false
		}
		if fi == len(parts) {
			return false
		}
		ok, err := path.Match(patterns[pi], parts[fi])
		return err == nil && ok && match(pi+1, fi+1)
	}
	return match(0, 0)
}

func isTestPath(file string) bool {
	lower := strings.ToLower(filepath.ToSlash(file))
	base := path.Base(lower)
	if strings.HasPrefix(base, "test") || strings.HasPrefix(base, "spec") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.HasSuffix(base, "_test.go") {
		return true
	}
	for _, segment := range strings.Split(lower, "/") {
		if segment == "test" || segment == "tests" || segment == "spec" || segment == "specs" {
			return true
		}
	}
	return false
}

func verificationDiffSummary(diff store.VerificationDiff) string {
	if !diff.Available {
		return "diff: unavailable (" + diff.Detail + ")"
	}
	return fmt.Sprintf("diff: %d files, %d lines; test-like files: %d; protected paths: %d", diff.ChangedFiles, diff.ChangedLines, len(diff.TestPaths), len(diff.ProtectedPaths))
}

func removeVerificationWorktree(repoPath, runDir, worktreePath string) error {
	rel, err := filepath.Rel(runDir, worktreePath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("verification worktree path %s is outside run directory %s", worktreePath, runDir)
	}
	output, err := runGitWorktreeCommand(context.Background(), repoPath, "worktree", "remove", "--force", worktreePath)
	if err != nil {
		return fmt.Errorf("remove verification worktree %s: %w: %s", worktreePath, err, strings.TrimSpace(string(output)))
	}
	return nil
}
