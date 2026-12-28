package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// recoverInterrupted 在服务启动时核对活动句柄：
// 1. 仍在进程内持有句柄的运行保持不变；
// 2. 无句柄的遗留 running 运行先落失败终态并同步档案，若尚无子运行且符合策略则登记待接管；
// 3. 扫描并恢复重启前未完成的 pending 接管（与自动、手动重选共用同一父运行幂等入口）；
// 4. 对无尚存活动句柄冲突的排队项按先后顺序继续推进。
func (s *dispatchService) recoverInterrupted() {
	ctx := context.Background()
	active, err := s.d.dispatches.ListRunningAll(ctx)
	if err != nil {
		s.logger.Warn("读取遗留活动任务失败", "err", err)
		return
	}
	liveTaskKeys := make(map[string]struct{})
	queuedByWS := make(map[string]int)
	var pendingTakeovers []string
	pendingSeen := make(map[string]struct{})
	addPending := func(runID string) {
		id := strings.TrimSpace(runID)
		if id == "" {
			return
		}
		if _, dup := pendingSeen[id]; dup {
			return
		}
		pendingSeen[id] = struct{}{}
		pendingTakeovers = append(pendingTakeovers, id)
	}
	now := time.Now().UnixMilli()

	// 先收集仍在进程内持有执行句柄的活动运行，避免恢复或推进队列时与尚存运行重复执行。
	for _, rec := range active {
		if s.hasActiveHandle(rec.RunID) {
			liveTaskKeys[rec.TaskKey] = struct{}{}
		}
	}

	for _, rec := range active {
		if s.hasActiveHandle(rec.RunID) {
			continue
		}
		if rec.Status == store.DispatchStatusQueued {
			if _, busy := liveTaskKeys[rec.TaskKey]; !busy {
				queuedByWS[rec.WorkspacePath]++
			}
			continue
		}
		interrupted, ok, finishErr := s.d.dispatches.FinishIfActive(ctx, rec.RunID, store.DispatchFinish{
			Status:       store.DispatchStatusFailed,
			ExitCode:     dispatchExitAbnormal,
			ErrorMessage: "服务中断：重启时任务已无执行句柄",
			FinishedAt:   now,
		})
		if finishErr != nil {
			s.logger.Warn("标记中断任务失败", "run", rec.RunID, "err", finishErr)
			continue
		}
		if ok {
			s.archiveFinished(interrupted.RunID)
			// 若崩溃前已产出接管子运行，直接把父运行对齐为 retried，不再产生第二个子运行。
			if childRec, _, exists, findErr := s.findExistingChildRun(ctx, interrupted.RunID); findErr == nil && exists {
				_, _ = s.updateDispatchTakeoverState(ctx, interrupted.RunID, taskTakeoverState{
					Status:     takeoverStatusRetried,
					Trigger:    retryTriggerRecovery,
					ChildRunID: childRec.RunID,
				})
			} else if _, busy := liveTaskKeys[interrupted.TaskKey]; !busy {
				if s.prepareTerminalTakeover(ctx, interrupted, retryTriggerRecovery) {
					addPending(interrupted.RunID)
				}
			}
			if refreshed, getErr := s.d.dispatches.Get(ctx, interrupted.RunID); getErr == nil {
				interrupted = refreshed
			}
			s.publishTaskUpdated(interrupted)
			s.publishTaskFinished(interrupted, store.DispatchFinish{
				Status:       interrupted.ResultStatus,
				ExitCode:     interrupted.ExitCode,
				ErrorMessage: interrupted.ErrorMessage,
			})
		}
	}

	// 恢复重启前已写入 pending 但尚未完成接管决策的运行（不触碰历史终态或回填记录）。
	if persistedPending, listErr := s.listPendingTakeoverRunIDs(ctx); listErr != nil {
		s.logger.Warn("查询未完成接管任务失败", "err", listErr)
	} else {
		for _, id := range persistedPending {
			addPending(id)
		}
	}

	for _, runID := range pendingTakeovers {
		if s.isStopping() {
			break
		}
		if s.hasActiveHandle(runID) {
			continue
		}
		rec, getErr := s.d.dispatches.Get(ctx, runID)
		if getErr != nil {
			s.logger.Warn("读取待恢复接管运行失败", "run", runID, "err", getErr)
			continue
		}
		takeover := parseTakeoverState(rec.Metadata)
		req := taskRetryRequest{
			WorkspacePath: rec.WorkspacePath,
			ParentRunID:   rec.RunID,
			Origin:        store.DispatchOriginRecovered,
			trigger:       retryTriggerRecovery,
		}
		if takeover.Trigger == retryTriggerAutoReview {
			req.trigger = retryTriggerAutoReview
			req.reviewID = takeover.ReviewID
		}
		recCtx, cancel := context.WithTimeout(ctx, autoTakeoverTimeout)
		res, recErr := s.executeAutoTakeover(recCtx, req)
		cancel()
		if recErr != nil {
			s.logger.Warn("重启恢复接管失败", "run", runID, "err", recErr)
			continue
		}
		if res.Retried && res.Record != nil && res.Record.Status == store.DispatchStatusQueued {
			queuedByWS[rec.WorkspacePath]++
		}
	}

	for ws, n := range queuedByWS {
		if n > 0 {
			s.triggerQueued(ws)
		}
	}
	s.notifyStatus()
}

// recoverTask 对一条无执行句柄的中断/失联运行执行受控恢复与接力：
// 若进程内仍存在执行句柄或同任务已有活动运行，则拒绝重复执行；
// 已终结为取消的任务遵守取消优先原则，不发起新尝试；与自动/手动重选共用父运行幂等检查。
func (s *dispatchService) recoverTask(ctx context.Context, workspacePath, runID string) (taskRetryResult, error) {
	rec, err := s.d.dispatches.Get(ctx, runID)
	if err != nil {
		return taskRetryResult{}, mapDispatchGetError(err, runID)
	}
	if err := checkWorkspaceScope(workspacePath, rec.WorkspacePath); err != nil {
		return taskRetryResult{}, err
	}

	if s.hasActiveHandle(runID) {
		return taskRetryResult{
			ParentRunID: runID,
			Action:      api.RetryActionNone,
			Stopped:     true,
			StopReason:  "任务仍持有活动执行句柄，拒绝重复恢复",
		}, nil
	}

	if rec.Status == store.DispatchStatusQueued {
		return taskRetryResult{
			ParentRunID: runID,
			Action:      api.RetryActionNone,
			Stopped:     true,
			StopReason:  "任务仍在排队中，无需异常恢复",
		}, nil
	}

	wasRunning := rec.Status == store.DispatchStatusRunning
	if wasRunning {
		if _, hasLive, liveErr := s.hasLiveRunForTask(ctx, rec.WorkspacePath, rec.TaskKey, runID); liveErr != nil {
			return taskRetryResult{}, rpc.InternalError(liveErr.Error())
		} else if hasLive {
			return taskRetryResult{
				ParentRunID: runID,
				Action:      api.RetryActionNone,
				Stopped:     true,
				StopReason:  "同一任务仍存在尚存活动运行，避免重复恢复",
			}, nil
		}
		interrupted, ok, finishErr := s.d.dispatches.FinishIfActive(ctx, runID, store.DispatchFinish{
			Status:       store.DispatchStatusFailed,
			ExitCode:     dispatchExitAbnormal,
			ErrorMessage: fmt.Sprintf("服务中断：恢复接管前已无执行句柄（runId=%s）", runID),
			FinishedAt:   time.Now().UnixMilli(),
		})
		if finishErr != nil {
			return taskRetryResult{}, mapStoreError(finishErr)
		}
		if ok {
			s.archiveFinished(interrupted.RunID)
			s.publishTaskUpdated(interrupted)
			s.publishTaskFinished(interrupted, store.DispatchFinish{
				Status:       interrupted.ResultStatus,
				ExitCode:     interrupted.ExitCode,
				ErrorMessage: interrupted.ErrorMessage,
			})
			s.notifyStatus()
			rec = interrupted
		}
	}

	req := taskRetryRequest{
		WorkspacePath: rec.WorkspacePath,
		ParentRunID:   runID,
		Origin:        store.DispatchOriginRecovered,
		trigger:       retryTriggerRecovery,
	}
	if wasRunning {
		req.Reason = "服务中断恢复接力"
	} else if takeover := parseTakeoverState(rec.Metadata); takeover.Trigger == retryTriggerAutoReview {
		req.trigger = retryTriggerAutoReview
		req.reviewID = takeover.ReviewID
	}
	return s.retryTask(ctx, req)
}

func (s *dispatchService) hasActiveHandle(runID string) bool {
	s.mu.Lock()
	_, ok := s.runs[runID]
	s.mu.Unlock()
	return ok
}

func (s *dispatchService) hasLiveRunForTask(ctx context.Context, workspacePath, taskKey, excludeRunID string) (string, bool, error) {
	if s.d == nil || s.d.dispatches == nil {
		return "", false, nil
	}
	active, err := s.d.dispatches.ListRunningAll(ctx)
	if err != nil {
		return "", false, err
	}
	for _, rec := range active {
		if rec.RunID == excludeRunID {
			continue
		}
		if strings.EqualFold(rec.WorkspacePath, workspacePath) && rec.TaskKey == taskKey {
			return rec.RunID, true, nil
		}
	}
	return "", false, nil
}
