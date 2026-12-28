package api

import (
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/savitharaghunathan/shuttle/internal/pipeline"
	"github.com/savitharaghunathan/shuttle/internal/store"
)

type attentionItem struct {
	RunID        string   `json:"run_id"`
	Repo         string   `json:"repo"`
	Status       string   `json:"status"`
	CurrentStage string   `json:"current_stage"`
	UpdatedAt    string   `json:"updated_at"`
	Reasons      []string `json:"reasons"`
}

func (s *Server) listAttention(w http.ResponseWriter, _ *http.Request) {
	items := make([]attentionItem, 0)
	for _, repo := range s.repos.all() {
		if repo.Store == nil || repo.Engine == nil {
			continue
		}
		runs, err := repo.Store.ListRuns(store.ListRunsOpts{Limit: 100})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		for _, run := range runs {
			reasons := make([]string, 0)
			if run.Status == store.RunStatusBlocked {
				reasons = append(reasons, "approval required")
			}
			stages, stageErr := repo.Store.GetStageRuns(run.ID)
			if stageErr != nil {
				writeError(w, http.StatusInternalServerError, stageErr)
				return
			}
			var pl *pipeline.Pipeline
			if repo.Engine.TemplateLoader != nil {
				pl, _ = repo.Engine.TemplateLoader(run.TemplateID)
			}
			stage := pipeline.CurrentStage(pl, stages)
			if run.Status == store.RunStatusFailed {
				reasons = append(reasons, "run failed")
			}
			results, resultErr := repo.Store.ListVerificationResults(run.ID)
			if resultErr != nil {
				writeError(w, http.StatusInternalServerError, resultErr)
				return
			}
			failedCheck := false
			for _, result := range results {
				if result.Phase == "candidate" && (result.Outcome == "failed" || result.Outcome == "timed_out" || result.Outcome == "unavailable") {
					failedCheck = true
					break
				}
			}
			if failedCheck {
				reasons = append(reasons, "verification check needs attention")
			}
			budget, budgetErr := repo.Store.GetBudgetSnapshot(run.BudgetGroupID)
			if budgetErr != nil {
				writeError(w, http.StatusInternalServerError, budgetErr)
				return
			}
			if budget.StopReason != "" && budget.MaxRepairs > 0 && budget.Repairs >= budget.MaxRepairs {
				reasons = append(reasons, "repair budget exhausted")
			}
			if len(reasons) > 0 {
				items = append(items, attentionItem{RunID: run.ID, Repo: repo.ID(), Status: string(run.Status), CurrentStage: stage, UpdatedAt: run.UpdatedAt.UTC().Format(time.RFC3339), Reasons: reasons})
			}
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UpdatedAt > items[j].UpdatedAt })
	if len(items) > 100 {
		items = items[:100]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getRunDiff(w http.ResponseWriter, r *http.Request) {
	repo, runID, ok := s.runRepo(w, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	run, err := repo.Store.GetRun(runID)
	if err != nil {
		writeError(w, httpStatusForError(err), err)
		return
	}
	diff, complete, err := pipeline.CandidateDiff(r.Context(), run)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"base_sha": run.BaseSHA, "candidate_sha": run.CandidateSHA, "complete": complete, "diff": diff})
}
