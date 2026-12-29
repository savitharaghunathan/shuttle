package eval_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/eval"
	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
)

type pipelineFixtureExecutor struct{ t *testing.T }

func (pipelineFixtureExecutor) UsesIsolatedWorkspace() bool { return true }
func (pipelineFixtureExecutor) RequiresExplicitOptIn() bool { return false }

func (e pipelineFixtureExecutor) Execute(ctx context.Context, fixture eval.Fixture, workflow string) (eval.Record, error) {
	e.t.Helper()
	started := time.Now()
	root := e.t.TempDir() // one isolated workspace and database per fixture/workflow pair
	registry := worker.NewRegistry(nil)
	registry.Register("eval-fake", fixtureTaskWorker{fixture: fixture})
	storePath := filepath.Join(root, "shuttle.db")
	db, err := store.Open(storePath)
	if err != nil {
		return eval.Record{}, err
	}
	defer db.Close()
	cfg := &config.Config{AllowUnrestricted: true, WorkRoot: filepath.Join(root, ".shuttle"), Concurrency: 2, DefaultWorker: "eval-fake", DefaultTimeout: time.Minute, Test: config.StageConfig{Command: []string{"true"}}}
	engine := pipeline.NewEngine(db, registry, cfg)
	engine.RetryBackoff = 0
	stages := []pipeline.Stage{{ID: "implement", Worker: "eval-fake"}}
	if workflow == "full-sdlc" {
		stages = []pipeline.Stage{{ID: "plan", Worker: "eval-fake"}, {ID: "design", Worker: "eval-fake", DependsOn: []string{"plan"}}, {ID: "implement", Worker: "eval-fake", DependsOn: []string{"design"}}, {ID: "test", Worker: "shell", DependsOn: []string{"implement"}}, {ID: "quality", Worker: "eval-fake", DependsOn: []string{"test"}}}
	} else if workflow != "fast-pr" {
		return eval.Record{}, fmt.Errorf("unknown fixture workflow %q", workflow)
	}
	pl := &pipeline.Pipeline{ID: "eval-" + workflow, Stages: stages}
	runID, err := engine.StartRun(ctx, pipeline.StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: root, SpecContent: fixture.Task})
	if err != nil {
		return eval.Record{}, err
	}
	if err := engine.RunUntilBlockOrDone(ctx, runID); err != nil {
		return eval.Record{}, err
	}
	run, err := db.GetRun(runID)
	if err != nil {
		return eval.Record{}, err
	}
	outputPath := filepath.Join(root, "result.txt")
	output, outputErr := os.ReadFile(outputPath)
	accepted := false
	failure := ""
	if fixture.ExpectedEscalation != "" {
		accepted = run.Status == store.RunStatusFailed && os.IsNotExist(outputErr)
		if !accepted {
			failure = "ambiguous request did not escalate without changing files"
		}
	} else {
		accepted = run.Status == store.RunStatusSucceeded && outputErr == nil && string(output) == fixture.ExpectedOutput
		if !accepted {
			failure = "independent fixture acceptance check failed"
		}
	}
	return eval.Record{FixtureID: fixture.ID, FixtureVersion: fixture.Version, StartingRevision: fixture.StartingRevision, Agent: "fake", Model: "deterministic", Workflow: workflow, Budget: 4, Attempts: 1, Accepted: accepted, ActiveSeconds: time.Since(started).Seconds(), CostUSD: nil, Publication: false, Failure: failure}, nil
}

type fixtureTaskWorker struct{ fixture eval.Fixture }

func (w fixtureTaskWorker) Name() string { return "eval-fake" }
func (w fixtureTaskWorker) Execute(_ context.Context, req worker.Request) (worker.Result, error) {
	if req.StageID != "implement" {
		return worker.Result{Status: worker.StatusSucceeded, Summary: "deterministic stage"}, nil
	}
	if w.fixture.ExpectedEscalation != "" {
		return worker.Result{Status: worker.StatusFailed, Summary: "clarification required"}, nil
	}
	if err := os.WriteFile(filepath.Join(req.WorkDir, "result.txt"), []byte(w.fixture.ExpectedOutput), 0o644); err != nil {
		return worker.Result{Status: worker.StatusFailed}, err
	}
	return worker.Result{Status: worker.StatusSucceeded, Summary: "fixture implemented"}, nil
}

func TestPipelineFakeWorkerSuiteRunsPinnedFixturesInBothWorkflows(t *testing.T) {
	fixtures, err := eval.DefaultFixtures()
	if err != nil {
		t.Fatal(err)
	}
	records, err := eval.Compare(context.Background(), fixtures, []string{"fast-pr", "full-sdlc"}, pipelineFixtureExecutor{t: t})
	if err != nil {
		t.Fatal(err)
	}
	reports, err := eval.SummarizeWorkflows(records)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 10 || len(reports) != 2 {
		t.Fatalf("records=%d reports=%+v", len(records), reports)
	}
	for _, report := range reports {
		if report.Runs != len(fixtures) || report.Accepted != len(fixtures) || report.AcceptedWithoutHumanRepair != len(fixtures) || report.UnknownCosts != len(fixtures) || report.MedianActiveSecs == nil {
			t.Fatalf("workflow %s report=%+v", report.Workflow, report)
		}
	}
}
