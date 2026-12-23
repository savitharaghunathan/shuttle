package pipeline

import (
	"fmt"
	"time"

	"github.com/savitharaghunathan/shuttle/internal/store"
	"github.com/savitharaghunathan/shuttle/internal/worker"
)

func (e *Engine) reserveWorkerBudget(run store.Run, workerName string, w worker.Worker, timeoutMS *int64, skipped bool) (int64, bool, error) {
	budget, err := e.Store.GetBudgetSnapshot(run.BudgetGroupID)
	if err != nil {
		return 0, false, err
	}
	if budget.StopReason != "" {
		return 0, false, fmt.Errorf("run budget stopped: %s", budget.StopReason)
	}
	isAgent := !skipped && !builtinWorkers[workerName]
	if isAgent && budget.MaxCostMicros > 0 {
		capability, ok := w.(worker.CostReportingWorker)
		if !ok || !capability.CanReportEstimatedCost() {
			reason := fmt.Sprintf("estimated-cost budget cannot be enforced: worker %q cannot report estimated cost", workerName)
			if err := e.Store.SetBudgetStopReason(run.BudgetGroupID, reason); err != nil {
				return 0, false, err
			}
			return 0, false, fmt.Errorf("%s", reason)
		}
	}
	reservedActiveMS := int64(0)
	if budget.MaxActiveMS > 0 {
		remaining := budget.MaxActiveMS - budget.ActiveMS - budget.ReservedActiveMS
		if remaining <= 0 {
			if err := e.Store.SetBudgetStopReason(run.BudgetGroupID, "active-time budget exhausted"); err != nil {
				return 0, false, err
			}
			return 0, false, fmt.Errorf("active-time budget exhausted")
		}
		reservedActiveMS = remaining
		if timeoutMS != nil && *timeoutMS > 0 && *timeoutMS < reservedActiveMS {
			reservedActiveMS = *timeoutMS
		}
	}
	return reservedActiveMS, isAgent, nil
}

func effectiveAttemptTimeout(stageTimeoutMS *int64, reservedActiveMS int64) time.Duration {
	var timeout time.Duration
	if stageTimeoutMS != nil && *stageTimeoutMS > 0 {
		timeout = time.Duration(*stageTimeoutMS) * time.Millisecond
	}
	if reservedActiveMS > 0 {
		active := time.Duration(reservedActiveMS) * time.Millisecond
		if timeout == 0 || active < timeout {
			timeout = active
		}
	}
	return timeout
}

func (e *Engine) closeApprovalWait(stage *store.StageRun) error {
	if stage.ApprovalStartedAt == nil {
		return nil
	}
	ended := e.now()
	if err := e.Store.CloseApprovalWait(*stage, ended); err != nil {
		return err
	}
	waitMS := ended.Sub(*stage.ApprovalStartedAt).Milliseconds()
	if waitMS > 0 {
		stage.ApprovalWaitMS += waitMS
	}
	stage.ApprovalStartedAt = nil
	return nil
}
