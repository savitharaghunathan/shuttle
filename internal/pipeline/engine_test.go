package pipeline

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
	"github.com/savitharaghunathan/shuttle/internal/worker/workertest"
)

func newTestEngine(t *testing.T, results map[string]worker.Result) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()

	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("fake", workertest.NewFakeWorker(results))

	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:       filepath.Join(dir, ".shuttle"),
		Concurrency:    2,
		DefaultWorker:  "fake",
		DefaultTimeout: 5 * time.Minute,
	}

	eng := NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0
	return eng, dir
}

func noOpWorktreeManager() *WorktreeManager {
	return newWorktreeManager(func(context.Context, string, ...string) ([]byte, error) { return nil, nil })
}

func TestStartRunRequiresExplicitLocalExecutionConsent(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.AllowUnrestricted = false
	_, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "consent",
		Pipeline:   &Pipeline{ID: "consent", Stages: []Stage{{ID: "build"}}},
		CWD:        dir,
	})
	if err == nil || !strings.Contains(err.Error(), "explicit consent") {
		t.Fatalf("StartRun() error = %v, want explicit consent error", err)
	}
	runs, listErr := eng.Store.ListRuns(store.ListRunsOpts{Limit: 10})
	if listErr != nil {
		t.Fatal(listErr)
	}
	if len(runs) != 0 {
		t.Fatalf("runs persisted without consent: %+v", runs)
	}
}

func TestTickRechecksConsentBeforeResumingLocalWorkers(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{"build": {Status: worker.StatusSucceeded, Summary: "built"}})
	pl := &Pipeline{ID: "consent", Stages: []Stage{{ID: "build", Worker: "fake"}}}
	eng.TemplateLoader = func(string) (*Pipeline, error) { return pl, nil }
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	eng.Cfg.AllowUnrestricted = false
	if _, err := eng.Tick(context.Background(), runID); err == nil || !strings.Contains(err.Error(), "explicit consent") {
		t.Fatalf("Tick() error = %v, want explicit consent error", err)
	}
	if got, err := eng.Store.GetRun(runID); err != nil || got.Status != store.RunStatusRunning {
		t.Fatalf("run status=%q err=%v; want running after rejected dispatch", got.Status, err)
	}
}

func TestRequiredSandboxOverridesUnrestrictedConsent(t *testing.T) {
	if caps := worker.LocalSandbox(); caps.FilesystemReadOnly && caps.RunDirWritable {
		t.Skip("platform provides the required sandbox backend")
	}
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.AllowUnrestricted = true
	eng.Cfg.LocalSandbox = true
	_, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "sandbox",
		Pipeline:   &Pipeline{ID: "sandbox", Stages: []Stage{{ID: "build"}}},
		CWD:        dir,
	})
	if err == nil || !strings.Contains(err.Error(), "local sandbox was required but is unavailable") {
		t.Fatalf("StartRun() error = %v, want unavailable sandbox error", err)
	}
}

func stageMap(t *testing.T, eng *Engine, runID string) map[string]store.StageRun {
	t.Helper()
	stages, err := eng.Store.GetStageRuns(runID)
	if err != nil {
		t.Fatal(err)
	}
	m := make(map[string]store.StageRun, len(stages))
	for _, sr := range stages {
		m[sr.StageID] = sr
	}
	return m
}

func TestStartRunRejectsMissingWorkerBeforePersistingRun(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	_, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "missing-worker",
		Pipeline:   &Pipeline{ID: "missing-worker", Stages: []Stage{{ID: "implement", Worker: "not-configured"}}},
		CWD:        dir,
	})
	if err == nil || !strings.Contains(err.Error(), `worker "not-configured" is not configured`) {
		t.Fatalf("StartRun() error = %v, want missing worker error", err)
	}
	runs, err := eng.Store.ListRuns(store.ListRunsOpts{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("persisted %d runs after rejected start", len(runs))
	}
}

func TestStartRunCreatesIsolatedWorktreeWithoutChangingRegisteredCheckout(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	userFile := filepath.Join(dir, "user-uncommitted.txt")
	if err := os.WriteFile(userFile, []byte("keep this"), 0o644); err != nil {
		t.Fatal(err)
	}
	eng, _ := newTestEngine(t, map[string]worker.Result{"implement": {Status: worker.StatusSucceeded, Summary: "ready"}})
	eng.Cfg.WorkRoot = filepath.Join(dir, ".shuttle")
	pl := &Pipeline{ID: "isolated", Stages: []Stage{{ID: "implement", Worker: "fake"}}}
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir, IssueRef: "acme/widget#42"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.CWD == dir || run.CWD != run.WorktreePath || run.RepoPath != dir {
		t.Fatalf("workspace paths: cwd=%q worktree=%q repo=%q", run.CWD, run.WorktreePath, run.RepoPath)
	}
	if _, err := os.Stat(run.WorktreePath); err != nil {
		t.Fatalf("worktree missing: %v", err)
	}
	if got, err := os.ReadFile(userFile); err != nil || string(got) != "keep this" {
		t.Fatalf("registered checkout file=%q err=%v", got, err)
	}
	if head, err := currentHeadCommit(run.CWD); err != nil || head != run.BaseSHA {
		t.Fatalf("worktree HEAD=%q err=%v, base=%s", head, err, run.BaseSHA)
	}
	if status, err := runGitWorktreeCommand(context.Background(), run.CWD, "status", "--porcelain"); err != nil || strings.TrimSpace(string(status)) != "" {
		t.Fatalf("new worktree status=%q err=%v; want clean", status, err)
	}
}

func TestStartRunRejectsReservedTargetBranch(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	eng, _ := newTestEngine(t, map[string]worker.Result{"implement": {Status: worker.StatusSucceeded}})
	eng.Cfg.WorkRoot = filepath.Join(dir, ".shuttle")
	pl := &Pipeline{ID: "reserved", Stages: []Stage{{ID: "implement", Worker: "fake"}}}
	firstID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir, IssueRef: "acme/widget#42"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir, IssueRef: "acme/widget#42"})
	if err == nil || !strings.Contains(err.Error(), firstID) || !strings.Contains(err.Error(), "reserved by run") {
		t.Fatalf("second StartRun() error=%v, want actionable reservation conflict for %s", err, firstID)
	}
	runs, err := eng.Store.ListRuns(store.ListRunsOpts{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].ID != firstID {
		t.Fatalf("runs=%v, want only owner %s", runs, firstID)
	}
}

func TestDifferentIssuesReceiveIndependentWorktrees(t *testing.T) {
	dir := setupRepoWithOrigin(t, "main")
	eng, _ := newTestEngine(t, map[string]worker.Result{"implement": {Status: worker.StatusSucceeded}})
	firstPipeline := &Pipeline{ID: "independent-a", Stages: []Stage{{ID: "implement", Worker: "fake"}}}
	secondPipeline := &Pipeline{ID: "independent-b", Stages: []Stage{{ID: "implement", Worker: "fake"}}}
	firstID, err := eng.StartRun(context.Background(), StartParams{TemplateID: firstPipeline.ID, Pipeline: firstPipeline, CWD: dir, IssueRef: "acme/widget#42"})
	if err != nil {
		t.Fatal(err)
	}
	secondID, err := eng.StartRun(context.Background(), StartParams{TemplateID: secondPipeline.ID, Pipeline: secondPipeline, CWD: dir, IssueRef: "acme/widget#43"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := eng.Store.GetRun(firstID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := eng.Store.GetRun(secondID)
	if err != nil {
		t.Fatal(err)
	}
	if first.WorktreePath == second.WorktreePath || first.CWD == second.CWD {
		t.Fatalf("runs share workspace: first=%q second=%q", first.CWD, second.CWD)
	}
	if err := os.WriteFile(filepath.Join(first.CWD, "private-change.txt"), []byte("issue 42"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(second.CWD, "private-change.txt")); !os.IsNotExist(err) {
		t.Fatalf("issue 43 saw issue 42's workspace file: stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "private-change.txt")); !os.IsNotExist(err) {
		t.Fatalf("registered checkout saw worktree file: stat err=%v", err)
	}
}

func TestStartRunRejectsUnreadableGitBaseCommit(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	origIsGitRepo, origGetHeadCommit := isGitRepo, getHeadCommit
	isGitRepo = func(string) bool { return true }
	getHeadCommit = func(string) (string, error) { return "", fmt.Errorf("head unavailable") }
	t.Cleanup(func() { isGitRepo, getHeadCommit = origIsGitRepo, origGetHeadCommit })
	_, err := eng.StartRun(context.Background(), StartParams{TemplateID: "t", Pipeline: &Pipeline{ID: "t", Stages: []Stage{{ID: "build", Worker: "fake"}}}, CWD: dir})
	if err == nil || !strings.Contains(err.Error(), "read base commit") {
		t.Fatalf("StartRun() error=%v", err)
	}
	runs, err := eng.Store.ListRuns(store.ListRunsOpts{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("persisted %d runs without base SHA", len(runs))
	}
}

func TestFailRunPersistsDriverCause(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	runID, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "driver-failure",
		Pipeline:   &Pipeline{ID: "driver-failure", Stages: []Stage{{ID: "work", Worker: "fake"}}},
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.FailRun(runID, "driver exploded"); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed {
		t.Fatalf("run status=%q want failed", run.Status)
	}
	stage := stageMap(t, eng, runID)["work"]
	if stage.Status != store.StageStatusFailed || stage.Summary == nil || *stage.Summary != "driver exploded" {
		t.Fatalf("failed stage = %+v", stage)
	}
}

func TestUnconfiguredTestIsSkippedForGatedRunAndFailsHeadlessRun(t *testing.T) {
	for _, tc := range []struct {
		template string
		want     store.StageStatus
	}{
		{template: "pr-factory", want: store.StageStatusSkipped},
		{template: "pr-factory-headless", want: store.StageStatusFailed},
	} {
		t.Run(tc.template, func(t *testing.T) {
			eng, dir := newTestEngine(t, nil)
			eng.Cfg.Test.Command = nil
			pl := &Pipeline{ID: tc.template, Stages: []Stage{{ID: "test", Worker: "shell"}}}
			runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: tc.template, Pipeline: pl, CWD: dir})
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
			stage := stageMap(t, eng, runID)["test"]
			if stage.Status != tc.want {
				t.Fatalf("test status=%q want %q", stage.Status, tc.want)
			}
			if stage.Summary == nil || !strings.Contains(*stage.Summary, "test.command") {
				t.Fatalf("test summary=%v", stage.Summary)
			}
			if tc.want == store.StageStatusFailed && run.Status != store.RunStatusFailed {
				t.Fatalf("run status=%q want failed", run.Status)
			}
		})
	}
}

func TestWorkerRegistrySelectedPerRun(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.DefaultWorker = worker.RemoteAgent
	eng.Cfg.Ate.Endpoint = "localhost:8443"
	eng.Cfg.Ate.Atespace = "shuttle"
	eng.Cfg.Ate.ActorTemplate = "claude"
	eng.Cfg.Ate.TaskURL = "http://localhost:8000"
	local := worker.NewRegistry(nil)
	local.Register(worker.RemoteAgent, workertest.NewFakeWorker(map[string]worker.Result{"agent": {Status: worker.StatusSucceeded, Summary: "local"}, "review": {Status: worker.StatusSucceeded, Summary: "local"}}))
	remote := worker.NewRegistry(nil)
	remote.Register(worker.RemoteAgent, workertest.NewFakeWorker(map[string]worker.Result{"agent": {Status: worker.StatusSucceeded, Summary: "remote"}, "review": {Status: worker.StatusSucceeded, Summary: "remote"}}))
	eng.Registry = local
	eng.SetRemoteRegistry(remote)
	origOriginRemoteURL := originRemoteURL
	originRemoteURL = func(string) (string, error) { return "https://github.com/acme/demo.git", nil }
	t.Cleanup(func() { originRemoteURL = origOriginRemoteURL })
	pl := &Pipeline{ID: "route-test", Stages: []Stage{{ID: "agent"}, {ID: "review", ReadOnly: true, DependsOn: []string{"agent"}}}}

	for _, tc := range []struct {
		remote bool
		want   string
	}{{false, "local"}, {true, "remote"}, {false, "local"}} {
		runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: "route-test", Pipeline: pl, CWD: dir, Remote: tc.remote})
		if err != nil {
			t.Fatal(err)
		}
		if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
			t.Fatal(err)
		}
		stages := stageMap(t, eng, runID)
		for _, id := range []string{"agent", "review"} {
			stage := stages[id]
			if stage.Summary == nil || *stage.Summary != tc.want {
				got := "<nil>"
				if stage.Summary != nil {
					got = *stage.Summary
				}
				t.Fatalf("remote=%v stage=%s summary=%q want %q", tc.remote, id, got, tc.want)
			}
		}
	}
}

type routingWorker struct {
	label   string
	entered chan<- string
	release <-chan struct{}
}

func (w routingWorker) Name() string { return w.label }
func (w routingWorker) Execute(ctx context.Context, _ worker.Request) (worker.Result, error) {
	w.entered <- w.label
	select {
	case <-w.release:
		return worker.Result{Status: worker.StatusSucceeded, Summary: w.label}, nil
	case <-ctx.Done():
		return worker.Result{Status: worker.StatusFailed}, ctx.Err()
	}
}

func TestConcurrentLocalAndRemoteRunsUseTheirOwnRegistries(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.DefaultWorker = worker.RemoteAgent
	eng.Cfg.Ate.Endpoint, eng.Cfg.Ate.Atespace, eng.Cfg.Ate.ActorTemplate, eng.Cfg.Ate.TaskURL = "localhost:8443", "shuttle", "claude", "http://localhost:8000"
	entered := make(chan string, 2)
	release := make(chan struct{})
	local, remote := worker.NewRegistry(nil), worker.NewRegistry(nil)
	local.Register(worker.RemoteAgent, routingWorker{label: "local", entered: entered, release: release})
	remote.Register(worker.RemoteAgent, routingWorker{label: "remote", entered: entered, release: release})
	eng.Registry = local
	eng.SetRemoteRegistry(remote)
	origOriginRemoteURL := originRemoteURL
	originRemoteURL = func(string) (string, error) { return "https://github.com/acme/demo.git", nil }
	t.Cleanup(func() { originRemoteURL = origOriginRemoteURL })
	pl := &Pipeline{ID: "concurrent-route", Stages: []Stage{{ID: "agent", ReadOnly: true}}}
	localID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	remoteID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: dir, Remote: true})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- eng.RunUntilBlockOrDone(context.Background(), localID) }()
	go func() { done <- eng.RunUntilBlockOrDone(context.Background(), remoteID) }()
	seen := map[string]bool{}
	for range 2 {
		seen[<-entered] = true
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if !seen["local"] || !seen["remote"] {
		t.Fatalf("worker routing = %v", seen)
	}
}

func TestCustomDeliveryWorkerDoesNotClaimDeliveredSHA(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	eng, _ := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "implemented"},
		"test":      {Status: worker.StatusSucceeded, Summary: "tests passed"},
		"ship":      {Status: worker.StatusSucceeded, Summary: "delivered"},
	})
	eng.Cfg.Test.Command = []string{"echo", "check"}
	pl := &Pipeline{ID: "candidate", Stages: []Stage{
		{ID: "implement", Worker: "fake"},
		{ID: "test", Worker: "fake", DependsOn: []string{"implement"}},
		{ID: "approve_pr", Worker: "manual", DependsOn: []string{"test"}},
		{ID: "ship", Worker: "fake", DependsOn: []string{"approve_pr"}},
	}}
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
		t.Fatalf("before approval candidate=%q checked=%q", run.CandidateSHA, run.CheckedSHA)
	}
	if err := eng.Approve(runID, "approve_pr", "approved"); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err = eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed || run.ApprovedSHA != run.CandidateSHA || run.DeliveredSHA != "" {
		t.Fatalf("status=%q candidate=%q checked=%q approved=%q delivered=%q", run.Status, run.CandidateSHA, run.CheckedSHA, run.ApprovedSHA, run.DeliveredSHA)
	}
}

type localCommitWorker struct{ t *testing.T }

func (w localCommitWorker) Name() string { return "local-commit" }

func (w localCommitWorker) Execute(ctx context.Context, req worker.Request) (worker.Result, error) {
	if req.StageID != "implement" {
		return worker.Result{Status: worker.StatusSucceeded, Summary: "ok"}, nil
	}
	if err := ctx.Err(); err != nil {
		return worker.Result{Status: worker.StatusFailed}, err
	}
	runGitTestCommand(w.t, req.WorkDir, "checkout", "-B", req.Branch)
	if err := os.WriteFile(filepath.Join(req.WorkDir, "local-change.txt"), []byte("local change "+req.RunID+"\n"), 0o644); err != nil {
		return worker.Result{Status: worker.StatusFailed}, err
	}
	runGitTestCommand(w.t, req.WorkDir, "add", "local-change.txt")
	runGitTestCommand(w.t, req.WorkDir, "-c", "user.name=Shuttle Test", "-c", "user.email=shuttle-test@example.invalid", "commit", "-m", "local implementation")
	return worker.Result{Status: worker.StatusSucceeded, Summary: "implemented locally"}, nil
}

func TestLocalDeliveryModesNeedNoRemoteAndExportVerifiedOutputs(t *testing.T) {
	for _, mode := range []string{"branch", "patch"} {
		t.Run(mode, func(t *testing.T) {
			oldRemote := getRemoteBranchCommit
			oldGH := preflightGHRunner
			t.Cleanup(func() { getRemoteBranchCommit, preflightGHRunner = oldRemote, oldGH })
			getRemoteBranchCommit = func(string, string) (string, bool, error) {
				t.Fatal("local delivery queried a remote branch")
				return "", false, nil
			}
			preflightGHRunner = ghRunnerFunc(func(string, ...string) ([]byte, error) { t.Fatal("local delivery ran gh preflight"); return nil, nil })
			repoPath, baseSHA := initWorktreeTestRepo(t)
			eng, _ := newTestEngine(t, nil)
			eng.Registry.Register("local-commit", localCommitWorker{t: t})
			eng.Cfg.Test.Command = []string{"true"}
			pl := &Pipeline{ID: "local-delivery", Stages: []Stage{
				{ID: "implement", Worker: "local-commit"},
				{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
				{ID: "open_pr", Worker: "shell", DependsOn: []string{"test"}},
			}}
			runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: repoPath, IssueRef: "acme/widget#42", DeliveryMode: mode})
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
			branch := "shuttle/issue-42"
			if run.Status != store.RunStatusSucceeded || run.DeliveryMode != mode || run.CandidateSHA == "" || run.DeliveredSHA != run.CandidateSHA {
				t.Fatalf("run status=%s mode=%s candidate=%s delivered=%s", run.Status, run.DeliveryMode, run.CandidateSHA, run.DeliveredSHA)
			}
			if run.BaseSHA != baseSHA {
				t.Fatalf("base SHA=%s want %s", run.BaseSHA, baseSHA)
			}
			if got := runGitTestCommand(t, repoPath, "remote"); got != "" {
				t.Fatalf("test fixture unexpectedly has remote %q", got)
			}
			if got := runGitTestCommand(t, repoPath, "status", "--porcelain"); got != "" {
				t.Fatalf("original checkout is dirty: %s", got)
			}
			if got := runGitTestCommand(t, repoPath, "branch", "--list", branch); strings.TrimSpace(got) == "" {
				t.Fatalf("verified local branch %q was not retained", branch)
			}
			if _, err := os.Stat(filepath.Join(run.RunDir, "artifacts", "delivery.json")); err != nil {
				t.Fatalf("delivery metadata missing: %v", err)
			}
			if mode == "patch" {
				patch := filepath.Join(run.RunDir, "artifacts", "delivery.patch")
				if _, err := os.Stat(patch); err != nil {
					t.Fatalf("delivery patch missing: %v", err)
				}
				if out := runGitTestCommand(t, repoPath, "apply", "--check", patch); out != "" {
					t.Fatalf("git apply --check output=%q", out)
				}
			} else if _, err := os.Stat(filepath.Join(run.RunDir, "artifacts", "delivery.patch")); !os.IsNotExist(err) {
				t.Fatalf("branch mode unexpectedly created patch: %v", err)
			}
		})
	}
}

type cancelLocalWorker struct{ started chan struct{} }

func (w cancelLocalWorker) Name() string { return "cancel-local" }

func (w cancelLocalWorker) Execute(ctx context.Context, req worker.Request) (worker.Result, error) {
	close(w.started)
	<-ctx.Done()
	return worker.Result{Status: worker.StatusFailed}, ctx.Err()
}

func TestLocalDeliveryFailedCheckDoesNotPublishAndRetryKeepsMode(t *testing.T) {
	repoPath, _ := initWorktreeTestRepo(t)
	eng, _ := newTestEngine(t, nil)
	eng.Registry.Register("local-commit", localCommitWorker{t: t})
	eng.Cfg.Test.Command = []string{"sh", "-c", "exit 1"}
	pl := &Pipeline{ID: "local-retry", Stages: []Stage{
		{ID: "implement", Worker: "local-commit"},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
		{ID: "open_pr", Worker: "shell", DependsOn: []string{"test"}},
	}}
	eng.TemplateLoader = func(id string) (*Pipeline, error) { return pl, nil }
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: repoPath, IssueRef: "acme/widget#42", SpecContent: "local retry spec", DeliveryMode: "patch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	parent, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if parent.Status != store.RunStatusFailed || parent.DeliveryMode != "patch" || parent.CandidateSHA == "" || parent.DeliveredSHA != "" {
		t.Fatalf("failed check run status=%s mode=%s candidate=%s delivered=%s", parent.Status, parent.DeliveryMode, parent.CandidateSHA, parent.DeliveredSHA)
	}
	if _, err := os.Stat(filepath.Join(parent.RunDir, "artifacts", "delivery.patch")); !os.IsNotExist(err) {
		t.Fatalf("failed checks produced a delivery patch: %v", err)
	}
	eng.Cfg.Test.Command = []string{"true"}
	retry, err := eng.RetryRun(context.Background(), runID, RetryParams{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := eng.Store.GetRun(retry.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if child.DeliveryMode != "patch" || child.CandidateSHA == "" || child.DeliveredSHA != child.CandidateSHA {
		t.Fatalf("retry mode=%q want patch", child.DeliveryMode)
	}
	if _, err := os.Stat(filepath.Join(child.RunDir, "artifacts", "delivery.patch")); err != nil {
		t.Fatalf("retry did not export patch: %v", err)
	}
}

func TestLocalRetryRestoresParentBranchWhenChildCreationFails(t *testing.T) {
	repoPath, _ := initWorktreeTestRepo(t)
	eng, _ := newTestEngine(t, nil)
	eng.Registry.Register("local-commit", localCommitWorker{t: t})
	eng.Cfg.Test.Command = []string{"sh", "-c", "exit 1"}
	pl := &Pipeline{ID: "local-retry-rollback", Stages: []Stage{
		{ID: "implement", Worker: "local-commit"},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
		{ID: "open_pr", Worker: "shell", DependsOn: []string{"test"}},
	}}
	eng.TemplateLoader = func(string) (*Pipeline, error) { return pl, nil }
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: repoPath, IssueRef: "acme/widget#43", SpecContent: "local retry rollback spec", DeliveryMode: "branch"})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	parent, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if parent.CandidateSHA == "" {
		t.Fatal("failed parent did not capture its local candidate")
	}

	eng.Cfg.Test.Command = []string{"true"}
	eng.Worktrees = newWorktreeManager(func(context.Context, string, ...string) ([]byte, error) {
		return nil, fmt.Errorf("injected child worktree creation failure")
	})
	if _, err := eng.RetryPrepare(context.Background(), runID, RetryParams{}); err == nil || !strings.Contains(err.Error(), "injected child worktree creation failure") {
		t.Fatalf("RetryPrepare error = %v, want injected worktree creation failure", err)
	}
	if err := verifyLocalCandidate(parent.CWD, "shuttle/issue-43", parent.CandidateSHA); err != nil {
		t.Fatalf("failed retry did not restore parent candidate branch: %v", err)
	}

	eng.Worktrees = nil
	if _, err := eng.RetryRun(context.Background(), runID, RetryParams{}); err != nil {
		t.Fatalf("retry after rollback failed: %v", err)
	}
}

func TestCancelledLocalDeliveryDoesNotPublish(t *testing.T) {
	repoPath, _ := initWorktreeTestRepo(t)
	eng, _ := newTestEngine(t, nil)
	started := make(chan struct{})
	eng.Registry.Register("cancel-local", cancelLocalWorker{started: started})
	pl := &Pipeline{ID: "cancel-local", Stages: []Stage{
		{ID: "implement", Worker: "cancel-local"},
		{ID: "open_pr", Worker: "shell", DependsOn: []string{"implement"}},
	}}
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: repoPath, IssueRef: "acme/widget#42", DeliveryMode: "branch"})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- eng.RunUntilBlockOrDone(context.Background(), runID) }()
	<-started
	if err := eng.Cancel(runID); err != nil {
		t.Fatal(err)
	}
	<-done
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.DeliveredSHA != "" {
		t.Fatalf("cancelled run delivered %s", run.DeliveredSHA)
	}
	if _, err := os.Stat(filepath.Join(run.RunDir, "artifacts", "delivery.json")); !os.IsNotExist(err) {
		t.Fatalf("cancelled run produced delivery metadata: %v", err)
	}
}

func TestVerifiedDeliveryEvidenceMustMatchCandidate(t *testing.T) {
	if got, ok := verifiedDeliverySHA("pr: https://example.test/pull/1\nverified-head: abc123\n"); !ok || got != "abc123" {
		t.Fatalf("verifiedDeliverySHA() = %q, %v", got, ok)
	}
	if got, ok := verifiedDeliverySHA("custom ship succeeded"); ok || got != "" {
		t.Fatalf("custom delivery unexpectedly provided evidence: %q, %v", got, ok)
	}
}

func TestSkippedCheckIsNotRecordedAsCheckedCandidate(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	eng, _ := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "implemented"},
		"ship":      {Status: worker.StatusSucceeded, Summary: "delivered"},
	})
	eng.Cfg.Test.Command = nil
	pl := &Pipeline{ID: "pr-factory", Stages: []Stage{
		{ID: "implement", Worker: "fake"},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
		{ID: "approve_pr", Worker: "manual", DependsOn: []string{"test"}},
		{ID: "ship", Worker: "fake", DependsOn: []string{"approve_pr"}},
	}}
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
	if run.Status != store.RunStatusBlocked || run.CheckedSHA != "" {
		t.Fatalf("status=%q checked=%q", run.Status, run.CheckedSHA)
	}
	if stageMap(t, eng, runID)["test"].Status != store.StageStatusSkipped {
		t.Fatal("test stage was not visibly skipped")
	}
	if err := eng.Approve(runID, "approve_pr", "explicitly accepted skipped check"); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err = eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed || run.CheckedSHA != "" || run.ApprovedSHA != run.CandidateSHA || run.DeliveredSHA != "" {
		t.Fatalf("status=%q candidate=%q checked=%q approved=%q delivered=%q", run.Status, run.CandidateSHA, run.CheckedSHA, run.ApprovedSHA, run.DeliveredSHA)
	}
}

func TestApprovalRejectsBranchMovedWhileBlocked(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	eng, _ := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "implemented"},
		"test":      {Status: worker.StatusSucceeded, Summary: "tests passed"},
	})
	eng.Cfg.Test.Command = []string{"echo", "check"}
	pl := &Pipeline{ID: "pr-factory", Stages: []Stage{
		{ID: "implement", Worker: "fake"},
		{ID: "test", Worker: "fake", DependsOn: []string{"implement"}},
		{ID: "approve_pr", Worker: "manual", DependsOn: []string{"test"}},
	}}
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
	advanceRemoteBranch(t, dir, "shuttle/issue-42")
	if err := eng.Approve(runID, "approve_pr", "approve"); err == nil || !strings.Contains(err.Error(), "candidate branch shuttle/issue-42 moved") {
		t.Fatalf("Approve() error=%v, want moved branch error", err)
	}
	run, err = eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed || run.CheckedSHA != "" || run.ApprovedSHA != "" || run.CandidateSHA == "" {
		t.Fatalf("status=%q candidate=%q checked=%q approved=%q", run.Status, run.CandidateSHA, run.CheckedSHA, run.ApprovedSHA)
	}
}

func TestApprovalWithMismatchedCheckSHAFailsRunAndAllowsReverification(t *testing.T) {
	dir := setupRepoWithOrigin(t, "shuttle/issue-42")
	eng, _ := newTestEngine(t, map[string]worker.Result{"implement": {Status: worker.StatusSucceeded, Summary: "implemented"}, "test": {Status: worker.StatusSucceeded, Summary: "tests passed"}})
	eng.Cfg.Test.Command = []string{"echo", "check"}
	pl := &Pipeline{ID: "pr-factory", Stages: []Stage{{ID: "implement", Worker: "fake"}, {ID: "test", Worker: "fake", DependsOn: []string{"implement"}}, {ID: "approve_pr", Worker: "manual", DependsOn: []string{"test"}}}}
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
	run.CheckedSHA = "stale-check"
	if err := eng.Store.UpdateRunCommits(runID, run); err != nil {
		t.Fatal(err)
	}
	if err := eng.Approve(runID, "approve_pr", "approve"); err == nil || !strings.Contains(err.Error(), "resume to reverify") {
		t.Fatalf("Approve error=%v", err)
	}
	run, err = eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusFailed || run.CheckedSHA != "" || run.ApprovedSHA != "" {
		t.Fatalf("run=%+v", run)
	}
	if stageMap(t, eng, runID)["test"].Status != store.StageStatusFailed {
		t.Fatal("test stage was not failed for reverify")
	}
	if err := eng.ResumePrepare(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	if stageMap(t, eng, runID)["test"].Status != store.StageStatusReady {
		t.Fatal("resume did not restart verification")
	}
}

func advanceRemoteBranch(t *testing.T, dir, branch string) {
	t.Helper()
	repository, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repository.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Checkout(&gogit.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(branch)}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "advanced.txt")
	if err := os.WriteFile(path, []byte("moved"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("advanced.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("move branch", &gogit.CommitOptions{Author: &object.Signature{Name: "test", Email: "test@example.com", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	ref := plumbing.NewBranchReferenceName(branch)
	if err := repository.Push(&gogit.PushOptions{RemoteName: "origin", RefSpecs: []gitconfig.RefSpec{gitconfig.RefSpec(ref.String() + ":" + ref.String())}}); err != nil {
		t.Fatal(err)
	}
}

// Step 1 + 2: linear pipeline with three stages, all succeed via FakeWorker.
func TestLinearSuccess(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "a ok"},
		"b": {Status: worker.StatusSucceeded, Summary: "b ok"},
		"c": {Status: worker.StatusSucceeded, Summary: "c ok"},
	})

	p := &Pipeline{
		ID: "linear",
		Stages: []Stage{
			{ID: "a"},
			{ID: "b", DependsOn: []string{"a"}},
			{ID: "c", DependsOn: []string{"b"}},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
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
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("run status=%q want succeeded", run.Status)
	}

	sm := stageMap(t, eng, runID)
	for _, id := range []string{"a", "b", "c"} {
		if sm[id].Status != store.StageStatusSucceeded {
			t.Fatalf("stage %q status=%q want succeeded", id, sm[id].Status)
		}
		if sm[id].Attempt != 1 {
			t.Fatalf("stage %q attempt=%d want 1", id, sm[id].Attempt)
		}
	}
}

func TestRunWithSpecPathExecutesIntakeStage(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{})
	eng.Registry.Register("intake", worker.NewIntakeWorker())

	specPath := filepath.Join(dir, "task.md")
	if err := os.WriteFile(specPath, []byte("# Task\n"), 0o644); err != nil {
		t.Fatalf("write spec: %v", err)
	}

	p := &Pipeline{
		ID:     "intake",
		Stages: []Stage{{ID: "intake", Worker: "intake"}},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
		SpecPath:   specPath,
	})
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
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("run status=%q want succeeded", run.Status)
	}

	data, err := os.ReadFile(filepath.Join(run.RunDir, "artifacts", "spec"))
	if err != nil {
		t.Fatalf("read artifacts/spec: %v", err)
	}
	if string(data) != "# Task\n" {
		t.Fatalf("artifacts/spec=%q want copied spec", data)
	}
}

// Step 3: stage b fails → c is skipped, run is failed.
func TestFailureSkipsDownstream(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "a ok"},
		"b": {Status: worker.StatusFailed, Summary: "b boom"},
		"c": {Status: worker.StatusSucceeded, Summary: "c ok"},
	})

	p := &Pipeline{
		ID: "fail",
		Stages: []Stage{
			{ID: "a"},
			{ID: "b", DependsOn: []string{"a"}},
			{ID: "c", DependsOn: []string{"b"}},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusFailed {
		t.Fatalf("run status=%q want failed", run.Status)
	}

	sm := stageMap(t, eng, runID)
	if sm["a"].Status != store.StageStatusSucceeded {
		t.Fatalf("a status=%q want succeeded", sm["a"].Status)
	}
	if sm["b"].Status != store.StageStatusFailed {
		t.Fatalf("b status=%q want failed", sm["b"].Status)
	}
	if sm["c"].Status != store.StageStatusSkipped {
		t.Fatalf("c status=%q want skipped", sm["c"].Status)
	}
}

// Step 3b: retries exhausted — stage with retries=1 fails twice then run fails.
func TestRetryExhausted(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusFailed, Summary: "always fails"},
	})

	p := &Pipeline{
		ID: "retry",
		Stages: []Stage{
			{ID: "a", Retries: 1},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusFailed {
		t.Fatalf("run status=%q want failed", run.Status)
	}

	sm := stageMap(t, eng, runID)
	if sm["a"].Status != store.StageStatusFailed {
		t.Fatalf("a status=%q want failed", sm["a"].Status)
	}
	if sm["a"].Attempt != 2 {
		t.Fatalf("a attempt=%d want 2 (1 original + 1 retry)", sm["a"].Attempt)
	}
}

// Step 4a: manual gate blocks, approve unblocks and run succeeds.
func TestGateApprove(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "a ok"},
		"c": {Status: worker.StatusSucceeded, Summary: "c ok"},
	})

	p := &Pipeline{
		ID: "gate-approve",
		Stages: []Stage{
			{ID: "a"},
			{ID: "gate", Worker: "manual", DependsOn: []string{"a"}},
			{ID: "c", DependsOn: []string{"gate"}},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusBlocked {
		t.Fatalf("run status=%q want blocked", run.Status)
	}

	sm := stageMap(t, eng, runID)
	if sm["gate"].Status != store.StageStatusWaitingApproval {
		t.Fatalf("gate status=%q want waiting_approval", sm["gate"].Status)
	}

	if err := eng.Approve(runID, "gate", "LGTM"); err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ = eng.Store.GetRun(runID)
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("run status=%q want succeeded after approve", run.Status)
	}

	approvalFile := filepath.Join(run.RunDir, "approvals", "gate.md")
	data, err := os.ReadFile(approvalFile)
	if err != nil {
		t.Fatalf("read approval: %v", err)
	}
	if string(data) != "LGTM" {
		t.Fatalf("approval content=%q want LGTM", string(data))
	}
}

// Step 4b: manual gate blocks, reject → run failed, downstream skipped.
func TestGateReject(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "a ok"},
	})

	p := &Pipeline{
		ID: "gate-reject",
		Stages: []Stage{
			{ID: "a"},
			{ID: "gate", Worker: "manual", DependsOn: []string{"a"}},
			{ID: "c", DependsOn: []string{"gate"}},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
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
		t.Fatalf("run status=%q want failed", run.Status)
	}

	sm := stageMap(t, eng, runID)
	if sm["gate"].Status != store.StageStatusRejected {
		t.Fatalf("gate status=%q want rejected", sm["gate"].Status)
	}
	if sm["c"].Status != store.StageStatusSkipped {
		t.Fatalf("c status=%q want skipped", sm["c"].Status)
	}
}

// Step 5: cancel a blocked run → waiting_approval and pending become skipped, run cancelled.
func TestCancel(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "a ok"},
	})

	p := &Pipeline{
		ID: "cancel",
		Stages: []Stage{
			{ID: "a"},
			{ID: "gate", Worker: "manual", DependsOn: []string{"a"}},
			{ID: "c", DependsOn: []string{"gate"}},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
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
		t.Fatalf("run status=%q want cancelled", run.Status)
	}

	sm := stageMap(t, eng, runID)
	if sm["a"].Status != store.StageStatusSucceeded {
		t.Fatalf("a status=%q want succeeded", sm["a"].Status)
	}
	if sm["gate"].Status != store.StageStatusSkipped {
		t.Fatalf("gate status=%q want skipped", sm["gate"].Status)
	}
	if sm["c"].Status != store.StageStatusSkipped {
		t.Fatalf("c status=%q want skipped", sm["c"].Status)
	}
}

// Cancel interrupts an in-flight slow Execute via context cancellation.
func TestCancelInterruptsExecute(t *testing.T) {
	fw := workertest.NewFakeWorker(map[string]worker.Result{
		"slow": {Status: worker.StatusSucceeded, Summary: "done"},
	})
	fw.Delay = 10 * time.Second

	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("fake", fw)

	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:      filepath.Join(dir, ".shuttle"),
		Concurrency:   2,
		DefaultWorker: "fake",
	}

	eng := NewEngine(s, reg, cfg)

	p := &Pipeline{
		ID:     "cancel-inflight",
		Stages: []Stage{{ID: "slow"}},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, tickErr := eng.Tick(ctx, runID)
		done <- tickErr
	}()

	// Give Tick time to start Execute
	time.Sleep(100 * time.Millisecond)

	if err := eng.Cancel(runID); err != nil {
		t.Fatal(err)
	}

	select {
	case tickErr := <-done:
		if tickErr != nil {
			// Context cancelled causes the execute to fail; engine marks it failed or retries
			t.Logf("tick returned error (expected): %v", tickErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Tick did not return within 3s after Cancel — context not propagated")
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusCancelled && run.Status != store.RunStatusFailed {
		t.Logf("run status=%q (cancel propagated context)", run.Status)
	}
}

// Task 8: fresh Engine (empty in-memory maps) can Tick an existing run after EnsurePipeline.
func TestFreshEngineApproveAndContinue(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"intake":    {Status: worker.StatusSucceeded, Summary: "intake ok"},
		"implement": {Status: worker.StatusSucceeded, Summary: "impl ok"},
		"test":      {Status: worker.StatusSucceeded, Summary: "tests pass"},
	})

	p := &Pipeline{
		ID: "pr-factory",
		Stages: []Stage{
			{ID: "intake", Worker: "fake"},
			{ID: "implement", Worker: "fake", DependsOn: []string{"intake"}},
			{ID: "test", Worker: "fake", DependsOn: []string{"implement"}},
			{ID: "approve_pr", Worker: "manual", DependsOn: []string{"test"}},
			{ID: "ship", Worker: "fake", DependsOn: []string{"approve_pr"}},
		},
	}

	// Set TemplateLoader so EnsurePipeline can reload the pipeline definition.
	eng.TemplateLoader = func(id string) (*Pipeline, error) {
		if id == "pr-factory" {
			return p, nil
		}
		return nil, fmt.Errorf("unknown template %q", id)
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "pr-factory",
		Pipeline:   p,
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusBlocked {
		t.Fatalf("run status=%q want blocked", run.Status)
	}

	// Simulate a fresh CLI invocation: new Engine with same store, empty maps.
	shipResults := workertest.NewFakeWorker(map[string]worker.Result{
		"ship": {Status: worker.StatusSucceeded, Summary: "shipped"},
	})
	reg2 := worker.NewRegistry(nil)
	reg2.Register("fake", shipResults)

	eng2 := NewEngine(eng.Store, reg2, eng.Cfg)
	eng2.RetryBackoff = 0
	eng2.TemplateLoader = func(id string) (*Pipeline, error) {
		if id == "pr-factory" {
			return p, nil
		}
		return nil, fmt.Errorf("unknown template %q", id)
	}

	if err := eng2.Approve(runID, "approve_pr", "LGTM"); err != nil {
		t.Fatal(err)
	}

	if err := eng2.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ = eng2.Store.GetRun(runID)
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("run status=%q want succeeded after fresh-engine approve", run.Status)
	}

	sm := stageMap(t, eng2, runID)
	if sm["ship"].Status != store.StageStatusSucceeded {
		t.Fatalf("ship status=%q want succeeded", sm["ship"].Status)
	}
}

// captureWorker records the last Request it received.
type captureWorker struct {
	result  worker.Result
	lastReq worker.Request
}

func (w *captureWorker) Name() string { return "capture" }
func (w *captureWorker) Execute(_ context.Context, req worker.Request) (worker.Result, error) {
	w.lastReq = req
	return w.result, nil
}

type captureByStageWorker struct {
	result worker.Result
	reqs   map[string]worker.Request
}

func (w *captureByStageWorker) Name() string { return "capture-by-stage" }
func (w *captureByStageWorker) Execute(_ context.Context, req worker.Request) (worker.Result, error) {
	if w.reqs == nil {
		w.reqs = make(map[string]worker.Request)
	}
	w.reqs[req.StageID] = req
	return w.result, nil
}

func TestRenderPromptWithArtifact(t *testing.T) {
	cw := &captureWorker{
		result: worker.Result{Status: worker.StatusSucceeded, Summary: "ok"},
	}

	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("capture", cw)

	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:    filepath.Join(dir, ".shuttle"),
		Concurrency: 2,
	}

	eng := NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0

	specFile := filepath.Join(dir, "spec.md")
	if err := os.WriteFile(specFile, []byte("# Spec\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := &Pipeline{
		ID: "render-test",
		Stages: []Stage{
			{ID: "impl", Worker: "capture", Prompt: "Read {{.Artifacts.spec}} and implement"},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
		SpecPath:   specFile,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("run status=%q want succeeded", run.Status)
	}

	expectedArtifact := filepath.Join(run.RunDir, "artifacts", "spec")
	expectedPrompt := "Read " + expectedArtifact + " and implement"
	if cw.lastReq.Prompt != expectedPrompt {
		t.Fatalf("rendered prompt=%q\n     want=%q", cw.lastReq.Prompt, expectedPrompt)
	}
}

func TestRenderIncludesBranchAndShuttleBinForIssueRun(t *testing.T) {
	cw := &captureByStageWorker{
		result: worker.Result{Status: worker.StatusSucceeded, Summary: "ok"},
	}

	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("capture", cw)

	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:    filepath.Join(dir, ".shuttle"),
		Concurrency: 2,
	}
	eng := NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0

	p := &Pipeline{
		ID: "render-bin-branch",
		Stages: []Stage{
			{ID: "implement", Worker: "capture", Prompt: "use {{.Branch}}"},
			{
				ID:        "open_pr",
				Worker:    "capture",
				DependsOn: []string{"implement"},
				Command:   []string{"{{.ShuttleBin}}", "pr", "open", "--branch", "{{.Branch}}", "--issue", "{{.IssueRef}}"},
			},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
		IssueRef:   "org/repo#42",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	implReq, ok := cw.reqs["implement"]
	if !ok {
		t.Fatal("implement stage was not executed")
	}
	if implReq.Prompt != "use shuttle/issue-42" {
		t.Fatalf("implement prompt = %q, want %q", implReq.Prompt, "use shuttle/issue-42")
	}

	openReq, ok := cw.reqs["open_pr"]
	if !ok {
		t.Fatal("open_pr stage was not executed")
	}
	if len(openReq.Command) == 0 {
		t.Fatal("open_pr command is empty")
	}
	if !filepath.IsAbs(openReq.Command[0]) {
		t.Fatalf("open_pr command[0] = %q, want absolute path", openReq.Command[0])
	}
	if got := openReq.Command[4]; got != "shuttle/issue-42" {
		t.Fatalf("open_pr branch arg = %q, want shuttle/issue-42", got)
	}
}

func TestRenderMissingArtifactFailsStage(t *testing.T) {
	cw := &captureWorker{
		result: worker.Result{Status: worker.StatusSucceeded, Summary: "ok"},
	}

	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("capture", cw)

	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:    filepath.Join(dir, ".shuttle"),
		Concurrency: 2,
	}

	eng := NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0

	p := &Pipeline{
		ID: "render-missing",
		Stages: []Stage{
			{ID: "impl", Worker: "capture", Prompt: "Read {{.Artifacts.nonexistent}} please"},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusFailed {
		t.Fatalf("run status=%q want failed (missing artifact)", run.Status)
	}

	sm := stageMap(t, eng, runID)
	if sm["impl"].Status != store.StageStatusFailed {
		t.Fatalf("impl status=%q want failed", sm["impl"].Status)
	}
	if sm["impl"].Summary == nil || *sm["impl"].Summary == "" {
		t.Fatal("impl summary should describe render error")
	}
}

func TestMalformedIssueRefFailsStageAtRender(t *testing.T) {
	cw := &captureWorker{
		result: worker.Result{Status: worker.StatusSucceeded, Summary: "ok"},
	}

	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("capture", cw)

	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:    filepath.Join(dir, ".shuttle"),
		Concurrency: 2,
	}

	eng := NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0

	p := &Pipeline{
		ID: "bad-issue-ref",
		Stages: []Stage{
			{ID: "implement", Worker: "capture", Prompt: "Read {{.Branch}}"},
		},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
		IssueRef:   "badformat",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	if run.Status != store.RunStatusFailed {
		t.Fatalf("run status=%q want failed", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["implement"].Status != store.StageStatusFailed {
		t.Fatalf("implement status=%q want failed", sm["implement"].Status)
	}
	if sm["implement"].Summary == nil || !strings.Contains(*sm["implement"].Summary, "resolve branch") {
		t.Fatalf("implement summary=%v, want resolve branch error", sm["implement"].Summary)
	}
}

// Outputs produced by a successful stage are materialized under artifacts/<stageID>/.
func TestOutputsMaterialized(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"build": {
			Status:  worker.StatusSucceeded,
			Summary: "built",
			Outputs: map[string]string{"report.txt": "all green"},
		},
	})

	p := &Pipeline{
		ID:     "outputs",
		Stages: []Stage{{ID: "build"}},
	}

	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := eng.RunUntilBlockOrDone(ctx, runID); err != nil {
		t.Fatal(err)
	}

	run, _ := eng.Store.GetRun(runID)
	outPath := filepath.Join(run.RunDir, "artifacts", "build", "report.txt")
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if string(data) != "all green" {
		t.Fatalf("output=%q want 'all green'", string(data))
	}
}

// Persisted resolved agent must be restored by a fresh Engine.
func TestPersistedAgentRestoredOnFreshEngine(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"a": {Status: worker.StatusSucceeded, Summary: "ok"},
	})
	// newTestEngine sets Cfg.DefaultWorker = "fake"; stage "a" (no explicit
	// Worker) resolves to the fake, so resolvedAgent persists as "fake".
	p := &Pipeline{ID: "t", Stages: []Stage{{ID: "a"}}}
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: "t", Pipeline: p, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	run, _ := eng.Store.GetRun(runID)
	if run.Agent == "" {
		t.Fatalf("resolved agent not persisted")
	}
	// fresh engine sharing the same store; runOpts cache empty
	eng2 := NewEngine(eng.Store, eng.Registry, eng.Cfg)
	eng2.TemplateLoader = func(id string) (*Pipeline, error) { return p, nil }
	if err := eng2.EnsurePipeline(runID); err != nil {
		t.Fatal(err)
	}
	eng2.mu.Lock()
	opts := eng2.runOpts[runID]
	eng2.mu.Unlock()
	if opts.Agent != run.Agent {
		t.Fatalf("runOpts.Agent=%q want %q", opts.Agent, run.Agent)
	}
}

func TestReadOnlyWorkerDefaultsToDefaultWorker(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.DefaultWorker = "cursor"
	eng.Cfg.ReadOnlyWorker = ""

	p := &Pipeline{
		ID: "readonly-inherit",
		Stages: []Stage{
			{ID: "plan", ReadOnly: true},
			{ID: "implement", DependsOn: []string{"plan"}},
		},
	}

	runID, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "readonly-inherit",
		Pipeline:   p,
		CWD:        dir,
		Agent:      "cursor",
	})
	if err != nil {
		t.Fatal(err)
	}

	sm := stageMap(t, eng, runID)
	if sm["plan"].Worker != "cursor" {
		t.Fatalf("plan worker=%q want cursor", sm["plan"].Worker)
	}
	if sm["implement"].Worker != "cursor" {
		t.Fatalf("implement worker=%q want cursor", sm["implement"].Worker)
	}
}

func TestAgentOverrideSkipsReadOnlyStages(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.DefaultWorker = "cursor"
	eng.Cfg.ReadOnlyWorker = "claude"

	p := &Pipeline{
		ID: "readonly-defaults",
		Stages: []Stage{
			{ID: "plan", ReadOnly: true},
			{ID: "implement", DependsOn: []string{"plan"}},
		},
	}

	runID, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "readonly-defaults",
		Pipeline:   p,
		CWD:        dir,
		Agent:      "cursor",
	})
	if err != nil {
		t.Fatal(err)
	}

	sm := stageMap(t, eng, runID)
	if sm["plan"].Worker != "claude" {
		t.Fatalf("plan worker=%q want claude", sm["plan"].Worker)
	}
	if sm["implement"].Worker != "cursor" {
		t.Fatalf("implement worker=%q want cursor", sm["implement"].Worker)
	}
}

func TestExplicitWorkerNotOverridden(t *testing.T) {
	eng, dir := newTestEngine(t, nil)
	eng.Cfg.DefaultWorker = "cursor"
	eng.Cfg.ReadOnlyWorker = "claude"

	p := &Pipeline{
		ID: "explicit-worker",
		Stages: []Stage{
			{ID: "plan", Worker: "codex", ReadOnly: true},
			{ID: "implement", DependsOn: []string{"plan"}},
		},
	}

	runID, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "explicit-worker",
		Pipeline:   p,
		CWD:        dir,
		Agent:      "cursor",
	})
	if err != nil {
		t.Fatal(err)
	}

	sm := stageMap(t, eng, runID)
	if sm["plan"].Worker != "codex" {
		t.Fatalf("plan worker=%q want codex", sm["plan"].Worker)
	}
	if sm["implement"].Worker != "cursor" {
		t.Fatalf("implement worker=%q want cursor", sm["implement"].Worker)
	}
}

func TestImplementFailsWhenExpectedRemoteBranchMissing(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "impl ok"},
	})
	eng.Cfg.Concurrency = 1
	eng.Worktrees = noOpWorktreeManager()
	var progress bytes.Buffer
	eng.Progress = &progress

	origIsGitRepo := isGitRepo
	origGetRemoteBranchCommit := getRemoteBranchCommit
	origGetHeadCommit := getHeadCommit
	t.Cleanup(func() {
		isGitRepo = origIsGitRepo
		getRemoteBranchCommit = origGetRemoteBranchCommit
		getHeadCommit = origGetHeadCommit
	})
	isGitRepo = func(string) bool { return true }
	getHeadCommit = func(string) (string, error) { return "base", nil }
	getRemoteBranchCommit = func(string, string) (string, bool, error) { return "", false, nil }

	p := &Pipeline{ID: "impl-only", Stages: []Stage{{ID: "implement"}}}
	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
		IssueRef:   "org/repo#42",
	})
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
		t.Fatalf("run status=%q want failed", run.Status)
	}

	sm := stageMap(t, eng, runID)
	if sm["implement"].Status != store.StageStatusFailed {
		t.Fatalf("implement status=%q want failed", sm["implement"].Status)
	}
	if sm["implement"].Summary == nil {
		t.Fatal("implement summary is nil")
	}
	want := "expected branch shuttle/issue-42 not found on remote origin; agent must push to this branch"
	if *sm["implement"].Summary != want {
		t.Fatalf("implement summary=%q want %q", *sm["implement"].Summary, want)
	}
}

func TestImplementSucceedsWithWarningWhenRemoteBranchCheckErrors(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "impl ok"},
	})
	eng.Cfg.Concurrency = 1
	eng.Worktrees = noOpWorktreeManager()
	var progress bytes.Buffer
	eng.Progress = &progress

	origIsGitRepo := isGitRepo
	origGetRemoteBranchCommit := getRemoteBranchCommit
	origGetHeadCommit := getHeadCommit
	t.Cleanup(func() {
		isGitRepo = origIsGitRepo
		getRemoteBranchCommit = origGetRemoteBranchCommit
		getHeadCommit = origGetHeadCommit
	})
	isGitRepo = func(string) bool { return true }
	getHeadCommit = func(string) (string, error) { return "base", nil }
	getRemoteBranchCommit = func(string, string) (string, bool, error) {
		return "", false, fmt.Errorf("auth required")
	}

	p := &Pipeline{ID: "impl-only", Stages: []Stage{{ID: "implement"}}}
	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
		IssueRef:   "org/repo#42",
	})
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
		t.Fatalf("run status=%q want failed on inconclusive remote candidate", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["implement"].Status != store.StageStatusFailed {
		t.Fatalf("implement status=%q want failed", sm["implement"].Status)
	}

	out := progress.String()
	if !strings.Contains(out, "could not verify remote branch shuttle/issue-42: auth required") {
		t.Fatalf("progress output missing actionable verification error, got %q", out)
	}
}

func TestImplementSucceedsWhenExpectedRemoteBranchPresent(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: "impl ok"},
	})
	eng.Cfg.Concurrency = 1
	eng.Worktrees = noOpWorktreeManager()

	origIsGitRepo := isGitRepo
	origGetRemoteBranchCommit := getRemoteBranchCommit
	origEnsureCandidateCheckout := ensureCandidateCheckout
	origGetHeadCommit := getHeadCommit
	t.Cleanup(func() {
		isGitRepo = origIsGitRepo
		getRemoteBranchCommit = origGetRemoteBranchCommit
		ensureCandidateCheckout = origEnsureCandidateCheckout
		getHeadCommit = origGetHeadCommit
	})
	isGitRepo = func(string) bool { return true }
	getHeadCommit = func(string) (string, error) { return "base", nil }
	getRemoteBranchCommit = func(string, string) (string, bool, error) { return "candidate", true, nil }
	ensureCandidateCheckout = func(string, string, string) error { return nil }

	p := &Pipeline{ID: "impl-only", Stages: []Stage{{ID: "implement"}}}
	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "tmpl",
		Pipeline:   p,
		CWD:        dir,
		IssueRef:   "org/repo#42",
	})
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
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("run status=%q want succeeded", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["implement"].Status != store.StageStatusSucceeded {
		t.Fatalf("implement status=%q want succeeded", sm["implement"].Status)
	}
}

func TestImplementFinalizeFailSkipsBranchCompliance(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: ""},
	})
	eng.Cfg.Concurrency = 1
	eng.Worktrees = noOpWorktreeManager()

	origIsGitRepo := isGitRepo
	origVerifyRemoteBranch := verifyRemoteBranch
	origGetHeadCommit := getHeadCommit
	t.Cleanup(func() {
		isGitRepo = origIsGitRepo
		verifyRemoteBranch = origVerifyRemoteBranch
		getHeadCommit = origGetHeadCommit
	})
	isGitRepo = func(string) bool { return true }
	getHeadCommit = func(string) (string, error) { return "base", nil }
	verifyRemoteBranch = func(string, string) (bool, error) {
		t.Fatal("VerifyRemoteBranch should not run after finalize failure")
		return false, nil
	}

	p := &Pipeline{
		ID: "sdlc",
		Stages: []Stage{{
			ID:      "implement",
			Outputs: []string{"summary"},
		}},
	}
	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "sdlc",
		Pipeline:   p,
		CWD:        dir,
		IssueRef:   "org/repo#42",
	})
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
		t.Fatalf("run status=%q want failed", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["implement"].Status != store.StageStatusFailed {
		t.Fatalf("implement status=%q want failed", sm["implement"].Status)
	}
	if sm["implement"].Summary == nil || !strings.Contains(*sm["implement"].Summary, "missing declared output implement/summary") {
		t.Fatalf("implement summary=%v, want artifact error", sm["implement"].Summary)
	}
}

func TestPRFactoryImplementEmptyStdoutStillSucceeds(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"implement": {Status: worker.StatusSucceeded, Summary: ""},
	})
	eng.Cfg.Concurrency = 1

	origIsGitRepo := isGitRepo
	origVerifyRemoteBranch := verifyRemoteBranch
	t.Cleanup(func() {
		isGitRepo = origIsGitRepo
		verifyRemoteBranch = origVerifyRemoteBranch
	})
	isGitRepo = func(string) bool { return false }
	verifyRemoteBranch = func(string, string) (bool, error) {
		t.Fatal("VerifyRemoteBranch should not run outside git repos")
		return false, nil
	}

	p := &Pipeline{
		ID: "pr-factory",
		Stages: []Stage{{
			ID:      "implement",
			Outputs: []string{"summary"},
		}},
	}
	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "pr-factory",
		Pipeline:   p,
		CWD:        dir,
	})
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
	if run.Status != store.RunStatusSucceeded {
		t.Fatalf("run status=%q want succeeded", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["implement"].Status != store.StageStatusSucceeded {
		t.Fatalf("implement status=%q want succeeded", sm["implement"].Status)
	}
}

func TestSDLCMissingArtifactFails(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"plan": {Status: worker.StatusSucceeded, Summary: ""},
	})
	eng.Cfg.Concurrency = 1

	p := &Pipeline{
		ID: "sdlc",
		Stages: []Stage{{
			ID:      "plan",
			Outputs: []string{"summary"},
		}},
	}
	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "sdlc",
		Pipeline:   p,
		CWD:        dir,
	})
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
		t.Fatalf("run status=%q want failed", run.Status)
	}
	sm := stageMap(t, eng, runID)
	if sm["plan"].Status != store.StageStatusFailed {
		t.Fatalf("plan status=%q want failed", sm["plan"].Status)
	}
}

func TestStartRunFailsOnScaffoldEchoShip(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"ship": {Status: worker.StatusSucceeded, Summary: "should not run"},
	})

	p := &Pipeline{
		ID: "sdlc",
		Stages: []Stage{{
			ID:      "ship",
			Command: []string{"echo", "ship skipped"},
		}},
	}
	_, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "sdlc",
		Pipeline:   p,
		CWD:        dir,
	})
	if err == nil {
		t.Fatal("StartRun() = nil, want non-production ship command error")
	}
	if !strings.Contains(err.Error(), "non-production ship command is not allowed for sdlc") {
		t.Fatalf("StartRun() = %v, want non-production ship command error", err)
	}
	if !strings.Contains(err.Error(), "{{.ShuttleBin}}") {
		t.Fatalf("StartRun() = %v, want migration snippet", err)
	}
}

func TestStartRunFailsOnLoadDefaultsEchoShip(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"ship": {Status: worker.StatusSucceeded, Summary: "should not run"},
	})
	eng.Cfg.Ship.Command = config.LoadDefaults().Ship.Command

	p := &Pipeline{
		ID:     "sdlc",
		Stages: []Stage{{ID: "ship"}},
	}
	_, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "sdlc",
		Pipeline:   p,
		CWD:        dir,
	})
	if err == nil {
		t.Fatal("StartRun() = nil, want non-production ship command error")
	}
	if !strings.Contains(err.Error(), "non-production ship command is not allowed for sdlc") {
		t.Fatalf("StartRun() = %v, want non-production ship command error", err)
	}
}

func TestStartRunRecordsGitPreflightWarnings(t *testing.T) {
	orig := gitPreflight
	t.Cleanup(func() { gitPreflight = orig })
	var gotBranch string
	gitPreflight = func(cwd, branch string) []string {
		gotBranch = branch
		return []string{"on non-default branch feat/leftover"}
	}

	eng, dir := newTestEngine(t, nil)
	runID, err := eng.StartRun(context.Background(), StartParams{
		TemplateID: "t",
		Pipeline:   &Pipeline{ID: "t", Stages: []Stage{{ID: "build"}}},
		CWD:        dir,
		IssueRef:   "org/repo#42",
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotBranch != "shuttle/issue-42" {
		t.Fatalf("preflight branch=%q want shuttle/issue-42", gotBranch)
	}
	if !containsWarning(eng.StartWarnings(runID), "on non-default branch feat/leftover") {
		t.Fatalf("StartWarnings=%v, want leftover-branch warning", eng.StartWarnings(runID))
	}
}

func TestEnginePassesShuttleStageEnv(t *testing.T) {
	cw := &captureWorker{
		result: worker.Result{Status: worker.StatusSucceeded, Summary: "ok"},
	}

	dir := t.TempDir()
	s, err := store.Open(filepath.Join(dir, "shuttle.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	reg := worker.NewRegistry(nil)
	reg.Register("capture", cw)

	cfg := &config.Config{AllowUnrestricted: true,
		WorkRoot:    filepath.Join(dir, ".shuttle"),
		Concurrency: 1,
	}
	eng := NewEngine(s, reg, cfg)
	eng.RetryBackoff = 0

	p := &Pipeline{ID: "env", Stages: []Stage{{ID: "plan", Worker: "capture"}}}
	ctx := context.Background()
	runID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "env",
		Pipeline:   p,
		CWD:        dir,
	})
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
	if cw.lastReq.Env["SHUTTLE_RUN_DIR"] != run.RunDir {
		t.Fatalf("SHUTTLE_RUN_DIR = %q, want %q", cw.lastReq.Env["SHUTTLE_RUN_DIR"], run.RunDir)
	}
	if cw.lastReq.Env["SHUTTLE_STAGE_ID"] != "plan" {
		t.Fatalf("SHUTTLE_STAGE_ID = %q, want plan", cw.lastReq.Env["SHUTTLE_STAGE_ID"])
	}
}

func TestStartRunWarnsOnConcurrentIssue(t *testing.T) {
	eng, dir := newTestEngine(t, map[string]worker.Result{
		"build": {Status: worker.StatusSucceeded, Summary: "ok"},
	})
	p := &Pipeline{ID: "t", Stages: []Stage{{ID: "build"}}}
	ctx := context.Background()

	activeID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "t",
		Pipeline:   p,
		CWD:        dir,
		IssueRef:   "org/repo#42",
	})
	if err != nil {
		t.Fatal(err)
	}
	nextID, err := eng.StartRun(ctx, StartParams{
		TemplateID: "t",
		Pipeline:   p,
		CWD:        dir,
		IssueRef:   "org/repo#42",
	})
	if err != nil {
		t.Fatal(err)
	}

	warns := eng.StartWarnings(nextID)
	if len(warns) == 0 {
		t.Fatalf("want concurrent-issue warning, got none")
	}
	want := "another run for org/repo#42 is already active (" + activeID + "); concurrent work may conflict on branch shuttle/issue-42"
	if warns[0] != want {
		t.Fatalf("warning=%q want %q", warns[0], want)
	}
}
