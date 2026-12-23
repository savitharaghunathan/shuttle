package store_test

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/store"
)

func TestCreateAndGetRun(t *testing.T) {
	s := openTempStore(t)

	run := store.Run{
		ID:         "run-1",
		TemplateID: "template-1",
		Status:     store.RunStatusPending,
		CWD:        "/repo",
		RunDir:     "/repo/.shuttle/runs/run-1",
	}
	if err := s.CreateRun(run); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetRun("run-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != run.ID {
		t.Fatalf("ID=%q want %q", got.ID, run.ID)
	}
	if got.TemplateID != run.TemplateID {
		t.Fatalf("TemplateID=%q want %q", got.TemplateID, run.TemplateID)
	}
	if got.Status != store.RunStatusPending {
		t.Fatalf("Status=%q want %q", got.Status, store.RunStatusPending)
	}
	if got.CWD != run.CWD {
		t.Fatalf("CWD=%q want %q", got.CWD, run.CWD)
	}
	if got.RunDir != run.RunDir {
		t.Fatalf("RunDir=%q want %q", got.RunDir, run.RunDir)
	}
	if got.DeliveryMode != "pr" {
		t.Fatalf("DeliveryMode=%q want pr", got.DeliveryMode)
	}
	if got.CreatedAt.IsZero() {
		t.Fatal("CreatedAt is zero")
	}
	if got.UpdatedAt.IsZero() {
		t.Fatal("UpdatedAt is zero")
	}
}

func TestVerificationEvidenceRoundTrips(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRun(store.Run{ID: "verify-run", TemplateID: "pr-factory", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/repo/.shuttle/runs/verify-run"}); err != nil {
		t.Fatal(err)
	}
	exitCode := 1
	result := store.VerificationResult{
		RunID:          "verify-run",
		CheckName:      "unit",
		Phase:          "candidate",
		SHA:            "candidate-sha",
		Command:        []string{"go", "test", "./..."},
		Outcome:        "failed",
		Classification: "new_regression",
		DurationMS:     1234,
		ExitCode:       &exitCode,
		LogPath:        "/run/logs/unit-candidate.log",
		Detail:         "test package failed",
	}
	if err := s.SaveVerificationResult(result); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveVerificationResult(store.VerificationResult{
		RunID: "verify-run", CheckName: "unit", Phase: "base", SHA: "base-sha",
		Command: []string{"go", "test", "./..."}, Outcome: "failed", DurationMS: 900,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListVerificationResults("verify-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("verification results=%+v, want candidate and base", got)
	}
	if got[0].Phase != "base" || got[0].SHA != "base-sha" || got[0].ExitCode != nil {
		t.Fatalf("base result=%+v", got[0])
	}
	if got[1].Phase != "candidate" || got[1].SHA != result.SHA || !reflect.DeepEqual(got[1].Command, result.Command) || got[1].Outcome != result.Outcome || got[1].Classification != result.Classification || got[1].DurationMS != result.DurationMS || got[1].ExitCode == nil || *got[1].ExitCode != exitCode || got[1].LogPath != result.LogPath || got[1].Detail != result.Detail {
		t.Fatalf("candidate result=%+v, want %+v", got[1], result)
	}

	diff := store.VerificationDiff{
		RunID: "verify-run", BaseSHA: "base-sha", CandidateSHA: "candidate-sha", Available: true, Detail: "diff inspected",
		ChangedPaths: []string{"internal/auth/token.go", "internal/auth/token_test.go"},
		TestPaths:    []string{"internal/auth/token_test.go"}, ProtectedPaths: []string{"internal/auth/token.go"},
		ChangedFiles: 2, ChangedLines: 10, MaxChangedFiles: 5, MaxDiffLines: 20, ProtectedViolation: true,
	}
	if err := s.SaveVerificationDiff(diff); err != nil {
		t.Fatal(err)
	}
	gotDiff, err := s.GetVerificationDiff("verify-run")
	if err != nil {
		t.Fatal(err)
	}
	if gotDiff.RunID != diff.RunID || gotDiff.BaseSHA != diff.BaseSHA || gotDiff.CandidateSHA != diff.CandidateSHA || !gotDiff.Available || gotDiff.Detail != diff.Detail || !reflect.DeepEqual(gotDiff.ChangedPaths, diff.ChangedPaths) || !reflect.DeepEqual(gotDiff.TestPaths, diff.TestPaths) || !reflect.DeepEqual(gotDiff.ProtectedPaths, diff.ProtectedPaths) || gotDiff.ChangedFiles != diff.ChangedFiles || gotDiff.ChangedLines != diff.ChangedLines || !gotDiff.ProtectedViolation {
		t.Fatalf("verification diff=%+v, want %+v", gotDiff, diff)
	}
}

func TestBudgetInvocationReservationIsAtomic(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRun(store.Run{ID: "budget-root", TemplateID: "test", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/run", BudgetGroupID: "budget-root", BudgetMaxInvocations: 1}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- s.BeginWorkerAttempt("budget-root", store.WorkerAttempt{ID: fmt.Sprintf("invocation-%d", i), RunID: "budget-root", StageID: fmt.Sprintf("stage-%d", i), Attempt: 1, Worker: "custom-agent", StartedAt: time.Now().UTC()}, true)
		}(i)
	}
	wg.Wait()
	close(errs)
	accepted := 0
	for err := range errs {
		if err == nil {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted reservations=%d want 1", accepted)
	}
	budget, err := s.GetBudgetSnapshot("budget-root")
	if err != nil {
		t.Fatal(err)
	}
	if budget.Invocations != 1 {
		t.Fatalf("invocations=%d want 1", budget.Invocations)
	}
}

func TestActiveBudgetReservationIsAtomicWithAttemptCreation(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRun(store.Run{ID: "active-root", TemplateID: "test", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/run", BudgetGroupID: "active-root", BudgetMaxActiveMS: 100}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- s.BeginWorkerAttempt("active-root", store.WorkerAttempt{ID: fmt.Sprintf("active-%d", i), RunID: "active-root", StageID: fmt.Sprintf("stage-%d", i), Attempt: 1, Worker: "shell", StartedAt: time.Now().UTC(), ReservedActiveMS: 100}, false)
		}(i)
	}
	wg.Wait()
	close(errs)
	accepted := 0
	for err := range errs {
		if err == nil {
			accepted++
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted active reservations=%d want 1", accepted)
	}
	budget, err := s.GetBudgetSnapshot("active-root")
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := s.ListWorkerAttempts("active-root")
	if err != nil {
		t.Fatal(err)
	}
	if budget.ReservedActiveMS != 100 || len(attempts) != 1 {
		t.Fatalf("budget=%+v attempts=%+v", budget, attempts)
	}
}

func TestChildRetryBudgetReservationCommitsWithChildAndRollsBackOnFailure(t *testing.T) {
	s := openTempStore(t)
	root := store.Run{ID: "budget-parent", TemplateID: "test", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/run/parent", BudgetGroupID: "budget-parent", BudgetMaxRepairs: 1}
	if err := s.CreateRun(root); err != nil {
		t.Fatal(err)
	}
	child := store.Run{ID: "budget-child", TemplateID: "test", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/run/child", ParentRunID: root.ID, BudgetGroupID: root.BudgetGroupID}
	if err := s.CreateRunAndStageRuns(child, nil); err != nil {
		t.Fatal(err)
	}
	failedChild := child
	failedChild.RunDir = "/run/duplicate"
	if err := s.CreateRunAndStageRuns(failedChild, nil); err == nil {
		t.Fatal("duplicate child creation succeeded")
	}
	budget, err := s.GetBudgetSnapshot(root.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	if budget.Repairs != 1 || budget.MaxRepairs != 1 {
		t.Fatalf("budget=%+v want one committed repair reservation", budget)
	}
	blocked := child
	blocked.ID = "budget-child-2"
	blocked.RunDir = "/run/child-2"
	if err := s.CreateRunAndStageRuns(blocked, nil); err == nil || !strings.Contains(err.Error(), "repair budget exhausted") {
		t.Fatalf("second repair error=%v, want exhausted", err)
	}
}

func TestRecoverStaleWorkerAttemptChargesElapsedTime(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRun(store.Run{ID: "stale-run", TemplateID: "test", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/run", BudgetGroupID: "stale-run", BudgetMaxActiveMS: 300000, BudgetMaxCostMicros: 1000}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateStageRuns([]store.StageRun{{ID: "stage-row", RunID: "stale-run", StageID: "implement", Worker: "custom-agent", Status: store.StageStatusRunning, Attempt: 1, Retries: 1}}); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := s.ReserveActive("stale-run", 300000); err != nil {
		t.Fatal(err)
	}
	if err := s.StartWorkerAttempt(store.WorkerAttempt{ID: "attempt-old", RunID: "stale-run", StageID: "implement", Attempt: 1, Worker: "custom-agent", EngineID: "old-engine", StartedAt: started, ReservedActiveMS: 300000, LogPath: "/run/logs/implement.log"}); err != nil {
		t.Fatal(err)
	}
	finished := started.Add(2 * time.Minute)
	if err := s.RecoverStaleWorkerAttempts("stale-run", finished); err != nil {
		t.Fatal(err)
	}
	attempts, err := s.ListWorkerAttempts("stale-run")
	if err != nil {
		t.Fatal(err)
	}
	budget, err := s.GetBudgetSnapshot("stale-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || attempts[0].Status != "interrupted" || attempts[0].ActiveMS != 120000 {
		t.Fatalf("attempts=%+v", attempts)
	}
	if budget.ActiveMS != 120000 || budget.ReservedActiveMS != 0 || budget.StopReason != "worker returned unknown estimated cost" {
		t.Fatalf("budget=%+v", budget)
	}
	stages, err := s.GetStageRuns("stale-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) != 1 || stages[0].Status != store.StageStatusReady {
		t.Fatalf("stage after interrupted attempt=%+v", stages)
	}
}

func TestWorkerHeartbeatPreventsFalseRecoveryAndOldAttemptCannotResetStage(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRun(store.Run{ID: "heartbeat-run", TemplateID: "test", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/run", BudgetGroupID: "heartbeat-run", BudgetMaxActiveMS: 600000}); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := s.CreateStageRuns([]store.StageRun{{ID: "heartbeat-stage", RunID: "heartbeat-run", StageID: "implement", Worker: "custom-agent", Status: store.StageStatusRunning, Attempt: 2, Retries: 2}}); err != nil {
		t.Fatal(err)
	}
	if err := s.StartWorkerAttempt(store.WorkerAttempt{ID: "old-attempt", RunID: "heartbeat-run", StageID: "implement", Attempt: 1, Worker: "custom-agent", EngineID: "old", StartedAt: started, ReservedActiveMS: 600000}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateWorkerAttemptHeartbeat("old-attempt", started.Add(59*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverStaleWorkerAttempts("heartbeat-run", started.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	attempts, err := s.ListWorkerAttempts("heartbeat-run")
	if err != nil {
		t.Fatal(err)
	}
	stages, err := s.GetStageRuns("heartbeat-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || attempts[0].Status != "running" || len(stages) != 1 || stages[0].Status != store.StageStatusRunning || stages[0].Attempt != 2 {
		t.Fatalf("live heartbeat or newer stage attempt was changed: attempts=%+v stages=%+v", attempts, stages)
	}
}

func TestStaleAttemptFinishRechecksHeartbeatAtomically(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRun(store.Run{ID: "heartbeat-race", TemplateID: "test", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/run", BudgetGroupID: "heartbeat-race", BudgetMaxActiveMS: 600000}); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	if err := s.ReserveActive("heartbeat-race", 600000); err != nil {
		t.Fatal(err)
	}
	attempt := store.WorkerAttempt{ID: "racing-attempt", RunID: "heartbeat-race", StageID: "implement", Attempt: 1, Worker: "shell", EngineID: "engine", StartedAt: started, ReservedActiveMS: 600000}
	if err := s.StartWorkerAttempt(attempt); err != nil {
		t.Fatal(err)
	}
	cutoff := started.Add(time.Minute)
	if err := s.UpdateWorkerAttemptHeartbeat(attempt.ID, cutoff.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	finished := cutoff.Add(2 * time.Second)
	attempt.FinishedAt = &finished
	attempt.Status = "interrupted"
	attempt.ActiveMS = finished.Sub(started).Milliseconds()
	if err := s.FinishStaleWorkerAttempt("heartbeat-race", attempt, cutoff); !errors.Is(err, store.ErrWorkerAttemptHeartbeatFresh) {
		t.Fatalf("finish stale attempt error=%v, want fresh heartbeat", err)
	}
	budget, err := s.GetBudgetSnapshot("heartbeat-race")
	if err != nil {
		t.Fatal(err)
	}
	if budget.ActiveMS != 0 || budget.ReservedActiveMS != 600000 {
		t.Fatalf("fresh worker attempt was charged or reservation released: %+v", budget)
	}
}

func TestCreateRunAndStageRunsDefaultsDeliveryModeToPR(t *testing.T) {
	s := openTempStore(t)
	run := store.Run{ID: "run-default-mode", TemplateID: "template-1", Status: store.RunStatusPending, CWD: "/repo", RunDir: "/repo/.shuttle/runs/run-default-mode"}
	if err := s.CreateRunAndStageRuns(run, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DeliveryMode != "pr" {
		t.Fatalf("DeliveryMode=%q want pr", got.DeliveryMode)
	}
}

func TestRunCommitStatePersists(t *testing.T) {
	s := openTempStore(t)
	run := store.Run{ID: "run-sha", TemplateID: "template", Status: store.RunStatusRunning, CWD: "/repo", RunDir: "/run"}
	if err := s.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	run.BaseSHA = "base"
	run.CandidateSHA = "candidate"
	run.CheckedSHA = "candidate"
	run.ApprovedSHA = "candidate"
	run.DeliveredSHA = "candidate"
	if err := s.UpdateRunCommits(run.ID, run); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BaseSHA != "base" || got.CandidateSHA != "candidate" || got.CheckedSHA != "candidate" || got.ApprovedSHA != "candidate" || got.DeliveredSHA != "candidate" {
		t.Fatalf("commit state = %+v", got)
	}
}

func TestCreateRunAndStageRunsIsAtomic(t *testing.T) {
	s := openTempStore(t)
	err := s.CreateRunAndStageRuns(store.Run{ID: "atomic", TemplateID: "t", Status: store.RunStatusRunning, ReservedBranch: "shuttle/atomic"}, []store.StageRun{
		{ID: "one", RunID: "atomic", StageID: "same"},
		{ID: "two", RunID: "atomic", StageID: "same"},
	})
	if err == nil {
		t.Fatal("CreateRunAndStageRuns() succeeded with duplicate stage IDs")
	}
	if _, err := s.GetRun("atomic"); err == nil {
		t.Fatal("run was persisted despite stage creation failure")
	}
	if err := s.CreateRunAndStageRuns(store.Run{ID: "after-rollback", TemplateID: "t", Status: store.RunStatusRunning, ReservedBranch: "shuttle/atomic"}, nil); err != nil {
		t.Fatalf("reservation persisted despite transaction rollback: %v", err)
	}
}

func TestBranchReservationConflictIsActionableAndAtomic(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRunAndStageRuns(store.Run{ID: "owner", TemplateID: "t", Status: store.RunStatusBlocked, ReservedBranch: "shuttle/issue-42"}, nil); err != nil {
		t.Fatal(err)
	}
	err := s.CreateRunAndStageRuns(store.Run{ID: "contender", TemplateID: "t", Status: store.RunStatusRunning, ReservedBranch: "shuttle/issue-42"}, nil)
	var conflict *store.BranchReservationConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("error=%v want BranchReservationConflictError", err)
	}
	if conflict.Branch != "shuttle/issue-42" || conflict.RunID != "owner" || conflict.Status != store.RunStatusBlocked {
		t.Fatalf("conflict=%+v", conflict)
	}
	if !strings.Contains(err.Error(), "run owner") || !strings.Contains(err.Error(), "status: blocked") {
		t.Fatalf("conflict message lacks owner details: %v", err)
	}
	if _, err := s.GetRun("contender"); err == nil {
		t.Fatal("contending run was persisted")
	}
}

func TestRetryTransfersBranchReservationToChild(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRunAndStageRuns(store.Run{ID: "parent", TemplateID: "t", Status: store.RunStatusFailed, ReservedBranch: "shuttle/issue-7"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRunAndStageRuns(store.Run{ID: "child", TemplateID: "t", Status: store.RunStatusRunning, ParentRunID: "parent"}, nil); err != nil {
		t.Fatal(err)
	}
	child, err := s.GetRun("child")
	if err != nil {
		t.Fatal(err)
	}
	if child.ReservedBranch != "shuttle/issue-7" {
		t.Fatalf("child reserved branch=%q", child.ReservedBranch)
	}
	err = s.CreateRunAndStageRuns(store.Run{ID: "competitor", TemplateID: "t", Status: store.RunStatusRunning, ReservedBranch: "shuttle/issue-7"}, nil)
	var conflict *store.BranchReservationConflictError
	if !errors.As(err, &conflict) || conflict.RunID != "child" {
		t.Fatalf("conflict=%v, want child reservation owner", err)
	}
}

func TestSucceededRunReleasesBranchReservation(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRunAndStageRuns(store.Run{ID: "done", TemplateID: "t", Status: store.RunStatusRunning, ReservedBranch: "shuttle/issue-9"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateRunStatus("done", store.RunStatusSucceeded); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRunAndStageRuns(store.Run{ID: "next", TemplateID: "t", Status: store.RunStatusRunning, ReservedBranch: "shuttle/issue-9"}, nil); err != nil {
		t.Fatalf("reservation was not released on success: %v", err)
	}
}

func TestRunWorkspaceFieldsMigrateAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE runs (id TEXT PRIMARY KEY, template_id TEXT NOT NULL, status TEXT NOT NULL, cwd TEXT NOT NULL, run_dir TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO runs (id, template_id, status, cwd, run_dir, created_at, updated_at) VALUES ('legacy-run', 't', 'failed', '/repo', '/runs/legacy-run', '2026-12-23T00:00:00Z', '2026-12-23T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	legacyRun, err := s.GetRun("legacy-run")
	if err != nil {
		t.Fatal(err)
	}
	legacyBudget, err := s.GetBudgetSnapshot(legacyRun.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	if legacyRun.BudgetGroupID != legacyRun.ID || legacyBudget.MaxActiveMS != 0 || legacyBudget.MaxInvocations != 0 {
		t.Fatalf("legacy run budget was not backfilled as unlimited: run=%+v budget=%+v", legacyRun, legacyBudget)
	}
	run := store.Run{ID: "workspace", TemplateID: "t", Status: store.RunStatusRunning, CWD: "/worktrees/run", RepoPath: "/repos/project", WorktreePath: "/repos/project/.shuttle/worktrees/run", ReservedBranch: "shuttle/issue-42", RunDir: "/data/runs/workspace"}
	if err := s.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.RepoPath != run.RepoPath || got.WorktreePath != run.WorktreePath || got.ReservedBranch != run.ReservedBranch {
		t.Fatalf("workspace metadata not persisted: %+v", got)
	}
}

func TestReviewResultsPersistAsStructuredCycles(t *testing.T) {
	s := openTempStore(t)
	createRun(t, s, "review-run")
	want := store.ReviewResult{RunID: "review-run", Cycle: 1, BaseSHA: "base", CandidateSHA: "candidate", Version: 1, Verdict: "request_changes", Summary: "fix check", Findings: []byte(`[{"title":"check"}]`), HumanRequest: "", Fingerprint: "fingerprint", Raw: `{"version":1}`, CreatedAt: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	if err := s.SaveReviewResult(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListReviewResults("review-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Cycle != want.Cycle || got[0].Verdict != want.Verdict || string(got[0].Findings) != string(want.Findings) || got[0].CandidateSHA != want.CandidateSHA {
		t.Fatalf("review results=%+v", got)
	}
	if err := s.SaveReviewResult(store.ReviewResult{RunID: "review-run", Cycle: 2, Version: 1, Verdict: "needs_human", Summary: "review invalid", Raw: "invalid"}); err != nil {
		t.Fatal(err)
	}
	got, err = s.ListReviewResults("review-run")
	if err != nil || len(got) != 2 || string(got[1].Findings) != "[]" {
		t.Fatalf("nil findings should persist as an empty array: results=%+v err=%v", got, err)
	}
}

func TestUpdateRunWorkspacePersistsReconstructedPaths(t *testing.T) {
	s := openTempStore(t)
	if err := s.CreateRun(store.Run{ID: "workspace-update", TemplateID: "t", Status: store.RunStatusFailed, CWD: "/missing/old", WorktreePath: "/missing/old"}); err != nil {
		t.Fatal(err)
	}
	newPath := "/repo/.shuttle/worktrees/new"
	if err := s.UpdateRunWorkspace("workspace-update", newPath, newPath); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun("workspace-update")
	if err != nil {
		t.Fatal(err)
	}
	want := "/repo/.shuttle/worktrees/new"
	if got.CWD != want || got.WorktreePath != want {
		t.Fatalf("workspace paths cwd=%q worktree=%q, want %q", got.CWD, got.WorktreePath, want)
	}
	paths, err := s.RunWorktrees("workspace-update")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "/missing/old" || paths[1] != newPath {
		t.Fatalf("worktree history=%v, want old and new paths", paths)
	}
}

func TestListExpiredSuccessfulRunsFiltersStatusTimeAndReservations(t *testing.T) {
	s := openTempStore(t)
	now := time.Now().UTC()
	cutoff := now.Add(-24 * time.Hour)
	old := cutoff.Add(-time.Hour)
	add := func(run store.Run) {
		t.Helper()
		if err := s.CreateRunAndStageRuns(run, nil); err != nil {
			t.Fatal(err)
		}
	}
	add(store.Run{ID: "old-success", TemplateID: "t", Status: store.RunStatusSucceeded, CreatedAt: old, UpdatedAt: old})
	add(store.Run{ID: "recent-success", TemplateID: "t", Status: store.RunStatusSucceeded, CreatedAt: now, UpdatedAt: now})
	add(store.Run{ID: "old-failed", TemplateID: "t", Status: store.RunStatusFailed, CreatedAt: old, UpdatedAt: old})
	add(store.Run{ID: "old-blocked", TemplateID: "t", Status: store.RunStatusBlocked, CreatedAt: old, UpdatedAt: old})
	add(store.Run{ID: "reserved-success", TemplateID: "t", Status: store.RunStatusSucceeded, ReservedBranch: "shuttle/reserved", CreatedAt: old, UpdatedAt: old})

	got, err := s.ListExpiredSuccessfulRuns(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "old-success" {
		t.Fatalf("expired successful runs=%v, want only old-success", runIDs(got))
	}
}

func runIDs(runs []store.Run) []string {
	ids := make([]string, 0, len(runs))
	for _, run := range runs {
		ids = append(ids, run.ID)
	}
	return ids
}

func TestOpenRemovesOrphanedBranchReservations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orphan.db")
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRunAndStageRuns(store.Run{ID: "orphan", TemplateID: "t", Status: store.RunStatusFailed, ReservedBranch: "shuttle/orphan"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF; DELETE FROM runs WHERE id = 'orphan'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.CreateRunAndStageRuns(store.Run{ID: "replacement", TemplateID: "t", Status: store.RunStatusRunning, ReservedBranch: "shuttle/orphan"}, nil); err != nil {
		t.Fatalf("orphan reservation was retained: %v", err)
	}
}

func TestStageRunsInsertUpdateAndListWaitingApproval(t *testing.T) {
	s := openTempStore(t)
	createRun(t, s, "run-1")

	timeoutMS := int64(30000)
	stages := []store.StageRun{
		{
			ID:        "stage-run-1",
			RunID:     "run-1",
			StageID:   "test",
			Worker:    "shell",
			Status:    store.StageStatusReady,
			Attempt:   1,
			Retries:   2,
			TimeoutMS: &timeoutMS,
		},
		{
			ID:      "stage-run-2",
			RunID:   "run-1",
			StageID: "open_pr",
			Worker:  "cursor",
			Status:  store.StageStatusPending,
		},
	}
	if err := s.CreateStageRuns(stages); err != nil {
		t.Fatal(err)
	}

	summary := "needs approval"
	logPath := "/repo/.shuttle/runs/run-1/open_pr.log"
	if err := s.UpdateStage(store.StageRun{
		ID:      "stage-run-2",
		Status:  store.StageStatusWaitingApproval,
		Attempt: 1,
		Summary: &summary,
		LogPath: &logPath,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateRunStatus("run-1", store.RunStatusBlocked); err != nil {
		t.Fatal(err)
	}

	run, err := s.GetRun("run-1")
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusBlocked {
		t.Fatalf("run Status=%q want %q", run.Status, store.RunStatusBlocked)
	}

	gotStages, err := s.GetStageRuns("run-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotStages) != 2 {
		t.Fatalf("len(GetStageRuns)=%d want 2", len(gotStages))
	}
	if gotStages[0].StageID != "test" {
		t.Fatalf("first StageID=%q want test", gotStages[0].StageID)
	}
	if gotStages[0].TimeoutMS == nil || *gotStages[0].TimeoutMS != timeoutMS {
		t.Fatalf("TimeoutMS=%v want %d", gotStages[0].TimeoutMS, timeoutMS)
	}
	if gotStages[1].Status != store.StageStatusWaitingApproval {
		t.Fatalf("updated Status=%q want %q", gotStages[1].Status, store.StageStatusWaitingApproval)
	}
	if gotStages[1].Summary == nil || *gotStages[1].Summary != summary {
		t.Fatalf("Summary=%v want %q", gotStages[1].Summary, summary)
	}
	if gotStages[1].LogPath == nil || *gotStages[1].LogPath != logPath {
		t.Fatalf("LogPath=%v want %q", gotStages[1].LogPath, logPath)
	}

	waiting, err := s.ListWaitingApproval()
	if err != nil {
		t.Fatal(err)
	}
	if len(waiting) != 1 {
		t.Fatalf("len(ListWaitingApproval)=%d want 1", len(waiting))
	}
	if waiting[0].ID != "stage-run-2" {
		t.Fatalf("waiting ID=%q want stage-run-2", waiting[0].ID)
	}
}

func openTempStore(t *testing.T) *store.Store {
	t.Helper()

	s, err := store.Open(filepath.Join(t.TempDir(), "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	})

	return s
}

func createRun(t *testing.T, s *store.Store, id string) {
	t.Helper()

	if err := s.CreateRun(store.Run{
		ID:         id,
		TemplateID: "template-1",
		Status:     store.RunStatusPending,
		CWD:        "/repo",
		RunDir:     "/repo/.shuttle/runs/" + id,
	}); err != nil {
		t.Fatal(err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func openStore(t *testing.T) *store.Store {
	return openTempStore(t)
}

func TestResetStagesAtomic(t *testing.T) {
	s := openStore(t)
	must(t, s.CreateRun(store.Run{ID: "r", TemplateID: "t", Status: store.RunStatusFailed, CWD: "/x", RunDir: "/x"}))
	must(t, s.CreateStageRuns([]store.StageRun{
		{ID: "s1", RunID: "r", StageID: "a", Worker: "w", Status: store.StageStatusFailed, Attempt: 3, Retries: 2},
		{ID: "s2", RunID: "r", StageID: "b", Worker: "w", Status: store.StageStatusSkipped},
	}))
	err := s.ResetStages([]store.StageRun{
		{ID: "s1", RunID: "r", StageID: "a", Worker: "w", Status: store.StageStatusReady, Attempt: 0, Retries: 2},
		{ID: "s2", RunID: "r", StageID: "b", Worker: "w", Status: store.StageStatusPending, Attempt: 0, Retries: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetStageRuns("r")
	m := map[string]store.StageRun{}
	for _, sr := range got {
		m[sr.StageID] = sr
	}
	if m["a"].Status != store.StageStatusReady || m["a"].Attempt != 0 {
		t.Fatalf("a=%+v", m["a"])
	}
	if m["b"].Status != store.StageStatusPending {
		t.Fatalf("b=%+v", m["b"])
	}
}

func TestRunMetadataRoundTrip(t *testing.T) {
	s := openTempStore(t)
	err := s.CreateRun(store.Run{
		ID:         "run-1",
		TemplateID: "pr-factory-headless",
		Status:     store.RunStatusRunning,
		CWD:        "/tmp/x",
		RunDir:     "/tmp/x/.shuttle/runs/run-1",
		Agent:      "cursor",
		Model:      "claude-4-sonnet",
		IssueRef:   "org/repo#42",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun("run-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Agent != "cursor" || got.Model != "claude-4-sonnet" || got.IssueRef != "org/repo#42" {
		t.Fatalf("metadata not persisted: %+v", got)
	}
	if got.ParentRunID != "" {
		t.Fatalf("ParentRunID=%q want empty", got.ParentRunID)
	}
}

func TestMigrateRunsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shuttle.db")
	s1, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s1.Close()
	s2, err := store.Open(path)
	if err != nil {
		t.Fatalf("re-open: %v", err)
	}
	_ = s2.Close()
}

func TestResolveRunID(t *testing.T) {
	s := openTempStore(t)
	must(t, s.CreateRun(store.Run{ID: "a1b2c3d4-1111-4111-8111-000000000000", TemplateID: "t", Status: store.RunStatusFailed, CWD: "/x", RunDir: "/x"}))
	must(t, s.CreateRun(store.Run{ID: "a1b2c3d4-2222-4222-8222-000000000000", TemplateID: "t", Status: store.RunStatusFailed, CWD: "/x", RunDir: "/x"}))
	must(t, s.CreateRun(store.Run{ID: "ffffffff-3333-4333-8333-000000000000", TemplateID: "t", Status: store.RunStatusFailed, CWD: "/x", RunDir: "/x"}))

	// exact full id
	if id, err := s.ResolveRunID("ffffffff-3333-4333-8333-000000000000"); err != nil || id != "ffffffff-3333-4333-8333-000000000000" {
		t.Fatalf("exact: id=%q err=%v", id, err)
	}
	// unique 8-char prefix (ffffffff)
	if id, err := s.ResolveRunID("ffffffff"); err != nil || !strings.HasPrefix(id, "ffffffff") {
		t.Fatalf("prefix: id=%q err=%v", id, err)
	}
	// mixed case normalized
	if _, err := s.ResolveRunID("FFFFFFFF"); err != nil {
		t.Fatalf("mixed-case: err=%v", err)
	}
	// too short
	if _, err := s.ResolveRunID("a1b2"); !errors.Is(err, store.ErrRunIDTooShort) {
		t.Fatalf("too short: err=%v", err)
	}
	// ambiguous (a1b2c3d4 matches two)
	if _, err := s.ResolveRunID("a1b2c3d4"); !errors.Is(err, store.ErrRunIDAmbiguous) {
		t.Fatalf("ambiguous: err=%v", err)
	}
	// not found
	if _, err := s.ResolveRunID("00000000"); !errors.Is(err, store.ErrRunIDNotFound) {
		t.Fatalf("not found: err=%v", err)
	}
}

func TestListRunsFilters(t *testing.T) {
	s := openTempStore(t)
	base := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	mk := func(id, agent, model, tmpl, issue string, st store.RunStatus, created time.Time) {
		must(t, s.CreateRun(store.Run{ID: id, TemplateID: tmpl, Status: st, CWD: "/x", RunDir: "/x",
			Agent: agent, Model: model, IssueRef: issue, CreatedAt: created, UpdatedAt: created}))
	}
	mk("11111111-a", "cursor", "m1", "pr-factory-headless", "o/r#1", store.RunStatusFailed, base)
	mk("22222222-b", "claude", "", "pr-factory-headless", "o/r#2", store.RunStatusSucceeded, base.Add(time.Hour))
	mk("33333333-c", "cursor", "m1", "pr-factory", "o/r#1", store.RunStatusRunning, base.Add(2*time.Hour))

	// newest first, default limit
	all, err := s.ListRuns(store.ListRunsOpts{})
	if err != nil || len(all) != 3 || all[0].ID != "33333333-c" {
		t.Fatalf("all=%d first=%v err=%v", len(all), all, err)
	}
	// agent filter
	if got, _ := s.ListRuns(store.ListRunsOpts{Agent: "cursor"}); len(got) != 2 {
		t.Fatalf("agent cursor=%d want 2", len(got))
	}
	// status OR
	if got, _ := s.ListRuns(store.ListRunsOpts{Statuses: []store.RunStatus{store.RunStatusFailed, store.RunStatusRunning}}); len(got) != 2 {
		t.Fatalf("status filter=%d want 2", len(got))
	}
	// model unset
	if got, _ := s.ListRuns(store.ListRunsOpts{ModelUnset: true}); len(got) != 1 || got[0].ID != "22222222-b" {
		t.Fatalf("model unset=%v", got)
	}
	// template
	if got, _ := s.ListRuns(store.ListRunsOpts{Template: "pr-factory"}); len(got) != 1 {
		t.Fatalf("template=%d want 1", len(got))
	}
	// issue
	if got, _ := s.ListRuns(store.ListRunsOpts{IssueRef: "o/r#1"}); len(got) != 2 {
		t.Fatalf("issue=%d want 2", len(got))
	}
	// since
	if got, _ := s.ListRuns(store.ListRunsOpts{Since: base.Add(90 * time.Minute)}); len(got) != 1 {
		t.Fatalf("since=%d want 1", len(got))
	}
	// limit
	if got, _ := s.ListRuns(store.ListRunsOpts{Limit: 1}); len(got) != 1 {
		t.Fatalf("limit=%d want 1", len(got))
	}
}
