package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
)

type budgetWorker struct {
	calls  int
	result worker.Result
	onRun  func()
}

func (w *budgetWorker) Name() string { return "budget-test" }

func (w *budgetWorker) Execute(context.Context, worker.Request) (worker.Result, error) {
	w.calls++
	if w.onRun != nil {
		w.onRun()
	}
	return w.result, nil
}

type costBudgetWorker struct{ budgetWorker }

func (w *costBudgetWorker) CanReportEstimatedCost() bool { return true }

type blockingBudgetWorker struct{ calls int }

func (w *blockingBudgetWorker) Name() string { return "blocking-budget" }

func (w *blockingBudgetWorker) Execute(ctx context.Context, _ worker.Request) (worker.Result, error) {
	w.calls++
	<-ctx.Done()
	return worker.Result{Status: worker.StatusFailed}, ctx.Err()
}

type sequenceBudgetWorker struct {
	results []worker.Result
	calls   int
}

func (w *sequenceBudgetWorker) Name() string { return "sequence-budget" }

func (w *sequenceBudgetWorker) Execute(context.Context, worker.Request) (worker.Result, error) {
	index := w.calls
	w.calls++
	if index >= len(w.results) {
		return worker.Result{Status: worker.StatusFailed, Summary: "no configured result"}, nil
	}
	return w.results[index], nil
}

func newBudgetRun(t *testing.T, cfg config.BudgetConfig, pl *Pipeline, w worker.Worker) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "budget.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	registry := worker.NewRegistry(nil)
	registry.Register("budget-agent", w)
	engine := NewEngine(s, registry, &config.Config{AllowUnrestricted: true, WorkRoot: filepath.Join(dir, ".shuttle"), Concurrency: 2, DefaultWorker: "budget-agent", DefaultTimeout: time.Minute, Budgets: cfg})
	engine.RetryBackoff = 0
	runID, err := engine.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	return engine, runID
}

func TestInvocationBudgetStopsBeforeExcessAgentDispatch(t *testing.T) {
	worker := &budgetWorker{result: worker.Result{Status: worker.StatusSucceeded}}
	pl := &Pipeline{ID: "invocation-budget", Stages: []Stage{{ID: "first", Worker: "budget-agent"}, {ID: "second", Worker: "budget-agent", DependsOn: []string{"first"}}}}
	engine, runID := newBudgetRun(t, config.BudgetConfig{MaxInvocations: 1}, pl, worker)
	if err := engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := engine.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := engine.Store.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	if worker.calls != 1 || budget.Invocations != 1 || budget.StopReason != "agent invocation budget exhausted" || run.Status != store.RunStatusFailed {
		t.Fatalf("calls=%d budget=%+v run=%s", worker.calls, budget, run.Status)
	}
}

func TestStageRetryConsumesAnotherAgentInvocation(t *testing.T) {
	worker := &sequenceBudgetWorker{results: []worker.Result{{Status: worker.StatusFailed, Summary: "retry"}, {Status: worker.StatusSucceeded}}}
	pl := &Pipeline{ID: "retry-budget", Stages: []Stage{{ID: "implement", Worker: "budget-agent", Retries: 1}}}
	engine, runID := newBudgetRun(t, config.BudgetConfig{MaxInvocations: 2}, pl, worker)
	if err := engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := engine.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := engine.Store.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := engine.Store.ListWorkerAttempts(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusSucceeded || worker.calls != 2 || budget.Invocations != 2 || len(attempts) != 2 {
		t.Fatalf("run=%s calls=%d budget=%+v attempts=%+v", run.Status, worker.calls, budget, attempts)
	}
}

func TestChildRetrySharesParentBudgetGroupAndCountsRepair(t *testing.T) {
	worker := &budgetWorker{result: worker.Result{Status: worker.StatusFailed, Summary: "failed"}}
	pl := &Pipeline{ID: "child-budget", Stages: []Stage{{ID: "implement", Worker: "budget-agent"}}}
	engine, runID := newBudgetRun(t, config.BudgetConfig{MaxInvocations: 5, MaxRepairs: 1}, pl, worker)
	engine.TemplateLoader = func(string) (*Pipeline, error) { return pl, nil }
	// RetryPrepare requires a persisted input spec, as a CLI-created run has.
	parent, err := engine.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(parent.RunDir, "inputs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent.RunDir, "inputs", "spec.md"), []byte("retry"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	res, err := engine.RetryPrepare(context.Background(), runID, RetryParams{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := engine.Store.GetRun(res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	parent, err = engine.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := engine.Store.GetBudgetSnapshot(parent.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	if child.ParentRunID != parent.ID || child.BudgetGroupID != parent.BudgetGroupID || budget.Repairs != 1 || budget.Invocations != 1 {
		t.Fatalf("parent=%+v child=%+v budget=%+v", parent, child, budget)
	}
}

func TestCostBudgetRejectsUnmeasurableWorkerBeforeDispatch(t *testing.T) {
	worker := &budgetWorker{result: worker.Result{Status: worker.StatusSucceeded}}
	pl := &Pipeline{ID: "cost-preflight", Stages: []Stage{{ID: "implement", Worker: "budget-agent"}}}
	engine, runID := newBudgetRun(t, config.BudgetConfig{MaxEstimatedCostUSDMicros: 100}, pl, worker)
	if err := engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := engine.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := engine.Store.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	if worker.calls != 0 || budget.Invocations != 0 || budget.StopReason == "" || run.Status != store.RunStatusFailed {
		t.Fatalf("calls=%d budget=%+v run=%s", worker.calls, budget, run.Status)
	}
}

func TestCostBudgetStopsWhenDeclaredUsageIsUnknownOrOverLimit(t *testing.T) {
	for _, tc := range []struct {
		name       string
		cost       *int64
		limit      int64
		stopReason string
	}{
		{name: "unknown", cost: nil, limit: 100, stopReason: "worker returned unknown estimated cost"},
		{name: "over limit", cost: int64Pointer(101), limit: 100, stopReason: "estimated cost budget exhausted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capable := &costBudgetWorker{budgetWorker: budgetWorker{result: worker.Result{Status: worker.StatusSucceeded, EstimatedCostMicros: tc.cost}}}
			pl := &Pipeline{ID: "cost-" + tc.name, Stages: []Stage{{ID: "implement", Worker: "budget-agent"}}}
			engine, runID := newBudgetRun(t, config.BudgetConfig{MaxEstimatedCostUSDMicros: tc.limit}, pl, capable)
			if err := engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
				t.Fatal(err)
			}
			run, err := engine.Store.GetRun(runID)
			if err != nil {
				t.Fatal(err)
			}
			budget, err := engine.Store.GetBudgetSnapshot(run.BudgetGroupID)
			if err != nil {
				t.Fatal(err)
			}
			if capable.calls != 1 || run.Status != store.RunStatusFailed || budget.StopReason != tc.stopReason {
				t.Fatalf("calls=%d run=%s budget=%+v", capable.calls, run.Status, budget)
			}
		})
	}
}

func int64Pointer(value int64) *int64 { return &value }

func TestActiveBudgetUsesPersistedWorkerIntervals(t *testing.T) {
	clock := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	worker := &budgetWorker{result: worker.Result{Status: worker.StatusSucceeded}, onRun: func() { clock = clock.Add(2 * time.Minute) }}
	pl := &Pipeline{ID: "active-budget", Stages: []Stage{{ID: "implement", Worker: "budget-agent"}}}
	engine, runID := newBudgetRun(t, config.BudgetConfig{MaxActive: time.Minute}, pl, worker)
	engine.Now = func() time.Time { return clock }
	if err := engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := engine.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := engine.Store.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := engine.Store.ListWorkerAttempts(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed || budget.ActiveMS != 120000 || budget.StopReason != "active-time budget exhausted" || len(attempts) != 1 || attempts[0].ActiveMS != 120000 {
		t.Fatalf("run=%s budget=%+v attempts=%+v", run.Status, budget, attempts)
	}
}

func TestActiveBudgetCancelsLongWorkerAtLimit(t *testing.T) {
	blocking := &blockingBudgetWorker{}
	pl := &Pipeline{ID: "active-timeout", Stages: []Stage{{ID: "implement", Worker: "budget-agent"}}}
	engine, runID := newBudgetRun(t, config.BudgetConfig{MaxActive: 25 * time.Millisecond}, pl, blocking)
	if err := engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := engine.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := engine.Store.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	attempts, err := engine.Store.ListWorkerAttempts(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed || blocking.calls != 1 || budget.StopReason != "active-time budget exhausted" || len(attempts) != 1 || attempts[0].Status != "timed_out" {
		t.Fatalf("run=%s calls=%d budget=%+v attempts=%+v", run.Status, blocking.calls, budget, attempts)
	}
}

func TestApprovalWaitIsPersistedSeparatelyFromActiveTime(t *testing.T) {
	clock := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "approval.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	engine := NewEngine(s, worker.NewRegistry(nil), &config.Config{AllowUnrestricted: true, WorkRoot: filepath.Join(dir, ".shuttle"), Concurrency: 1})
	engine.Now = func() time.Time { return clock }
	pl := &Pipeline{ID: "approval-budget", Stages: []Stage{{ID: "approve", Worker: "manual"}}}
	runID, err := engine.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(7 * time.Minute)
	restarted := NewEngine(s, worker.NewRegistry(nil), engine.Cfg)
	restarted.Now = func() time.Time { return clock }
	if err := restarted.Approve(runID, "approve", "approved"); err != nil {
		t.Fatal(err)
	}
	run, err := s.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	budget, err := s.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		t.Fatal(err)
	}
	stages, err := s.GetStageRuns(runID)
	if err != nil {
		t.Fatal(err)
	}
	if budget.ApprovalWaitMS != 7*60*1000 || budget.ActiveMS != 0 || len(stages) != 1 || stages[0].ApprovalStartedAt != nil || stages[0].ApprovalWaitMS != 7*60*1000 {
		t.Fatalf("budget=%+v stages=%+v", budget, stages)
	}
}
