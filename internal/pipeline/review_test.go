package pipeline

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/savitharaghunathan/shuttle/internal/config"
	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
)

func TestParseStructuredReviewRejectsMalformedAndAmbiguousResults(t *testing.T) {
	for _, raw := range []string{
		"not json",
		`{"version":1,"verdict":"pass","summary":"ok","findings":[]} trailing`,
		`{"version":2,"verdict":"pass","summary":"ok","findings":[]}`,
		`{"version":1,"verdict":"unknown","summary":"ok","findings":[]}`,
		`{"version":1,"verdict":"pass","summary":"ok"}`,
		`{"version":1,"verdict":"pass","summary":"ok","findings":null}`,
		`{"version":1,"verdict":"request_changes","summary":"fix","findings":[]}`,
	} {
		if _, err := parseStructuredReview(raw); err == nil {
			t.Fatalf("parseStructuredReview(%q) = nil error", raw)
		}
	}
}

type reviewRepairWorker struct {
	t                 *testing.T
	implementAttempts int
	reviews           []string
	largeDiff         bool
}

func (w *reviewRepairWorker) Name() string { return "review-repair-test" }

func (w *reviewRepairWorker) Execute(ctx context.Context, req worker.Request) (worker.Result, error) {
	if err := ctx.Err(); err != nil {
		return worker.Result{Status: worker.StatusFailed}, err
	}
	switch req.StageID {
	case "implement":
		w.implementAttempts++
		runGitTestCommand(w.t, req.WorkDir, "checkout", "-B", req.Branch)
		if err := os.WriteFile(filepath.Join(req.WorkDir, "change.txt"), []byte(fmt.Sprintf("attempt %d\n", w.implementAttempts)), 0o644); err != nil {
			return worker.Result{Status: worker.StatusFailed}, err
		}
		if w.largeDiff {
			if err := os.WriteFile(filepath.Join(req.WorkDir, "large.txt"), bytes.Repeat([]byte("large review diff line\n"), 12_000), 0o644); err != nil {
				return worker.Result{Status: worker.StatusFailed}, err
			}
		}
		if w.implementAttempts > 1 {
			if err := os.WriteFile(filepath.Join(req.WorkDir, "fixed.txt"), []byte("fixed\n"), 0o644); err != nil {
				return worker.Result{Status: worker.StatusFailed}, err
			}
		}
		runGitTestCommand(w.t, req.WorkDir, "add", "-A")
		runGitTestCommand(w.t, req.WorkDir, "-c", "user.name=Shuttle Test", "-c", "user.email=shuttle-test@example.invalid", "commit", "-m", fmt.Sprintf("implementation attempt %d", w.implementAttempts))
		return worker.Result{Status: worker.StatusSucceeded, Summary: "implemented"}, nil
	case "review":
		if len(w.reviews) == 0 {
			return worker.Result{Status: worker.StatusFailed}, fmt.Errorf("no review results configured")
		}
		index := w.implementAttempts - 1
		if index >= len(w.reviews) {
			index = len(w.reviews) - 1
		}
		return worker.Result{Status: worker.StatusSucceeded, Summary: w.reviews[index]}, nil
	default:
		return worker.Result{Status: worker.StatusSucceeded, Summary: "ok"}, nil
	}
}

func reviewJSON(verdict, title string) string {
	findings := "[]"
	if title != "" {
		findings = fmt.Sprintf(`[{"severity":"high","title":%q,"details":"The check is not satisfied.","evidence":"test output"}]`, title)
	}
	return fmt.Sprintf(`{"version":1,"verdict":%q,"summary":"review result","findings":%s}`, verdict, findings)
}

func reviewStage(stages []store.StageRun, id string) store.StageRun {
	for _, stage := range stages {
		if stage.StageID == id {
			return stage
		}
	}
	return store.StageRun{}
}

func newReviewRepairRun(t *testing.T, reviewOutputs []string, maxRepairs int) (*Engine, string, *reviewRepairWorker) {
	t.Helper()
	repoPath := setupRepoWithOrigin(t, "shuttle/issue-77")
	runGitTestCommand(t, repoPath, "checkout", "-B", "main", "HEAD~1")
	eng, _ := newTestEngine(t, nil)
	eng.Cfg.ReviewRepair = config.ReviewRepairConfig{Enabled: true, MaxRepairs: maxRepairs}
	eng.Cfg.Test.Command = []string{"sh", "-c", "test -f fixed.txt"}
	worker := &reviewRepairWorker{t: t, reviews: reviewOutputs}
	eng.Registry.Register("repair-worker", worker)
	pl := &Pipeline{ID: "review-repair-test", Stages: []Stage{
		{ID: "implement", Worker: "repair-worker", Outputs: []string{"summary"}},
		{ID: "test", Worker: "shell", DependsOn: []string{"implement"}},
		{ID: "review", Worker: "repair-worker", ReadOnly: true, DependsOn: []string{"test"}, Outputs: []string{"summary"}},
		{ID: "approve_ship", Worker: "manual", DependsOn: []string{"review"}},
	}}
	runID, err := eng.StartRun(context.Background(), StartParams{TemplateID: pl.ID, Pipeline: pl, CWD: repoPath, IssueRef: "acme/widget#77", DeliveryMode: "branch"})
	if err != nil {
		t.Fatal(err)
	}
	return eng, runID, worker
}

func TestReviewRepairRepairsFailedCheckRetestsAndKeepsHumanGate(t *testing.T) {
	eng, runID, worker := newReviewRepairRun(t, []string{reviewJSON("request_changes", "add the check marker"), reviewJSON("pass", "")}, 2)
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	stages, err := eng.Store.GetStageRuns(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusBlocked || worker.implementAttempts != 2 || run.CandidateSHA == "" || run.CheckedSHA != run.CandidateSHA || run.ApprovedSHA != "" {
		stage := reviewStage(stages, "implement")
		reason := ""
		if stage.Summary != nil {
			reason = *stage.Summary
		}
		t.Fatalf("run=%+v attempts=%d stages=%+v implement_error=%s", run, worker.implementAttempts, stages, reason)
	}
	if reviewStage(stages, "approve_ship").Status != store.StageStatusWaitingApproval {
		t.Fatalf("approval gate status=%s, want waiting_approval", reviewStage(stages, "approve_ship").Status)
	}
	reviews, err := eng.Store.ListReviewResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 2 || reviews[0].Verdict != "request_changes" || reviews[1].Verdict != "pass" || reviews[0].CandidateSHA == reviews[1].CandidateSHA {
		t.Fatalf("review cycles=%+v", reviews)
	}
	if err := eng.Approve(runID, "approve_ship", "approved after automated review"); err != nil {
		t.Fatal(err)
	}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	completed, err := eng.Store.GetRun(runID)
	if err != nil || completed.Status != store.RunStatusSucceeded {
		t.Fatalf("after human gate run=%+v err=%v", completed, err)
	}
}

func TestReviewRepairRepeatedFindingsEscalateAndNeverReachApprovalGate(t *testing.T) {
	request := reviewJSON("request_changes", "same finding")
	eng, runID, worker := newReviewRepairRun(t, []string{request, request}, 2)
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	stages, err := eng.Store.GetStageRuns(runID)
	if err != nil {
		t.Fatal(err)
	}
	reviews, err := eng.Store.ListReviewResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusBlocked || worker.implementAttempts != 2 || len(reviews) != 2 || reviews[1].Verdict != "needs_human" || reviewStage(stages, "review").Status != store.StageStatusWaitingApproval || reviewStage(stages, "approve_ship").Status == store.StageStatusWaitingApproval {
		t.Fatalf("run=%+v attempts=%d reviews=%+v stages=%+v", run, worker.implementAttempts, reviews, stages)
	}
	if !strings.Contains(*reviewStage(stages, "review").Summary, "repeated the same findings") {
		t.Fatalf("review escalation=%q", *reviewStage(stages, "review").Summary)
	}
}

func TestReviewRepairMalformedOutputBlocksDelivery(t *testing.T) {
	eng, runID, _ := newReviewRepairRun(t, []string{"not-json"}, 2)
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	run, err := eng.Store.GetRun(runID)
	if err != nil {
		t.Fatal(err)
	}
	reviews, err := eng.Store.ListReviewResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != store.RunStatusBlocked || len(reviews) != 1 || reviews[0].Verdict != "needs_human" {
		t.Fatalf("run=%+v reviews=%+v", run, reviews)
	}
}

func TestReviewRepairBudgetExhaustionBlocks(t *testing.T) {
	eng, runID, _ := newReviewRepairRun(t, []string{reviewJSON("request_changes", "first"), reviewJSON("request_changes", "second")}, 1)
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	reviews, err := eng.Store.ListReviewResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	stages, err := eng.Store.GetStageRuns(runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 2 || reviews[1].Verdict != "needs_human" || !strings.Contains(*reviewStage(stages, "review").Summary, "repair limit of 1 was exhausted") {
		t.Fatalf("reviews=%+v stages=%+v", reviews, stages)
	}
}

func TestReviewChangeRequestRunsEvenWhenCheckIsGreen(t *testing.T) {
	eng, runID, _ := newReviewRepairRun(t, []string{reviewJSON("request_changes", "add more coverage"), reviewJSON("pass", "")}, 2)
	eng.Cfg.Test.Command = []string{"true"}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	reviews, err := eng.Store.ListReviewResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 2 || reviews[0].Verdict != "request_changes" || reviews[1].Verdict != "pass" {
		t.Fatalf("green-check review cycles=%+v", reviews)
	}
}

func TestTruncatedCandidateDiffCannotPassReview(t *testing.T) {
	eng, runID, fake := newReviewRepairRun(t, []string{reviewJSON("pass", "")}, 2)
	fake.largeDiff = true
	eng.Cfg.Test.Command = []string{"true"}
	if err := eng.RunUntilBlockOrDone(context.Background(), runID); err != nil {
		t.Fatal(err)
	}
	reviews, err := eng.Store.ListReviewResults(runID)
	if err != nil {
		t.Fatal(err)
	}
	stages, err := eng.Store.GetStageRuns(runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 1 || reviews[0].Verdict != "needs_human" || reviewStage(stages, "review").Status != store.StageStatusWaitingApproval {
		t.Fatalf("reviews=%+v stages=%+v", reviews, stages)
	}
	if !strings.Contains(reviews[0].HumanRequest, "diff is unavailable or incomplete") {
		t.Fatalf("human request=%q", reviews[0].HumanRequest)
	}
}
