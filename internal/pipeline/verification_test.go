package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
)

func TestInspectVerificationDiffReportsTestProtectedAndLimits(t *testing.T) {
	repoPath, baseSHA := initWorktreeTestRepo(t)
	candidateSHA := createVerificationCandidate(t, repoPath, baseSHA, map[string]string{
		"internal/auth/token.go":      "package auth\n\nconst token = \"candidate\"\n",
		"internal/auth/token_test.go": "package auth\n\nfunc TestToken() {}\n",
	})
	diff := inspectVerificationDiff(repoPath, baseSHA, candidateSHA, config.VerificationConfig{
		ProtectedPaths: []string{"internal/auth/**"}, MaxChangedFiles: 1, MaxDiffLines: 2,
	})
	if !diff.Available || diff.ChangedFiles != 2 || diff.ChangedLines == 0 {
		t.Fatalf("diff summary=%+v", diff)
	}
	if len(diff.TestPaths) != 1 || diff.TestPaths[0] != "internal/auth/token_test.go" {
		t.Fatalf("test paths=%v", diff.TestPaths)
	}
	if !diff.ProtectedViolation || len(diff.ProtectedPaths) != 2 || !diff.LimitsExceeded {
		t.Fatalf("policy evidence=%+v", diff)
	}
}

func TestNamedCheckBaselineRegressionBlocksDelivery(t *testing.T) {
	repoPath, _ := initWorktreeTestRepo(t)
	eng, _ := newTestEngine(t, nil)
	eng.Registry.Register("local-commit", localCommitWorker{t: t})
	eng.Cfg.Verification = config.VerificationConfig{
		CompareBase: true,
		Checks:      []config.VerificationCheck{{Name: "candidate-only", Command: []string{"/bin/sh", "-c", "test ! -f local-change.txt"}}},
	}
	pl := &Pipeline{ID: "verification-regression", Stages: []Stage{
		{ID: "implement", Worker: "local-commit"},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
		{ID: "open_pr", Worker: "shell", DependsOn: []string{"test"}},
	}}
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: repoPath, IssueRef: "acme/widget#44", DeliveryMode: "branch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed || run.DeliveredSHA != "" {
		t.Fatalf("run status=%s delivered=%q, want failed and not delivered", run.Status, run.DeliveredSHA)
	}
	results, err := eng.Store.ListVerificationResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Phase != "base" || results[0].Outcome != "passed" || results[1].Phase != "candidate" || results[1].Outcome != "failed" || results[1].Classification != "new_regression" || results[1].ExitCode == nil || *results[1].ExitCode == 0 {
		t.Fatalf("verification results=%+v", results)
	}
	diff, err := eng.Store.GetVerificationDiff(runID)
	if err != nil {
		t.Fatal(err)
	}
	if !diff.Available || diff.BaseSHA != run.BaseSHA || diff.CandidateSHA != run.CandidateSHA {
		t.Fatalf("persisted diff=%+v run=%+v", diff, run)
	}
}

func TestOptionalVerificationFailureDoesNotBlockDelivery(t *testing.T) {
	repoPath, _ := initWorktreeTestRepo(t)
	eng, _ := newTestEngine(t, nil)
	eng.Registry.Register("local-commit", localCommitWorker{t: t})
	eng.Cfg.Verification.Checks = []config.VerificationCheck{
		{Name: "required", Command: []string{"true"}},
		{Name: "optional", Command: []string{"false"}, Policy: config.CheckPolicyOptional},
	}
	pl := &Pipeline{ID: "verification-optional", Stages: []Stage{
		{ID: "implement", Worker: "local-commit"},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
		{ID: "open_pr", Worker: "shell", DependsOn: []string{"test"}},
	}}
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: repoPath, IssueRef: "acme/widget#45", DeliveryMode: "branch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusSucceeded || run.DeliveredSHA != run.CandidateSHA {
		t.Fatalf("run status=%s candidate=%s delivered=%s", run.Status, run.CandidateSHA, run.DeliveredSHA)
	}
	results, err := eng.Store.ListVerificationResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]store.VerificationResult, len(results))
	for _, result := range results {
		byName[result.CheckName] = result
	}
	if len(results) != 2 || byName["required"].Outcome != "passed" || byName["optional"].Outcome != "failed" {
		t.Fatalf("verification results=%+v", results)
	}
}

func TestPreexistingFailureCanBeAllowedExplicitly(t *testing.T) {
	repoPath, _ := initWorktreeTestRepo(t)
	eng, _ := newTestEngine(t, nil)
	eng.Registry.Register("local-commit", localCommitWorker{t: t})
	eng.Cfg.Verification = config.VerificationConfig{
		CompareBase:              true,
		AllowPreexistingFailures: true,
		Checks:                   []config.VerificationCheck{{Name: "known-failure", Command: []string{"false"}}},
	}
	pl := &Pipeline{ID: "verification-preexisting", Stages: []Stage{
		{ID: "implement", Worker: "local-commit"},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
		{ID: "open_pr", Worker: "shell", DependsOn: []string{"test"}},
	}}
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: repoPath, IssueRef: "acme/widget#46", DeliveryMode: "branch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusSucceeded || run.DeliveredSHA != run.CandidateSHA {
		t.Fatalf("run status=%s candidate=%s delivered=%s", run.Status, run.CandidateSHA, run.DeliveredSHA)
	}
	results, err := eng.Store.ListVerificationResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Outcome != "failed" || results[1].Outcome != "failed" || results[1].Classification != "preexisting_failure" {
		t.Fatalf("verification results=%+v", results)
	}
}

func TestUnavailableRequiredBaselineBlocksOtherwisePassingCheck(t *testing.T) {
	repoPath, baseSHA := initWorktreeTestRepo(t)
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.Verification = config.VerificationConfig{
		CompareBase: true,
		Checks:      []config.VerificationCheck{{Name: "unit", Command: []string{"true"}}},
	}
	run := store.Run{
		ID: "baseline-unavailable", RepoPath: repoPath, RunDir: dir, CWD: repoPath,
		BaseSHA: "missing-base-commit", CandidateSHA: baseSHA,
	}
	if err := eng.Store.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	result, err := eng.runVerificationStage(context.Background(), run, "verification-baseline-unavailable", nil, RenderContext{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != worker.StatusFailed {
		t.Fatalf("status=%s summary=%q, want failed required evidence", result.Status, result.Summary)
	}
	results, err := eng.Store.ListVerificationResults(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Phase != "base" || results[0].Outcome != "unavailable" || results[1].Outcome != "passed" || results[1].Classification != "baseline_unavailable" {
		t.Fatalf("verification results=%+v", results)
	}
}

func TestNamedCheckRendersAgainstEachPhaseWorktree(t *testing.T) {
	repoPath, baseSHA := initWorktreeTestRepo(t)
	eng, dir := newTestEngine(t, nil)
	staleBaselinePath := filepath.Join(dir, "verification", "base")
	if err := os.MkdirAll(filepath.Dir(staleBaselinePath), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTestCommand(t, repoPath, "worktree", "add", "--detach", staleBaselinePath, baseSHA)
	eng.Cfg.Verification = config.VerificationConfig{
		CompareBase: true,
		Checks:      []config.VerificationCheck{{Name: "cwd", Command: []string{"printf", "%s", "{{.Cwd}}"}}},
	}
	run := store.Run{ID: "phase-cwd", RepoPath: repoPath, RunDir: dir, CWD: repoPath, BaseSHA: baseSHA, CandidateSHA: baseSHA}
	if err := eng.Store.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	result, err := eng.runVerificationStage(context.Background(), run, "verification-cwd", nil, RenderContext{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != worker.StatusSucceeded {
		t.Fatalf("status=%s summary=%q", result.Status, result.Summary)
	}
	results, err := eng.Store.ListVerificationResults(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Command[2] == results[1].Command[2] || results[0].Command[2] == repoPath || results[1].Command[2] != repoPath {
		t.Fatalf("commands were not rendered for separate worktrees: %+v", results)
	}
	if exists, err := WorktreePathExists(staleBaselinePath); err != nil || exists {
		t.Fatalf("baseline worktree remains after recovery and check: exists=%t err=%v", exists, err)
	}
}

func TestRequiredVerificationTimeoutIsRecorded(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	shell, ok := eng.Registry.Get("shell")
	if !ok {
		t.Fatal("shell worker missing")
	}
	check := config.VerificationCheck{Name: "slow", Command: []string{"/bin/sh", "-c", "sleep 1"}, Policy: config.CheckPolicyRequired, Timeout: 10 * time.Millisecond}
	result := eng.executeVerificationCheck(context.Background(), shell, store.Run{ID: "run", CWD: dir, RepoPath: dir, RunDir: dir}, "branch", check, RenderContext{}, dir, "candidate", false, false)
	if result.Outcome != "timed_out" || result.DurationMS > 500 || !strings.Contains(result.Detail, "timeout") {
		t.Fatalf("verification result=%+v", result)
	}
}

func TestSkippedRequiredVerificationIsPersistedAndBlocksHeadlessRun(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{"implement": {Status: worker.StatusSucceeded, Summary: "implemented"}})
	pl := &Pipeline{ID: "custom-headless", Stages: []Stage{
		{ID: "implement", Worker: "fake"},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
	}}
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed {
		t.Fatalf("run status=%s, want failed", run.Status)
	}
	results, err := eng.Store.ListVerificationResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].CheckName != "test" || results[0].Outcome != "skipped" || results[0].Classification != "skipped" {
		t.Fatalf("verification results=%+v", results)
	}
}

func TestVerificationClassificationHandlesBaselineStates(t *testing.T) {
	check := config.VerificationCheck{Name: "unit", Policy: config.CheckPolicyRequired}
	base := store.VerificationResult{Outcome: "failed"}
	for _, tc := range []struct {
		name      string
		candidate store.VerificationResult
		base      store.VerificationResult
		cfg       config.VerificationConfig
		want      string
	}{
		{name: "preexisting failure", candidate: store.VerificationResult{Outcome: "failed"}, base: base, cfg: config.VerificationConfig{CompareBase: true}, want: "preexisting_failure"},
		{name: "fixed baseline failure", candidate: store.VerificationResult{Outcome: "passed"}, base: base, cfg: config.VerificationConfig{CompareBase: true}, want: "passed"},
		{name: "unavailable baseline", candidate: store.VerificationResult{Outcome: "passed"}, base: store.VerificationResult{Outcome: "unavailable"}, cfg: config.VerificationConfig{CompareBase: true}, want: "baseline_unavailable"},
		{name: "timed out baseline is not preexisting failure", candidate: store.VerificationResult{Outcome: "failed"}, base: store.VerificationResult{Outcome: "timed_out"}, cfg: config.VerificationConfig{CompareBase: true, AllowPreexistingFailures: true}, want: "baseline_unavailable"},
		{name: "candidate failure without baseline", candidate: store.VerificationResult{Outcome: "failed"}, cfg: config.VerificationConfig{}, want: "candidate_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyVerification(check, tc.candidate, tc.base, tc.cfg); got != tc.want {
				t.Fatalf("classification=%q, want %q", got, tc.want)
			}
		})
	}
}

func createVerificationCandidate(t *testing.T, repoPath, baseSHA string, files map[string]string) string {
	t.Helper()
	worktree := filepath.Join(t.TempDir(), "candidate")
	runGitTestCommand(t, repoPath, "worktree", "add", "--detach", worktree, baseSHA)
	t.Cleanup(func() {
		_, _ = runGitWorktreeCommand(context.Background(), repoPath, "worktree", "remove", "--force", worktree)
	})
	runGitTestCommand(t, worktree, "checkout", "-B", "candidate-verification")
	for name, body := range files {
		file := filepath.Join(worktree, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGitTestCommand(t, worktree, "add", ".")
	runGitTestCommand(t, worktree, "-c", "user.name=Shuttle Test", "-c", "user.email=shuttle-test@example.invalid", "commit", "-m", "verification candidate")
	return strings.TrimSpace(runGitTestCommand(t, worktree, "rev-parse", "HEAD"))
}
