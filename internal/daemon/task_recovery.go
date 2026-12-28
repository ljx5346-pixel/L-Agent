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

// recoverInterrupted 在服务启动时把无句柄遗留的活动运行标为中断，不重跑；
// 遗留的排队项在确认没有尚存同任务活动句柄后按先后顺序继续推进。
func (s *dispatchService) recoverInterrupted() {
	ctx := context.Background()
	active, err := s.d.dispatches.ListRunningAll(ctx)
	if err != nil {
		s.logger.Warn("读取遗留活动任务失败", "err", err)
		return
	}
	liveTaskKeys := make(map[string]struct{})
	queuedByWS := make(map[string]int)
	now := time.Now().UnixMilli()

	// 先收集仍在进程内持有执行句柄的活动运行，避免恢复或推进队列时与尚存运行重复执行。
	for _, rec := range active {
		s.mu.Lock()
		_, hasHandle := s.runs[rec.RunID]
		s.mu.Unlock()
		if hasHandle {
			liveTaskKeys[rec.TaskKey] = struct{}{}
		}
	}

	for _, rec := range active {
		s.mu.Lock()
		_, hasHandle := s.runs[rec.RunID]
		s.mu.Unlock()
		if hasHandle {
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
			ErrorMessage: "服务中断：重启时任务已无执行句柄，标记为失败且不自动重跑",
			FinishedAt:   now,
		})
		if finishErr != nil {
			s.logger.Warn("标记中断任务失败", "run", rec.RunID, "err", finishErr)
			continue
		}
		if ok {
			s.publishTaskUpdated(interrupted)
			s.publishTaskFinished(interrupted, store.DispatchFinish{
				Status:       interrupted.ResultStatus,
				ExitCode:     interrupted.ExitCode,
				ErrorMessage: interrupted.ErrorMessage,
			})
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
// 已终结为取消的任务遵守取消优先原则，不发起新尝试。
func (s *dispatchService) recoverTask(ctx context.Context, workspacePath, runID string) (taskRetryResult, error) {
	rec, err := s.d.dispatches.Get(ctx, runID)
	if err != nil {
		return taskRetryResult{}, mapDispatchGetError(err, runID)
	}
	if err := checkWorkspaceScope(workspacePath, rec.WorkspacePath); err != nil {
		return taskRetryResult{}, err
	}

	s.mu.Lock()
	_, hasHandle := s.runs[runID]
	s.mu.Unlock()
	if hasHandle {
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

	if rec.Status == store.DispatchStatusRunning {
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
			s.publishTaskUpdated(interrupted)
			s.publishTaskFinished(interrupted, store.DispatchFinish{
				Status:       interrupted.ResultStatus,
				ExitCode:     interrupted.ExitCode,
				ErrorMessage: interrupted.ErrorMessage,
			})
			s.notifyStatus()
		}
	}

	return s.retryTask(ctx, taskRetryRequest{
		WorkspacePath:  rec.WorkspacePath,
		ParentRunID:    runID,
		Action:         api.RetryActionReworkSameTier,
		Responsibility: api.AttributionTooling,
		Reason:         "服务中断恢复接力",
		Origin:         store.DispatchOriginRecovered,
	})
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
