package daemon

import (
	"context"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// recoverInterrupted 在服务启动时把无句柄遗留的活动运行标为中断，不重跑；
// 遗留的排队项在恢复后按先后顺序继续推进。
func (s *dispatchService) recoverInterrupted() {
	ctx := context.Background()
	active, err := s.d.dispatches.ListRunningAll(ctx)
	if err != nil {
		s.logger.Warn("读取遗留活动任务失败", "err", err)
		return
	}
	workspaces := make(map[string]struct{}, len(active))
	now := time.Now().UnixMilli()
	for _, rec := range active {
		s.mu.Lock()
		_, hasHandle := s.runs[rec.RunID]
		s.mu.Unlock()
		if hasHandle {
			continue
		}
		workspaces[rec.WorkspacePath] = struct{}{}
		if rec.Status == store.DispatchStatusQueued {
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
			s.publishTaskFinished(interrupted, store.DispatchFinish{Status: interrupted.ResultStatus, ErrorMessage: interrupted.ErrorMessage})
		}
	}
	for ws := range workspaces {
		s.triggerQueued(ws)
	}
	s.notifyStatus()
}
