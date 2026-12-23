package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/issue"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
)

// scriptedWorker is a small stateful worker that returns a scripted sequence
// of results per stage id, useful for testing resume semantics.
type scriptedWorker struct {
	mu    sync.Mutex
	seq   map[string][]worker.Result
	calls map[string]int
}

func (w *scriptedWorker) Name() string { return "fake" }

func (w *scriptedWorker) Execute(_ context.Context, req worker.Request) (worker.Result, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := w.calls[req.StageID]
	w.calls[req.StageID]++
	results := w.seq[req.StageID]
	switch {
	case i < len(results):
		return results[i], nil
	case len(results) > 0:
		return results[len(results)-1], nil
	default:
		return worker.Result{Status: worker.StatusSucceeded}, nil
	}
}

func TestResumePrepareDoesNotDrive(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	scripted := &scriptedWorker{
		seq: map[string][]worker.Result{
			"impl": {
				{Status: worker.StatusFailed, Summary: "boom"},
				{Status: worker.StatusSucceeded, Summary: "ok"},
			},
			"done": {{Status: worker.StatusSucceeded, Summary: "done"}},
		},
		calls: map[string]int{},
	}
	eng.Registry.Register("fake", scripted)

	p := &Pipeline{ID: "t", Stages: []Stage{
		{ID: "impl", Retries: 0},
		{ID: "done", DependsOn: []string{"impl"}},
	}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{TemplateID: "t", Pipeline: p, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.RunUntilBlockOrDone(ctx, runID)
	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusFailed {
		t.Fatalf("precondition: run=%s want failed", run.Status)
	}

	if err := eng.ResumePrepare(ctx, runID); err != nil {
		t.Fatalf("ResumePrepare: %v", err)
	}
	run, _ = eng.Store.GetRun(runID)
	if run.Status != store.RunStatusRunning {
		t.Fatalf("after prepare run=%s want running", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["impl"].Status != store.StageStatusReady {
		t.Fatalf("impl=%s want ready", sm["impl"].Status)
	}
	if sm["done"].Status != store.StageStatusPending {
		t.Fatalf("done=%s want pending", sm["done"].Status)
	}
	if scripted.calls["impl"] != 1 {
		t.Fatalf("impl calls=%d want 1 (prepare must not drive)", scripted.calls["impl"])
	}
}

func TestResumeFromFailedStage(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	scripted := &scriptedWorker{
		seq: map[string][]worker.Result{
			"impl": {
				{Status: worker.StatusFailed, Summary: "boom"},
				{Status: worker.StatusSucceeded, Summary: "ok"},
			},
			"done": {{Status: worker.StatusSucceeded, Summary: "done"}},
		},
		calls: map[string]int{},
	}
	eng.Registry.Register("fake", scripted)

	p := &Pipeline{ID: "t", Stages: []Stage{
		{ID: "impl", Retries: 0},
		{ID: "done", DependsOn: []string{"impl"}},
	}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{TemplateID: "t", Pipeline: p, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.RunUntilBlockOrDone(ctx, runID)
	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusFailed {
		t.Fatalf("precondition: run=%s want failed", run.Status)
	}

	// Use a fresh Engine instance to exercise EnsurePipeline restoring the template.
	eng2 := NewEngine(eng.Store, eng.Registry, eng.Cfg)
	eng2.RetryBackoff = 0
	eng2.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }

	if err := eng2.ResumeRun(ctx, runID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	run, _ = eng2.Store.GetRun(runID)
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("after resume run=%s want succeeded", run.Status)
	}
	sm := stageMap(t, eng2, runID)
	if sm["impl"].Status != store.StageStatusSucceeded {
		t.Fatalf("impl=%s want succeeded", sm["impl"].Status)
	}
	if sm["done"].Status != store.StageStatusSucceeded {
		t.Fatalf("done=%s want succeeded", sm["done"].Status)
	}
}

func TestResumeAfterCandidateMovesInvalidatesEvidenceAndRestartsImplement(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	eng, _ := newTestEngine(t, nil)
	eng.Cfg.Test.Command = []string{"echo", "tests"}
	eng.Registry.Register("fake", &scriptedWorker{
		seq: map[string][]worker.Result{
			"implement": {{Status: worker.StatusSucceeded, Summary: "implemented"}},
			"test":      {{Status: worker.StatusSucceeded, Summary: "tests passed"}},
			"review": {
				{Status: worker.StatusFailed, Summary: "review failed"},
				{Status: worker.StatusSucceeded, Summary: "review passed"},
			},
		},
		calls: map[string]int{},
	})
	pl := &Pipeline{ID: "sdlc", Stages: []Stage{
		{ID: "implement", Worker: "fake"},
		{ID: "test", Worker: "fake", DependsOn: []string{"implement"}},
		{ID: "review", Worker: "fake", DependsOn: []string{"test"}},
	}}
	eng.TemplateLoader = func(string) (*Pipeline, error) { return pl, nil }
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir, IssueRef: "acme/widget#42"})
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
	if run.Status != store.RunStatusFailed || run.CandidateSHA == "" || run.CheckedSHA != run.CandidateSHA {
		t.Fatalf("precondition status=%q candidate=%q checked=%q", run.Status, run.CandidateSHA, run.CheckedSHA)
	}
	advanceRemoteBranch(t, dir, "shuttle/issue-42")
	if err := eng.ResumePrepare(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err = eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.CandidateSHA != "" || run.CheckedSHA != "" || run.ApprovedSHA != "" || run.DeliveredSHA != "" {
		t.Fatalf("stale evidence remained after drift: candidate=%q checked=%q approved=%q delivered=%q", run.CandidateSHA, run.CheckedSHA, run.ApprovedSHA, run.DeliveredSHA)
	}
	if head, err := getHeadCommit(run.CWD); err != nil || head != run.BaseSHA {
		t.Fatalf("recovered worktree HEAD=%q err=%v; want persisted base %q", head, err, run.BaseSHA)
	}
	if stages := stageMap(t, eng, runID); stages["implement"].Status != store.StageStatusReady || stages["test"].Status != store.StageStatusPending {
		t.Fatalf("resume did not restart implementation: implement=%q test=%q", stages["implement"].Status, stages["test"].Status)
	}
}

func TestResumeAfterDirtyCandidateInvalidatesEvidenceAndRestartsImplement(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	eng, _ := newTestEngine(t, nil)
	eng.Cfg.Test.Command = []string{"echo", "tests"}
	eng.Registry.Register("fake", &scriptedWorker{
		seq: map[string][]worker.Result{
			"implement": {{Status: worker.StatusSucceeded, Summary: "implemented"}},
			"test":      {{Status: worker.StatusSucceeded, Summary: "tests passed"}},
			"review":    {{Status: worker.StatusFailed, Summary: "review failed"}},
		},
		calls: map[string]int{},
	})
	pl := &Pipeline{ID: "sdlc", Stages: []Stage{
		{ID: "implement", Worker: "fake"},
		{ID: "test", Worker: "fake", DependsOn: []string{"implement"}},
		{ID: "review", Worker: "fake", DependsOn: []string{"test"}},
	}}
	eng.TemplateLoader = func(string) (*Pipeline, error) { return pl, nil }
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir, IssueRef: "acme/widget#42"})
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
	if run.CandidateSHA == "" || run.CheckedSHA != run.CandidateSHA {
		t.Fatalf("precondition candidate=%q checked=%q", run.CandidateSHA, run.CheckedSHA)
	}
	oldWorktree := run.WorktreePath
	if err := os.WriteFile(filepath.Join(run.CWD, "uncommitted.txt"), []byte("dirty"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := eng.ResumePrepare(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err = eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.CandidateSHA != "" || run.CheckedSHA != "" {
		t.Fatalf("stale evidence remained after dirty checkout: candidate=%q checked=%q", run.CandidateSHA, run.CheckedSHA)
	}
	if run.WorktreePath == oldWorktree {
		t.Fatalf("dirty worktree %q was reused instead of preserved and replaced", oldWorktree)
	}
	if got, err := os.ReadFile(filepath.Join(oldWorktree, "uncommitted.txt")); err != nil || string(got) != "dirty" {
		t.Fatalf("old dirty worktree content=%q err=%v; want preserved", got, err)
	}
	if stages := stageMap(t, eng, runID); stages["implement"].Status != store.StageStatusReady {
		t.Fatalf("implement stage=%q want ready after dirty checkout", stages["implement"].Status)
	}
}

func TestResumeRecreatesMissingRunWorktreeAtVerifiedCandidate(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	eng, _ := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "implemented"},
		"test":      {Status: worker.StatusSucceeded, Summary: "tests passed"},
		"review":    {Status: worker.StatusFailed, Summary: "review failed"},
	})
	eng.Cfg.Test.Command = []string{"echo", "tests"}
	pl := &Pipeline{ID: "sdlc", Stages: []Stage{
		{ID: "implement", Worker: "fake"},
		{ID: "test", Worker: "fake", DependsOn: []string{"implement"}},
		{ID: "review", Worker: "fake", DependsOn: []string{"test"}},
	}}
	eng.TemplateLoader = func(string) (*Pipeline, error) { return pl, nil }
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir, IssueRef: "acme/widget#42"})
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
	if run.CandidateSHA == "" || run.CheckedSHA != run.CandidateSHA {
		t.Fatalf("precondition candidate=%q checked=%q", run.CandidateSHA, run.CheckedSHA)
	}
	if err := eng.worktreeManager().Remove(context.Background(), dir, run.WorktreePath); err != nil {
		t.Fatal(err)
	}
	if err := eng.ResumePrepare(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err = eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.CandidateSHA == "" || run.CheckedSHA != run.CandidateSHA {
		t.Fatalf("candidate evidence was invalidated despite matching remote: candidate=%q checked=%q", run.CandidateSHA, run.CheckedSHA)
	}
	if exists, err := WorktreePathExists(run.WorktreePath); err != nil || !exists {
		t.Fatalf("reconstructed worktree exists=%v err=%v", exists, err)
	}
	if stages := stageMap(t, eng, runID); stages["review"].Status != store.StageStatusReady {
		t.Fatalf("review stage=%q want ready after recovery", stages["review"].Status)
	}
}

func TestResumeAfterReject(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "a ok"},
		"c": {Status: worker.StatusSucceeded, Summary: "c ok"},
	})
	// upstream/downstream stages use the default "fake" worker
	p := &Pipeline{
		ID: "gate-resume",
		Stages: []Stage{
			{ID: "a"},
			{ID: "gate", Worker: "manual", DependsOn: []string{"a"}},
			{ID: "c", DependsOn: []string{"gate"}},
		},
	}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{TemplateID: "gate-resume", Pipeline: p, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	if err := eng.Reject(runID, "gate", "not ready"); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusFailed {
		t.Fatalf("run status=%s want failed", run.Status)
	}

	// Resume should move the run back to blocked and the gate to waiting approval.
	if err := eng.ResumeRun(ctx, runID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	run, _ = eng.Store.GetRun(runID)
	if run.Status != store.RunStatusBlocked {
		t.Fatalf("after resume run=%s want blocked", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["gate"].Status != store.StageStatusWaitingApproval {
		t.Fatalf("gate=%s want waiting_approval", sm["gate"].Status)
	}

	// Approve and finish.
	if err := eng.Approve(runID, "gate", "ok"); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}
	run, _ = eng.Store.GetRun(runID)
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("after approve run=%s want succeeded", run.Status)
	}
}

func TestResumeAfterCancelBlocked(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "a ok"},
	})
	p := &Pipeline{
		ID: "cancel-resume",
		Stages: []Stage{
			{ID: "a"},
			{ID: "gate", Worker: "manual", DependsOn: []string{"a"}},
			{ID: "c", DependsOn: []string{"gate"}},
		},
	}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{TemplateID: "cancel-resume", Pipeline: p, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	if err := eng.Cancel(runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusCancelled {
		t.Fatalf("precondition run=%s want cancelled", run.Status)
	}

	// Resume should un-skip the gate and run should block again waiting for approval.
	if err := eng.ResumeRun(ctx, runID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	run, _ = eng.Store.GetRun(runID)
	if run.Status != store.RunStatusBlocked {
		t.Fatalf("after resume run=%s want blocked", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["gate"].Status != store.StageStatusWaitingApproval {
		t.Fatalf("gate=%s want waiting_approval", sm["gate"].Status)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestValidateTemplateDrift(t *testing.T) {
	eng, _ := newTestEngine(t, nil)
	pl := &Pipeline{Stages: []Stage{{ID: "intake"}, {ID: "implement"}}}
	// DB has an extra stage "open_pr" not in template
	stages := []store.StageRun{
		{StageID: "intake", Worker: "intake"},
		{StageID: "implement", Worker: "claude"},
		{StageID: "open_pr", Worker: "shell"},
	}
	err := eng.validateTemplate("a1b2c3d4", pl, stages)
	if err == nil || !strings.Contains(err.Error(), "open_pr") {
		t.Fatalf("want drift error naming open_pr, got %v", err)
	}
}

func TestArchiveStageArtifacts(t *testing.T) {
	runDir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(runDir, "logs"), 0o755))
	must(t, os.MkdirAll(filepath.Join(runDir, "artifacts", "implement"), 0o755))
	must(t, os.WriteFile(filepath.Join(runDir, "logs", "implement.log"), []byte("old log"), 0o644))
	must(t, os.WriteFile(filepath.Join(runDir, "artifacts", "implement", "out.txt"), []byte("old art"), 0o644))

	ts := time.Date(2026, 8, 26, 17, 0, 0, 0, time.UTC)
	if err := archiveStageArtifacts(runDir, []string{"implement", "missing"}, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "logs", "implement.log")); !os.IsNotExist(err) {
		t.Fatalf("live log should be moved")
	}
	arch := filepath.Join(runDir, ".recovery", recoveryStamp(ts), "implement", "implement.log")
	if b, err := os.ReadFile(arch); err != nil || string(b) != "old log" {
		t.Fatalf("archived log missing: %v", err)
	}
}

func TestValidateWorkersMissing(t *testing.T) {
	eng, _ := newTestEngine(t, nil) // registry has no "ghost" worker
	stages := []store.StageRun{
		{StageID: "intake", Worker: "intake"},
		{StageID: "implement", Worker: "ghost"},
	}
	err := eng.validateWorkers("a1b2c3d4", stages, false)
	if err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("want worker error naming ghost, got %v", err)
	}
}

func TestRetryFromFailedSetsParent(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{"impl": {Status: worker.StatusSucceeded, Summary: "ok"}})
	p := &Pipeline{ID: "t", Stages: []Stage{{ID: "impl", Worker: "fake"}}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }
	ctx := context.Background()
	parent, _ := eng.StartRun(ctx, StartParams{TemplateID: "t", Pipeline: p, CWD: dir, SpecContent: "do the thing", BaseSHA: "original-base-sha"})
	_ = eng.RunUntilBlockOrDone(ctx, parent)
	// force parent to failed for the guard
	_ = eng.Store.UpdateRunStatus(parent, store.RunStatusFailed)

	res, err := eng.RetryRun(ctx, parent, RetryParams{Agent: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	child, _ := eng.Store.GetRun(res.RunID)
	if child.ParentRunID != parent {
		t.Fatalf("parent=%q want %q", child.ParentRunID, parent)
	}
	if child.BaseSHA != "original-base-sha" {
		t.Fatalf("retry base=%q want original base original-base-sha", child.BaseSHA)
	}
	if child.Agent != "shell" {
		t.Fatalf("agent override not applied: %q", child.Agent)
	}
	if child.Status != store.RunStatusSucceeded {
		t.Fatalf("child run=%s want succeeded", child.Status)
	}
}

func TestRetrySDLCDiscardsParentArtifacts(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "ok"},
	})
	p := &Pipeline{ID: "sdlc", Stages: []Stage{{ID: "implement", Worker: "fake"}}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }
	ctx := context.Background()

	parent, err := eng.StartRun(ctx, StartParams{
		TemplateID:  "sdlc",
		Pipeline:    p,
		CWD:         dir,
		SpecContent: "ship the task",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(ctx, parent); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.UpdateRunStatus(parent, store.RunStatusFailed); err != nil {
		t.Fatal(err)
	}
	parentRun, err := eng.Store.GetRun(parent)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(parentRun.RunDir, "artifacts", "plan", "summary"), "parent-only plan")

	res, err := eng.RetryRun(ctx, parent, RetryParams{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := eng.Store.GetRun(res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	childPlan := filepath.Join(child.RunDir, "artifacts", "plan", "summary")
	if _, err := os.Stat(childPlan); !os.IsNotExist(err) {
		t.Fatalf("child retry copied parent plan artifact: stat err=%v", err)
	}
}

func TestRetrySDLCHintWarning(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "ok"},
	})
	p := &Pipeline{ID: "sdlc", Stages: []Stage{{ID: "implement", Worker: "fake"}}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }
	ctx := context.Background()

	parent, err := eng.StartRun(ctx, StartParams{
		TemplateID:  "sdlc-headless",
		Pipeline:    p,
		CWD:         dir,
		SpecContent: "ship the task",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(ctx, parent); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store.UpdateRunStatus(parent, store.RunStatusFailed); err != nil {
		t.Fatal(err)
	}

	res, err := eng.RetryRun(ctx, parent, RetryParams{})
	if err != nil {
		t.Fatal(err)
	}
	if !containsWarning(res.Warnings, "retry starts a new run; plan/design artifacts are not copied from the parent run") {
		t.Fatalf("warnings=%v, want SDLC retry artifact hint", res.Warnings)
	}
}

func TestRetryFromSucceededRequiresForce(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{"impl": {Status: worker.StatusSucceeded, Summary: "ok"}})
	p := &Pipeline{ID: "t", Stages: []Stage{{ID: "impl", Worker: "fake"}}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }
	ctx := context.Background()
	parent, _ := eng.StartRun(ctx, StartParams{TemplateID: "t", Pipeline: p, CWD: dir, SpecContent: "x"})
	_ = eng.RunUntilBlockOrDone(ctx, parent) // succeeds

	if _, err := eng.RetryRun(ctx, parent, RetryParams{}); err == nil {
		t.Fatal("retry of succeeded run without --force should error")
	}
	res, err := eng.RetryRun(ctx, parent, RetryParams{Force: true})
	if err != nil {
		t.Fatalf("forced retry: %v", err)
	}
	if res.RunID == parent {
		t.Fatal("retry must create a new run id")
	}
}

func TestResumeFromImplementPreservesDesignArtifact(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.Concurrency = 1
	scripted := &scriptedWorker{
		seq: map[string][]worker.Result{
			"plan":      {{Status: worker.StatusSucceeded, Summary: "plan ok"}},
			"design":    {{Status: worker.StatusSucceeded, Summary: "design ok", Outputs: map[string]string{"summary": "design artifact"}}},
			"implement": {{Status: worker.StatusFailed, Summary: "boom"}, {Status: worker.StatusSucceeded, Summary: "implemented", Outputs: map[string]string{"summary": "implementation artifact"}}},
		},
		calls: map[string]int{},
	}
	eng.Registry.Register("scripted", scripted)

	p := &Pipeline{
		ID: "sdlc",
		Stages: []Stage{
			{ID: "plan", Worker: "scripted", Outputs: []string{"summary"}},
			{ID: "design", Worker: "scripted", DependsOn: []string{"plan"}, Outputs: []string{"summary"}},
			{ID: "implement", Worker: "scripted", DependsOn: []string{"design"}, Outputs: []string{"summary"}},
		},
	}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }
	ctx := context.Background()

	runID, err := eng.StartRun(ctx, StartParams{TemplateID: "sdlc", Pipeline: p, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed {
		t.Fatalf("precondition run=%s want failed", run.Status)
	}
	designPath := filepath.Join(run.RunDir, "artifacts", "design", "summary")
	before, err := os.ReadFile(designPath)
	if err != nil {
		t.Fatalf("read design artifact before resume: %v", err)
	}

	if err := eng.ResumeRun(ctx, runID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	after, err := os.ReadFile(designPath)
	if err != nil {
		t.Fatalf("read design artifact after resume: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("design artifact changed: before %q after %q", before, after)
	}
	run, err = eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("after resume run=%s want succeeded", run.Status)
	}
}

func TestResumeUsesPersistedPlanWorker(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.Concurrency = 1
	scripted := &scriptedWorker{
		seq: map[string][]worker.Result{
			"plan": {{Status: worker.StatusFailed, Summary: "boom"}, {Status: worker.StatusSucceeded, Summary: "plan ok"}},
		},
		calls: map[string]int{},
	}
	eng.Registry.Register("persisted", scripted)

	initial := &Pipeline{ID: "sdlc", Stages: []Stage{{ID: "plan", Worker: "persisted", Outputs: []string{"summary"}}}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return initial, nil }
	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{TemplateID: "sdlc", Pipeline: initial, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed {
		t.Fatalf("precondition run=%s want failed", run.Status)
	}

	reloaded := &Pipeline{ID: "sdlc", Stages: []Stage{{ID: "plan", Worker: "template-only", Outputs: []string{"summary"}}}}
	eng2 := NewEngine(eng.Store, eng.Registry, eng.Cfg)
	eng2.RetryBackoff = 0
	eng2.TemplateLoader = func(id string) (*Pipeline, error) { return reloaded, nil }
	if err := eng2.ResumeRun(ctx, runID); err != nil {
		t.Fatalf("resume: %v", err)
	}
	run, err = eng2.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("after resume run=%s want succeeded", run.Status)
	}
	if scripted.calls["plan"] != 2 {
		t.Fatalf("persisted plan worker calls=%d want 2", scripted.calls["plan"])
	}
}

func TestRetryPreflightUsesResolvedParentBranch(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{"impl": {Status: worker.StatusSucceeded, Summary: "ok"}})
	p := &Pipeline{ID: "t", Stages: []Stage{{ID: "impl", Worker: "fake"}}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }
	ctx := context.Background()

	parent, err := eng.StartRun(ctx, StartParams{TemplateID: "t", Pipeline: p, CWD: dir, SpecContent: "parent spec"})
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.RunUntilBlockOrDone(ctx, parent)
	if err := eng.Store.UpdateRunStatus(parent, store.RunStatusFailed); err != nil {
		t.Fatal(err)
	}

	parentRun, err := eng.Store.GetRun(parent)
	if err != nil {
		t.Fatal(err)
	}
	wantBranch, err := issue.ResolveBranch(parentRun.IssueRef, parentRun.ID, parentRun.ParentRunID, func(id string) (string, string, string, error) {
		r, err := eng.Store.GetRun(id)
		if err != nil {
			return "", "", "", err
		}
		return r.IssueRef, r.ID, r.ParentRunID, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	origPreflight := gitPreflight
	t.Cleanup(func() { gitPreflight = origPreflight })
	var gotBranch string
	gitPreflight = func(cwd, branch string) []string {
		gotBranch = branch
		return nil
	}

	if _, err := eng.RetryRun(ctx, parent, RetryParams{}); err != nil {
		t.Fatal(err)
	}
	if gotBranch != wantBranch {
		t.Fatalf("preflight branch=%q want %q", gotBranch, wantBranch)
	}
}
